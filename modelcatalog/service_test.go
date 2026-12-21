package modelcatalog

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeRepo records Load/Commit calls; commitErr injects a storage failure.
type fakeRepo struct {
	mu        sync.Mutex
	state     State
	found     bool
	loadErr   error
	commitErr error
	commits   int
}

func (r *fakeRepo) Load(context.Context) (State, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loadErr != nil {
		return State{}, false, r.loadErr
	}
	if !r.found && r.commits == 0 {
		return State{}, false, nil
	}
	return r.state, true, nil
}

func (r *fakeRepo) Commit(_ context.Context, s State) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.commitErr != nil {
		return r.commitErr
	}
	r.state = s
	r.found = true
	r.commits++
	return nil
}

func (r *fakeRepo) lastState() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// stubSource serves fixed observations per scope; errFor scopes fail.
type stubSource struct {
	id     SourceID
	obs    map[string]Observation
	errFor map[string]bool
	block  chan struct{}

	mu      sync.Mutex
	fetched []string
}

func (s *stubSource) ID() SourceID { return s.id }

func (s *stubSource) Fetch(ctx context.Context, targets []Target) ([]Result, error) {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var results []Result
	var failed bool
	for _, t := range targets {
		s.fetched = append(s.fetched, t.Scope)
		if s.errFor[t.Scope] {
			failed = true
			continue
		}
		obs, ok := s.obs[t.Scope]
		if !ok {
			continue
		}
		results = append(results, Result{Observation: obs})
	}
	if failed {
		return results, errors.New("stub source failure")
	}
	return results, nil
}

var (
	testSeed = Seed{
		Version:  "seed-1",
		Snapshot: Snapshot{Sites: []Site{{ID: "zhipu-cn-codingplan"}}},
	}
	devKey = Key{Source: SourceModelsDev, Scope: "zhipuai-coding-plan"}
	catKey = Key{Source: SourceCatwalk, Scope: "zhipu"}
	piKey  = Key{Source: SourcePiDev, Scope: "zhipuai-coding-plan"}
)

func testPolicy() Policy {
	return Policy{
		Version: CatalogRulesVersion,
		Sites: map[string]SitePolicy{
			"zhipu-cn-codingplan": {Bindings: []Binding{
				{Key: devKey, AllowAdd: true},
				{Key: catKey, AllowAdd: true},
				{Key: piKey, AllowAdd: true},
			}},
		},
	}
}

func obsAt(key Key, at time.Time, ids ...string) Observation {
	obs := Observation{Key: key, ConfirmedAt: at, CheckedAt: at}
	for _, id := range ids {
		obs.Models = append(obs.Models, Model{ID: id, ContextWindow: Value[int]{Data: 128000, Present: true}})
	}
	return obs
}

func openService(t *testing.T, repo Repository, sources ...Source) *Service {
	t.Helper()
	svc, err := Open(context.Background(), Config{
		Repository: repo,
		Seed:       testSeed,
		Policy:     testPolicy(),
		Sources:    sources,
		Now:        func() time.Time { return time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return svc
}

func snapshotHas(t *testing.T, svc *Service, site, modelID string) bool {
	t.Helper()
	for _, m := range svc.Snapshot().Models(site) {
		if m.ID == modelID {
			return true
		}
	}
	return false
}

// TestRefreshPartialSuccess pins: models.dev fails while catwalk succeeds —
// the catwalk model publishes, models.dev's old confirmed time stays, and
// the failed scope keeps its last committed observation.
func TestRefreshPartialSuccess(t *testing.T) {
	repo := &fakeRepo{}
	devSrc := &stubSource{id: SourceModelsDev, obs: map[string]Observation{devKey.Scope: obsAt(devKey, time.Date(2026, 12, 21, 3, 7, 0, 0, time.UTC), "glm-5.3")}}
	svc := openService(t, repo, devSrc)

	if _, err := svc.Refresh(context.Background(), RefreshRequest{Keys: []Key{devKey}}); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	before, ok := svc.Observation(devKey)
	if !ok {
		t.Fatal("models.dev observation missing after first refresh")
	}

	// A fresh service on the same repository: models.dev now fails, catwalk
	// brings a new model.
	devSrc.errFor = map[string]bool{devKey.Scope: true}
	catwalkSrc := &stubSource{id: SourceCatwalk, obs: map[string]Observation{
		catKey.Scope: obsAt(catKey, time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC), "catwalk-new"),
	}}
	svc2 := openService(t, repo, devSrc, catwalkSrc)
	report, err := svc2.Refresh(context.Background(), RefreshRequest{Keys: []Key{devKey, catKey}})
	if err != nil {
		t.Fatalf("partial refresh: %v", err)
	}
	if !report.Published {
		t.Fatal("partial success must publish")
	}
	if len(report.Updated) != 1 || report.Updated[0] != catKey {
		t.Fatalf("updated = %v, want only catwalk", report.Updated)
	}
	if len(report.Failed) != 1 {
		t.Fatalf("failed = %v, want models.dev", report.Failed)
	}
	if !snapshotHas(t, svc2, "zhipu-cn-codingplan", "catwalk-new") {
		t.Fatal("catwalk-new must publish despite models.dev failing")
	}
	// models.dev old observation untouched.
	after, ok := svc2.Observation(devKey)
	if !ok {
		t.Fatal("failed scope must keep its last committed observation")
	}
	if !after.ConfirmedAt.Equal(before.ConfirmedAt) || len(after.Models) != 1 {
		t.Fatalf("failed scope observation changed: %+v → %+v", before, after)
	}
}

// TestRefreshCommitFailure pins: when the repository refuses the commit the
// revision and readable snapshot stay at the previously committed state.
func TestRefreshCommitFailure(t *testing.T) {
	repo := &fakeRepo{}
	// Establish a committed state.
	src := &stubSource{id: SourceModelsDev, obs: map[string]Observation{devKey.Scope: obsAt(devKey, time.Now(), "glm-5.3")}}
	svc := openService(t, repo, src)
	if _, err := svc.Refresh(context.Background(), RefreshRequest{Keys: []Key{devKey}}); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	good := svc.Snapshot()
	goodRevision := svc.revisionForTest()

	repo.commitErr = errors.New("disk full")
	svc2 := openService(t, repo, src)
	src.obs[devKey.Scope] = obsAt(devKey, time.Now().Add(time.Minute), "glm-5.4")
	_, err := svc2.Refresh(context.Background(), RefreshRequest{Keys: []Key{devKey}})
	if err == nil {
		t.Fatal("commit failure must surface")
	}
	if got := svc2.Snapshot(); gotRevisionEqual(good, got) == false {
		t.Fatalf("readable snapshot changed on commit failure")
	}
	if svc2.revisionForTest() != goodRevision {
		t.Fatalf("revision changed on commit failure: %d → %d", goodRevision, svc2.revisionForTest())
	}
}

// TestRefreshConcurrentScopes pins: a full refresh blocked on one source and
// a following single-site refresh do not overwrite each other — the single
// site refresh serializes after the full one, re-merges on its baseline, and
// both results land in one committed state.
func TestRefreshConcurrentScopes(t *testing.T) {
	repo := &fakeRepo{}
	blocked := &stubSource{id: SourceModelsDev, obs: map[string]Observation{
		devKey.Scope: obsAt(devKey, time.Now(), "glm-5.3"),
	}, block: make(chan struct{})}
	piSrc := &stubSource{id: SourcePiDev, obs: map[string]Observation{
		piKey.Scope: obsAt(piKey, time.Now(), "pi-model"),
	}}
	svc := openService(t, repo, blocked, piSrc)

	refreshErr := make(chan error, 1)
	go func() {
		_, err := svc.Refresh(context.Background(), RefreshRequest{Keys: []Key{devKey}})
		refreshErr <- err
	}()
	// Give the full refresh time to take the write lock and block on its
	// source, then unblock it.
	time.Sleep(20 * time.Millisecond)
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(blocked.block)
	}()

	// The single-site refresh waits for the write lock, then runs on the
	// fresh baseline.
	report, err := svc.Refresh(context.Background(), RefreshRequest{Keys: []Key{piKey}})
	if err != nil {
		t.Fatalf("pi refresh: %v", err)
	}
	if err := <-refreshErr; err != nil {
		t.Fatalf("full refresh: %v", err)
	}
	if !report.Published {
		t.Fatal("single-site refresh must publish")
	}
	// No overwrite: both the full refresh's model and the pi model are in
	// the committed state.
	if !snapshotHas(t, svc, "zhipu-cn-codingplan", "glm-5.3") {
		t.Fatal("full refresh result was overwritten by the single-site refresh")
	}
	if !snapshotHas(t, svc, "zhipu-cn-codingplan", "pi-model") {
		t.Fatal("single-site refresh result missing")
	}
	if repo.lastState().Revision < 3 {
		t.Fatalf("revision = %d, want at least 3 (init + two commits)", repo.lastState().Revision)
	}
}

// TestOpenOfflineUpgrade pins: a state committed under an older seed/rules
// version still serves offline; only the next successful refresh applies the
// new rules.
func TestOpenOfflineUpgrade(t *testing.T) {
	repo := &fakeRepo{found: true, state: State{
		SeedVersion:  "seed-0",
		RulesVersion: CatalogRulesVersion - 1,
		Revision:     7,
		Snapshot: Snapshot{Sites: []Site{{
			ID:     "zhipu-cn-codingplan",
			Models: []ResolvedModel{{Model: Model{ID: "glm-old"}, Active: true}},
		}}},
		Observations: map[Key]Observation{devKey: obsAt(devKey, time.Now(), "glm-old")},
	}}

	// Offline open (no sources configured): last committed version serves.
	svc := openService(t, repo)
	snap := svc.Snapshot()
	if len(snap.Sites) != 1 || snap.Sites[0].Models[0].ID != "glm-old" {
		t.Fatalf("offline open must serve the last committed version, got %+v", snap)
	}
	if svc.revisionForTest() != 7 {
		t.Fatalf("revision = %d, want committed 7", svc.revisionForTest())
	}

	// First online refresh re-merges under the new seed/rules.
	devSrc := &stubSource{id: SourceModelsDev, obs: map[string]Observation{devKey.Scope: obsAt(devKey, time.Now(), "glm-new")}}
	svc2 := openService(t, repo, devSrc)
	if _, err := svc2.Refresh(context.Background(), RefreshRequest{Keys: []Key{devKey}}); err != nil {
		t.Fatalf("refresh after upgrade: %v", err)
	}
	if !snapshotHas(t, svc2, "zhipu-cn-codingplan", "glm-new") {
		t.Fatal("new rules must apply on next successful refresh")
	}
	committed := repo.lastState()
	if committed.SeedVersion != "seed-1" || committed.RulesVersion != CatalogRulesVersion {
		t.Fatalf("committed state = seed %s rules %d, want upgraded", committed.SeedVersion, committed.RulesVersion)
	}
}

func gotRevisionEqual(a, b Snapshot) bool {
	return snapshotEqual(a, b)
}

// snapshotEqual is a deep-ish comparison adequate for the tests above.
func snapshotEqual(a, b Snapshot) bool {
	if len(a.Sites) != len(b.Sites) {
		return false
	}
	for i := range a.Sites {
		sa, sb := a.Sites[i], b.Sites[i]
		if sa.ID != sb.ID || len(sa.Models) != len(sb.Models) {
			return false
		}
		for j := range sa.Models {
			if sa.Models[j].ID != sb.Models[j].ID || sa.Models[j].Active != sb.Models[j].Active {
				return false
			}
			if string(sa.Models[j].Raw) != string(sb.Models[j].Raw) {
				return false
			}
		}
	}
	return true
}

// revisionForTest exposes the published revision (test-only helper).
func (s *Service) revisionForTest() uint64 { return s.published().revision }
