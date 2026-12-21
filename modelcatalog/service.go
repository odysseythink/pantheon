package modelcatalog

// service.go — 刷新编排：一次 Refresh 按 Source 归组取数 → 纯合并 → 提交 →
// 发布。一把实例级写锁保护读基线、取数、合并与提交的全过程（同一 Service
// 串行写入由约定保证，跨 Service 不共享锁）；读路径（Snapshot/Observation）
// 走原子发布的不可变状态，永不等待网络。提交成功才发布；提交失败保留之前
// 可读版本。

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// State is the full persisted catalog state.
type State struct {
	SeedVersion  string
	RulesVersion int
	Revision     uint64
	Snapshot     Snapshot
	Observations map[Key]Observation
}

// Repository persists whole states atomically. A Repository belongs to one
// assembled Service; within a process that Service serializes writes.
type Repository interface {
	Load(ctx context.Context) (State, bool, error)
	Commit(ctx context.Context, state State) error
}

// Config assembles a Service.
type Config struct {
	Repository Repository
	Seed       Seed
	Policy     Policy
	Sources    []Source
	// Now injects the clock; defaults to time.Now.
	Now func() time.Time
	// Log receives non-fatal refresh diagnostics (already credential-free).
	Log func(format string, args ...any)
}

// pubState is the atomically published, immutable committed view. Readers
// (Snapshot/Observation) load it without ever waiting on the refresh lock or
// the network.
type pubState struct {
	snapshot Snapshot
	obs      map[Key]Observation
	revision uint64
}

// Service owns the refresh loop and the published snapshot.
type Service struct {
	repo    Repository
	seed    Seed
	policy  Policy
	sources map[SourceID]Source
	now     func() time.Time
	log     func(string, ...any)

	mu  sync.Mutex // serializes refresh: baseline read → fetch → merge → commit
	pub atomic.Pointer[pubState]
}

// Open initializes or restores a Service. A state committed under an older
// seed/rules version still serves offline; the next successful refresh
// re-merges under the current seed and rules. First run initializes from the
// seed (no remote observations) and persists it.
func Open(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.Repository == nil {
		return nil, fmt.Errorf("modelcatalog: Open requires a Repository")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	s := &Service{
		repo:    cfg.Repository,
		seed:    cfg.Seed,
		policy:  cfg.Policy,
		sources: map[SourceID]Source{},
		now:     now,
		log:     cfg.Log,
	}
	for _, src := range cfg.Sources {
		s.sources[src.ID()] = src
	}

	state, found, err := cfg.Repository.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("modelcatalog: load: %w", err)
	}
	if !found {
		// 初始化：种子（无远端观测）入库，离线重启也有可读提交。
		state = State{
			SeedVersion:  cfg.Seed.Version,
			RulesVersion: CatalogRulesVersion,
			Revision:     1,
			Snapshot:     cfg.Seed.Snapshot,
			Observations: map[Key]Observation{},
		}
		if err := cfg.Repository.Commit(ctx, state); err != nil && s.log != nil {
			s.log("modelcatalog: initial commit failed (serving seed in memory): %v", err)
		}
	}
	if state.Observations == nil {
		state.Observations = map[Key]Observation{}
	}
	s.pub.Store(&pubState{snapshot: state.Snapshot, obs: state.Observations, revision: state.Revision})
	return s, nil
}

func (s *Service) published() *pubState { return s.pub.Load() }

// Snapshot returns a caller-owned deep copy of the published snapshot.
func (s *Service) Snapshot() Snapshot {
	return copySnapshot(s.published().snapshot)
}

// Models returns the active models for a single site.
func (s *Service) Models(siteID string) []ResolvedModel {
	return s.published().snapshot.Models(siteID)
}

// Observation returns a copy of the committed observation for key.
func (s *Service) Observation(key Key) (Observation, bool) {
	obs, ok := s.published().obs[key]
	return cloneObservation(obs), ok
}

// RefreshReport summarizes one Refresh round.
type RefreshReport struct {
	Published bool
	Updated   []Key
	Failed    map[Key]error
}

// RefreshRequest asks a refresh for specific keys, or all configured sources
// when Keys is empty (full refresh).
type RefreshRequest struct {
	Keys  []Key
	Force bool
	// MaxAge skips fetching scopes whose committed observation is fresher
	// than this (unless Force).
	MaxAge time.Duration
	// Imports are host-validated caches (e.g. pi CLI interop files); an
	// import only replaces the committed observation when its ConfirmedAt is
	// strictly later than the local confirmation and check timestamps.
	// A request containing only Imports does not fetch from the network.
	Imports []Observation
}

// Refresh fetches the requested scopes, re-merges, and — only after a
// successful commit — publishes the new snapshot. Any failure (all sources,
// cancellation, storage) keeps serving the last committed state.
func (s *Service) Refresh(ctx context.Context, req RefreshRequest) (RefreshReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	report := RefreshReport{Failed: map[Key]error{}}
	now := s.now()
	base := s.published()
	obs := make(map[Key]Observation, len(base.obs)+4)
	for k, v := range base.obs {
		obs[k] = v
	}

	// Imports first: only strictly later confirmed imports replace committed.
	imported := map[Key]bool{}
	for _, imp := range req.Imports {
		committed, ok := obs[imp.Key]
		if !ok || (imp.ConfirmedAt.After(committed.ConfirmedAt) && imp.ConfirmedAt.After(committed.CheckedAt)) {
			next := cloneObservation(imp)
			if next.CheckedAt.IsZero() {
				next.CheckedAt = now
			}
			obs[imp.Key] = next
			imported[imp.Key] = true
			report.Updated = append(report.Updated, imp.Key)
		}
	}

	// Which keys to fetch. An empty request refreshes configured sources.
	keys := req.Keys
	if len(keys) == 0 && len(req.Imports) == 0 {
		for id := range s.sources {
			keys = append(keys, Key{Source: id})
		}
	}

	// Group by source; filter MaxAge-stale scopes.
	bySource := map[SourceID][]Target{}
	var order []SourceID
	for _, key := range keys {
		if _, ok := s.sources[key.Source]; !ok {
			report.Failed[key] = fmt.Errorf("source %q not configured", key.Source)
			continue
		}
		if !req.Force && req.MaxAge > 0 {
			if committed, ok := obs[key]; ok && now.Sub(committed.CheckedAt) < req.MaxAge {
				continue // fresh enough; skip fetch
			}
		}
		if _, seen := bySource[key.Source]; !seen {
			order = append(order, key.Source)
		}
		target := Target{Scope: key.Scope}
		if cached, ok := obs[key]; ok {
			cachedCopy := cloneObservation(cached)
			target.Cached = &cachedCopy
		}
		bySource[key.Source] = append(bySource[key.Source], target)
	}

	updatedAny := len(imported) > 0
	failedAny := len(report.Failed) > 0
	for _, id := range order {
		src := s.sources[id]
		results, err := src.Fetch(ctx, bySource[id])
		for _, result := range results {
			resultObs := cloneObservation(result.Observation)
			if resultObs.CheckedAt.IsZero() {
				resultObs.CheckedAt = now
			}
			obs[resultObs.Key] = resultObs
			report.Updated = append(report.Updated, resultObs.Key)
			updatedAny = true
		}
		if err != nil {
			failedAny = true
			for _, target := range bySource[id] {
				// 已成功返回的 scope 记在 Updated；其余 scope 记失败。
				success := false
				for _, result := range results {
					if result.Observation.Key.Scope == target.Scope {
						success = true
						break
					}
				}
				if !success {
					key := Key{Source: id, Scope: target.Scope}
					if _, ok := report.Failed[key]; !ok {
						report.Failed[key] = err
					}
				}
			}
		}
	}

	if failedAny && !updatedAny {
		// 全部失败：不合并不提交，继续服务上次提交。
		return report, fmt.Errorf("modelcatalog: all refresh keys failed (%d)", len(report.Failed))
	}
	if !updatedAny {
		return report, nil // nothing new; skip a no-op commit
	}

	snap, err := Merge(s.seed, s.policy, base.snapshot, obs)
	if err != nil {
		return report, fmt.Errorf("modelcatalog: merge: %w", err)
	}
	next := State{
		SeedVersion:  s.seed.Version,
		RulesVersion: CatalogRulesVersion,
		Revision:     base.revision + 1,
		Snapshot:     snap,
		Observations: obs,
	}
	if err := s.repo.Commit(ctx, next); err != nil {
		// 提交失败：revision 与可读快照都不变。
		return report, fmt.Errorf("modelcatalog: commit: %w", err)
	}
	s.pub.Store(&pubState{snapshot: next.Snapshot, obs: next.Observations, revision: next.Revision})
	report.Published = true
	return report, nil
}

// copySnapshot deep-copies a snapshot so callers can't alias published state.
func copySnapshot(in Snapshot) Snapshot {
	out := Snapshot{Sites: make([]Site, len(in.Sites))}
	for i, site := range in.Sites {
		out.Sites[i] = Site{ID: site.ID}
		if len(site.Raw) > 0 {
			out.Sites[i].Raw = append([]byte(nil), site.Raw...)
		}
		if len(site.Models) > 0 {
			out.Sites[i].Models = make([]ResolvedModel, len(site.Models))
			for j, m := range site.Models {
				m.Model = cloneModel(m.Model)
				m.Origins = copyOrigins(m.Origins)
				out.Sites[i].Models[j] = m
			}
		}
	}
	return out
}
