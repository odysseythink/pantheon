package modelcatalog

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// CatalogRulesVersion is the merge rule set this package implements. A policy
// claiming a newer version is rejected so hosts never merge with unknown
// semantics.
const CatalogRulesVersion = 2

// ErrPolicyVersion is returned when the policy declares an unsupported rule
// version.
var ErrPolicyVersion = errors.New("modelcatalog: unsupported policy version")

// Merge combines the reviewed seed, the site policy, the previously committed
// snapshot and the current observations into a new Snapshot. It is a pure
// function: inputs are never mutated and the output shares no backing arrays
// with them.
//
// Semantics:
//   - pins > seed fields > source candidates (binding order), FieldOrder
//     overrides the source order for one field on one site only;
//   - the context window is resolved first, then input/output limits are
//     validated against it (an illegal candidate falls to a later source);
//   - explicit values (including reasoning=false and empty collections) are
//     preserved; a field with no valid candidate stays absent;
//   - model identity is (site, case-insensitive ID); the first-determined
//     original ID is kept in stable order;
//   - AllowAdd=false bindings only feed fields of known models;
//   - a dynamic model (not in seed, not pinned) that no available observation
//     lists anymore is retired in place: Active=false with its last content
//     kept for audit. Seed and pinned models never retire, and a site with no
//     observation at all keeps its previous state (offline carry).
func Merge(seed Seed, policy Policy, previous Snapshot, observations map[Key]Observation) (Snapshot, error) {
	if policy.Version > CatalogRulesVersion {
		return Snapshot{}, fmt.Errorf("%w: policy %d > rules %d", ErrPolicyVersion, policy.Version, CatalogRulesVersion)
	}

	seedSites := map[string]*Site{}
	for i := range seed.Snapshot.Sites {
		s := seed.Snapshot.Sites[i]
		seedSites[s.ID] = &seed.Snapshot.Sites[i]
	}
	prevSites := map[string]*Site{}
	for i := range previous.Sites {
		s := previous.Sites[i]
		prevSites[s.ID] = &previous.Sites[i]
	}
	// 站点顺序：种子顺序优先，随后是仅存在于上次快照的站点（保持原序）。
	var siteOrder []string
	for _, s := range seed.Snapshot.Sites {
		siteOrder = append(siteOrder, s.ID)
	}
	for i := range previous.Sites {
		if _, ok := seedSites[previous.Sites[i].ID]; !ok {
			siteOrder = append(siteOrder, previous.Sites[i].ID)
		}
	}
	// Sites configured only in the policy still emit (they may gain dynamic
	// models); sorted for determinism.
	var policyOnly []string
	for id := range policy.Sites {
		if _, ok := seedSites[id]; ok {
			continue
		}
		if _, ok := prevSites[id]; ok {
			continue
		}
		policyOnly = append(policyOnly, id)
	}
	sort.Strings(policyOnly)
	siteOrder = append(siteOrder, policyOnly...)

	out := Snapshot{Sites: make([]Site, 0, len(siteOrder))}
	for _, id := range siteOrder {
		site := mergeSite(id, seedSites[id], prevSites[id], policy.Sites[id], observations)
		out.Sites = append(out.Sites, site)
	}
	return out, nil
}

type mergeHit struct {
	binding     Binding
	model       Model
	confirmedAt time.Time
}

type mergeEntry struct {
	originalID string
	match      string
	seedBody   *Model
	pin        *Model
	dynamic    bool
	hits       []mergeHit
	prev       *ResolvedModel
	seenInObs  bool
}

func matchKey(id string) string { return strings.ToLower(strings.TrimSpace(id)) }

func mergeSite(siteID string, seedSite, prevSite *Site, sp SitePolicy, observations map[Key]Observation) Site {
	entries := []*mergeEntry{}
	index := map[string]*mergeEntry{}

	get := func(id string) *mergeEntry {
		k := matchKey(id)
		if e, ok := index[k]; ok {
			return e
		}
		e := &mergeEntry{originalID: id, match: k}
		index[k] = e
		entries = append(entries, e)
		return e
	}

	// Seed models first: reviewed baseline, stable order, never retired.
	if seedSite != nil {
		for i := range seedSite.Models {
			rm := seedSite.Models[i]
			m := rm.Model
			e := get(m.ID)
			if e.seedBody == nil {
				e.seedBody = &m
			}
		}
	}
	// Pins in sorted key order keep the build deterministic.
	pinIDs := make([]string, 0, len(sp.Pins))
	for id := range sp.Pins {
		pinIDs = append(pinIDs, id)
	}
	sort.Strings(pinIDs)
	for _, id := range pinIDs {
		pm := sp.Pins[id]
		e := get(pm.ID)
		if e.pin == nil {
			pm := pm
			e.pin = &pm
		}
	}
	// Binding-ordered observation hits.
	siteHasObs := false
	for _, b := range sp.Bindings {
		obs, ok := observations[b.Key]
		if !ok {
			continue
		}
		siteHasObs = true
		for _, om := range obs.Models {
			k := matchKey(om.ID)
			existing, ok := index[k]
			if !ok && (!b.AllowAdd || (sp.AllowModel != nil && !sp.AllowModel(om.ID))) {
				// AllowAdd=false bindings only feed known models.
				continue
			}
			e := existing
			if e == nil {
				e = get(om.ID)
			}
			if e.seedBody == nil && e.pin == nil {
				e.dynamic = true
			}
			e.hits = append(e.hits, mergeHit{binding: b, model: om, confirmedAt: obs.ConfirmedAt})
			e.seenInObs = true
		}
	}
	// Previous-only models (and previous bodies for field carry).
	if prevSite != nil {
		for i := range prevSite.Models {
			rm := prevSite.Models[i]
			e := get(rm.Model.ID)
			if e.seedBody == nil && e.pin == nil {
				e.dynamic = true
			}
			prev := rm
			e.prev = &prev
		}
	}

	site := Site{ID: siteID}
	switch {
	case seedSite != nil && len(seedSite.Raw) > 0:
		site.Raw = append([]byte(nil), seedSite.Raw...)
	case prevSite != nil && len(prevSite.Raw) > 0:
		site.Raw = append([]byte(nil), prevSite.Raw...)
	}

	for _, e := range entries {
		site.Models = append(site.Models, resolveEntry(e, sp, siteHasObs))
	}
	return site
}

func setOrigin(r *ResolvedModel, field Field, o Origin) {
	if r.Origins == nil {
		r.Origins = map[Field]Origin{}
	}
	r.Origins[field] = o
}

func resolveEntry(e *mergeEntry, sp SitePolicy, siteHasObs bool) ResolvedModel {
	active := true
	if e.seedBody == nil && e.pin == nil && !e.seenInObs && siteHasObs {
		// Dynamic model that no available observation lists anymore: retire
		// in place, keeping the last resolved content for audit.
		active = false
	}

	resolved := ResolvedModel{Active: active}
	// Base identity and audit raw: seed body, else first hit, else pin,
	// else previous.
	base := Model{ID: e.originalID}
	switch {
	case e.seedBody != nil:
		base.Raw = e.seedBody.Raw
	case len(e.hits) > 0:
		base.Raw = e.hits[0].model.Raw
	case e.pin != nil:
		base.Raw = e.pin.Raw
	case e.prev != nil:
		base.Raw = e.prev.Raw
	}
	if e.prev != nil {
		base.ID = e.prev.ID // keep the first-determined original ID
	}
	resolved.Model = base

	// Name.
	if c, ok := firstValid(nameCandidates(e, sp), func(string) bool { return true }); ok {
		resolved.Name = c.Value
		setOrigin(&resolved, FieldName, c.Origin)
	}

	// Context window first: later limit fields validate against it.
	ctxC, ctxOK := firstValid(intCandidates(e, sp, FieldContextWindow), func(v int) bool { return v > 0 })
	var ctx int
	if ctxOK {
		resolved.ContextWindow = ctxC.Value
		setOrigin(&resolved, FieldContextWindow, ctxC.Origin)
		ctx = ctxC.Value.Data
	}
	limitValid := func(v int) bool { return v > 0 && (ctx == 0 || v <= ctx) }
	if c, ok := firstValid(intCandidates(e, sp, FieldMaxInputTokens), limitValid); ok {
		resolved.MaxInputTokens = c.Value
		setOrigin(&resolved, FieldMaxInputTokens, c.Origin)
	}
	if c, ok := firstValid(intCandidates(e, sp, FieldMaxOutputTokens), func(v int) bool { return v > 0 && (ctx == 0 || v < ctx) }); ok {
		resolved.MaxOutputTokens = c.Value
		setOrigin(&resolved, FieldMaxOutputTokens, c.Origin)
	}

	// Input modalities, reasoning flag.
	if c, ok := firstValid(inputCandidates(e, sp), func(v []string) bool { return true }); ok {
		resolved.Input = c.Value
		setOrigin(&resolved, FieldInput, c.Origin)
	}
	if c, ok := firstValid(reasoningCandidates(e, sp), func(bool) bool { return true }); ok {
		resolved.Reasoning = c.Value
		setOrigin(&resolved, FieldReasoning, c.Origin)
	}

	// Reasoning config: the config body and its efforts sub-field resolve
	// independently so one site can take the adapter from its primary source
	// and the ladder from a FieldOrder-promoted source.
	cfgValid := func(rc ReasoningConfig) bool {
		return len(rc.Efforts) > 0 || rc.ToggleOnly || rc.Adapter != "" || rc.DefaultMode != "" || rc.DefaultEffort != ""
	}
	cfgC, cfgOK := firstValid(configCandidates(e, sp), cfgValid)
	if cfgOK {
		resolved.ReasoningConfig = cfgC.Value
		cfg := cfgC.Value.Data
		setOrigin(&resolved, FieldReasoningConfig, cfgC.Origin)
		if cfg.ToggleOnly {
			setOrigin(&resolved, FieldReasoningToggle, cfgC.Origin)
		}
		if cfg.Adapter != "" {
			setOrigin(&resolved, FieldReasoningAdapter, cfgC.Origin)
		}
		if cfg.DefaultEffort != "" {
			setOrigin(&resolved, FieldDefaultEffort, cfgC.Origin)
		}
		if cfg.DefaultMode != "" {
			setOrigin(&resolved, FieldDefaultMode, cfgC.Origin)
		}
	}
	if mode, ok := firstValid(reasoningModeCandidates(e, sp), func(ReasoningConfig) bool { return true }); ok {
		cfg := &resolved.ReasoningConfig.Data
		cfg.ToggleOnly = mode.Value.Data.ToggleOnly
		cfg.Efforts = mode.Value.Data.Efforts
		if cfg.ToggleOnly || !containsEffort(cfg.Efforts, cfg.DefaultEffort) {
			cfg.DefaultEffort = ""
			delete(resolved.Origins, FieldDefaultEffort)
		}
		delete(resolved.Origins, FieldReasoningToggle)
		if cfg.ToggleOnly {
			setOrigin(&resolved, FieldReasoningToggle, mode.Origin)
		} else {
			setOrigin(&resolved, FieldReasoningEfforts, mode.Origin)
		}
	}

	resolved.Model = cloneModel(resolved.Model)
	return resolved
}

// orderedHits returns the entry's source hits for one field: FieldOrder's
// sources first (in listed order), then the remaining hits in binding order.
func orderedHits(e *mergeEntry, sp SitePolicy, field Field) []mergeHit {
	if len(e.hits) <= 1 {
		return e.hits
	}
	order := sp.FieldOrder[field]
	if len(order) == 0 {
		return e.hits
	}
	listed := make([]mergeHit, 0, len(e.hits))
	inList := map[SourceID]bool{}
	for _, s := range order {
		inList[s] = true
		for _, h := range e.hits {
			if h.binding.Key.Source == s {
				listed = append(listed, h)
			}
		}
	}
	for _, h := range e.hits {
		if !inList[h.binding.Key.Source] {
			listed = append(listed, h)
		}
	}
	return listed
}

// candidate collector: pin fields first, then seed fields, then the ordered
// source hits, then the previous committed value as a carry fallback.

func nameCandidates(e *mergeEntry, sp SitePolicy) []Candidate[string] {
	var out []Candidate[string]
	seedOrigin := Origin{Key: Key{Source: SourceSeed, Scope: e.originalID}}
	if e.pin != nil && e.pin.Name.Present {
		out = append(out, Candidate[string]{Value: e.pin.Name, Origin: seedOrigin})
	}
	if e.seedBody != nil && e.seedBody.Name.Present {
		out = append(out, Candidate[string]{Value: e.seedBody.Name, Origin: seedOrigin})
	}
	for _, h := range orderedHits(e, sp, FieldName) {
		if h.model.Name.Present {
			out = append(out, Candidate[string]{Value: h.model.Name, Origin: originOf(h)})
		}
	}
	if e.prev != nil && e.prev.Name.Present {
		out = append(out, Candidate[string]{Value: e.prev.Name, Origin: prevOrigin(e.prev, FieldName)})
	}
	return out
}

func intCandidates(e *mergeEntry, sp SitePolicy, field Field) []Candidate[int] {
	pick := func(m *Model) Value[int] {
		switch field {
		case FieldContextWindow:
			return m.ContextWindow
		case FieldMaxInputTokens:
			return m.MaxInputTokens
		default:
			return m.MaxOutputTokens
		}
	}
	var out []Candidate[int]
	seedOrigin := Origin{Key: Key{Source: SourceSeed, Scope: e.originalID}}
	if e.pin != nil {
		if v := pick(e.pin); v.Present {
			out = append(out, Candidate[int]{Value: v, Origin: seedOrigin})
		}
	}
	if e.seedBody != nil {
		if v := pick(e.seedBody); v.Present {
			out = append(out, Candidate[int]{Value: v, Origin: seedOrigin})
		}
	}
	for _, h := range orderedHits(e, sp, field) {
		if v := pick(&h.model); v.Present {
			out = append(out, Candidate[int]{Value: v, Origin: originOf(h)})
		}
	}
	if e.prev != nil {
		if v, ok := prevField(*e.prev, field); ok {
			out = append(out, Candidate[int]{Value: v, Origin: prevOrigin(e.prev, field)})
		}
	}
	return out
}

func prevField(r ResolvedModel, field Field) (Value[int], bool) {
	switch field {
	case FieldContextWindow:
		return r.ContextWindow, r.ContextWindow.Present
	case FieldMaxInputTokens:
		return r.MaxInputTokens, r.MaxInputTokens.Present
	default:
		return r.MaxOutputTokens, r.MaxOutputTokens.Present
	}
}

func inputCandidates(e *mergeEntry, sp SitePolicy) []Candidate[[]string] {
	var out []Candidate[[]string]
	seedOrigin := Origin{Key: Key{Source: SourceSeed, Scope: e.originalID}}
	if e.pin != nil && e.pin.Input.Present {
		out = append(out, Candidate[[]string]{Value: e.pin.Input, Origin: seedOrigin})
	}
	if e.seedBody != nil && e.seedBody.Input.Present {
		out = append(out, Candidate[[]string]{Value: e.seedBody.Input, Origin: seedOrigin})
	}
	for _, h := range orderedHits(e, sp, FieldInput) {
		if h.model.Input.Present {
			out = append(out, Candidate[[]string]{Value: h.model.Input, Origin: originOf(h)})
		}
	}
	if e.prev != nil && e.prev.Input.Present {
		out = append(out, Candidate[[]string]{Value: e.prev.Input, Origin: prevOrigin(e.prev, FieldInput)})
	}
	return out
}

func reasoningCandidates(e *mergeEntry, sp SitePolicy) []Candidate[bool] {
	var out []Candidate[bool]
	seedOrigin := Origin{Key: Key{Source: SourceSeed, Scope: e.originalID}}
	if e.pin != nil && e.pin.Reasoning.Present {
		out = append(out, Candidate[bool]{Value: e.pin.Reasoning, Origin: seedOrigin})
	}
	if e.seedBody != nil && e.seedBody.Reasoning.Present {
		out = append(out, Candidate[bool]{Value: e.seedBody.Reasoning, Origin: seedOrigin})
	}
	for _, h := range orderedHits(e, sp, FieldReasoning) {
		if h.model.Reasoning.Present {
			out = append(out, Candidate[bool]{Value: h.model.Reasoning, Origin: originOf(h)})
		}
	}
	if e.prev != nil && e.prev.Reasoning.Present {
		out = append(out, Candidate[bool]{Value: e.prev.Reasoning, Origin: prevOrigin(e.prev, FieldReasoning)})
	}
	return out
}

func configCandidates(e *mergeEntry, sp SitePolicy) []Candidate[ReasoningConfig] {
	var out []Candidate[ReasoningConfig]
	seedOrigin := Origin{Key: Key{Source: SourceSeed, Scope: e.originalID}}
	if e.pin != nil && e.pin.ReasoningConfig.Present {
		out = append(out, Candidate[ReasoningConfig]{Value: e.pin.ReasoningConfig, Origin: seedOrigin})
	}
	if e.seedBody != nil && e.seedBody.ReasoningConfig.Present {
		out = append(out, Candidate[ReasoningConfig]{Value: e.seedBody.ReasoningConfig, Origin: seedOrigin})
	}
	for _, h := range orderedHits(e, sp, FieldReasoningConfig) {
		if h.model.ReasoningConfig.Present {
			out = append(out, Candidate[ReasoningConfig]{Value: h.model.ReasoningConfig, Origin: originOf(h)})
		}
	}
	if e.prev != nil && e.prev.ReasoningConfig.Present {
		out = append(out, Candidate[ReasoningConfig]{Value: e.prev.ReasoningConfig, Origin: prevOrigin(e.prev, FieldReasoningConfig)})
	}
	return out
}

// Resolve toggle and effort as one choice. A lower-priority ladder cannot
// fill an explicitly toggle-only mode.
func reasoningModeCandidates(e *mergeEntry, sp SitePolicy) []Candidate[ReasoningConfig] {
	var out []Candidate[ReasoningConfig]
	add := func(m *Model, origin Origin) {
		if m != nil && m.ReasoningConfig.Present {
			cfg := m.ReasoningConfig.Data
			if cfg.ToggleOnly || len(cfg.Efforts) > 0 {
				if cfg.ToggleOnly {
					cfg.Efforts = nil
				}
				out = append(out, Candidate[ReasoningConfig]{Value: Value[ReasoningConfig]{Data: cfg, Present: true}, Origin: origin})
			}
		}
	}
	seedOrigin := Origin{Key: Key{Source: SourceSeed, Scope: e.originalID}}
	add(e.pin, seedOrigin)
	add(e.seedBody, seedOrigin)
	for _, hit := range orderedHits(e, sp, FieldReasoningEfforts) {
		add(&hit.model, originOf(hit))
	}
	if e.prev != nil {
		field := FieldReasoningEfforts
		if e.prev.ReasoningConfig.Data.ToggleOnly {
			field = FieldReasoningToggle
		}
		add(&e.prev.Model, prevOrigin(e.prev, field))
	}
	return out
}

func containsEffort(efforts []string, effort string) bool {
	for _, value := range efforts {
		if value == effort {
			return true
		}
	}
	return false
}

func originOf(h mergeHit) Origin {
	return Origin{Key: h.binding.Key, ConfirmedAt: h.confirmedAt}
}

func prevOrigin(r *ResolvedModel, field Field) Origin {
	if o, ok := r.Origins[field]; ok {
		return o
	}
	return Origin{Key: Key{Source: "previous", Scope: ""}}
}

// firstValid returns the first present candidate whose value passes valid.
func firstValid[T any](candidates []Candidate[T], valid func(T) bool) (Candidate[T], bool) {
	for _, c := range candidates {
		if !c.Value.Present {
			continue
		}
		if valid == nil || valid(c.Value.Data) {
			return c, true
		}
	}
	return Candidate[T]{}, false
}
