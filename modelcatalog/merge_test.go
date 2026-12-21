package modelcatalog

import (
	"encoding/json"
	"testing"
	"time"
)

var testStart = time.Date(2026, 12, 1, 3, 7, 0, 0, time.UTC)

func str(s string) Value[string] { return Value[string]{Data: s, Present: true} }
func num(n int) Value[int]       { return Value[int]{Data: n, Present: true} }
func flag(b bool) Value[bool]    { return Value[bool]{Data: b, Present: true} }
func list(ss ...string) Value[[]string] {
	return Value[[]string]{Data: ss, Present: true}
}

func obsModel(id string, mutate func(*Model)) Model {
	m := Model{ID: id}
	if mutate != nil {
		mutate(&m)
	}
	raw, _ := json.Marshal(map[string]any{"id": id})
	m.Raw = raw
	return m
}

// TestMergeSourceOrder pins per-field candidate selection: binding order picks
// the primary source, FieldOrder overrides one field on one site only, the
// context/output legality check falls back to a later source's legal value,
// and explicit reasoning=false plus seed-authored reasoning config win.
func TestMergeSourceOrder(t *testing.T) {
	devKey := Key{Source: SourceModelsDev, Scope: "zhipuai-coding-plan"}
	catwalkKey := Key{Source: SourceCatwalk, Scope: "zhipu"}

	seed := Seed{
		Version: "test-seed",
		Snapshot: Snapshot{Sites: []Site{{
			ID: "zhipu-cn-codingplan",
			Models: []ResolvedModel{
				{Model: obsModel("glm-seed", func(m *Model) {
					m.ReasoningConfig = Value[ReasoningConfig]{Data: ReasoningConfig{
						Adapter: "thinking", Efforts: []string{"low", "high"},
					}, Present: true}
				}), Active: true},
			},
		}}},
	}
	policy := Policy{
		Version: CatalogRulesVersion,
		Sites: map[string]SitePolicy{
			"zhipu-cn-codingplan": {
				Bindings: []Binding{
					{Key: devKey, AllowAdd: true},
					{Key: catwalkKey, AllowAdd: true},
				},
			},
			// Same shape but FieldOrder hands efforts to catwalk first.
			"zhipu-intl-codingplan": {
				Bindings: []Binding{
					{Key: devKey, AllowAdd: true},
					{Key: catwalkKey, AllowAdd: true},
				},
				FieldOrder: map[Field][]SourceID{
					FieldReasoningEfforts: {SourceCatwalk, SourceModelsDev},
				},
			},
		},
	}

	confirmed := testStart.Add(time.Hour)
	observations := map[Key]Observation{
		devKey: {
			Key:         devKey,
			ConfirmedAt: confirmed,
			Models: []Model{
				// ctx=64000 legal; output=128000 exceeds the chosen context and
				// must fall through to catwalk's legal 32000. Efforts dev-only.
				obsModel("glm-5.3", func(m *Model) {
					m.Name = str("GLM-5.3")
					m.ContextWindow = num(64000)
					m.MaxOutputTokens = num(128000)
					m.Reasoning = flag(true)
					m.ReasoningConfig = Value[ReasoningConfig]{Data: ReasoningConfig{
						Adapter: "thinking", Efforts: []string{"low", "high", "max"},
					}, Present: true}
				}),
				// Explicit reasoning=false must survive as an explicit value.
				obsModel("glm-5.3-flash", func(m *Model) {
					m.Name = str("GLM-5.3 Flash")
					m.ContextWindow = num(128000)
					m.Reasoning = flag(false)
				}),
			},
		},
		catwalkKey: {
			Key:         catwalkKey,
			ConfirmedAt: confirmed,
			Models: []Model{
				obsModel("glm-5.3", func(m *Model) {
					m.Name = str("GLM-5.3 (catwalk)")
					m.ContextWindow = num(32000)
					m.MaxOutputTokens = num(32000)
					m.ReasoningConfig = Value[ReasoningConfig]{Data: ReasoningConfig{
						Efforts: []string{"high", "max"},
					}, Present: true}
				}),
			},
		},
	}

	snap, err := Merge(seed, policy, Snapshot{}, observations)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	models := snap.Models("zhipu-cn-codingplan")
	if len(models) != 3 {
		t.Fatalf("zhipu-cn-codingplan models = %d, want 3 (seed + 2 dynamic)", len(models))
	}
	byID := map[string]ResolvedModel{}
	for _, m := range models {
		byID[m.ID] = m
	}

	glm := byID["glm-5.3"]
	if !glm.Active {
		t.Fatal("glm-5.3 must be active")
	}
	// First matching binding wins the model body: name comes from models.dev.
	if got := glm.Name.Data; glm.Name.Present != true || got != "GLM-5.3" {
		t.Fatalf("glm-5.3 name = %q present=%v, want models.dev's GLM-5.3", got, glm.Name.Present)
	}
	if got := glm.ContextWindow.Data; !glm.ContextWindow.Present || got != 64000 {
		t.Fatalf("glm-5.3 context = %d present=%v, want 64000", got, glm.ContextWindow.Present)
	}
	// output=128000 is illegal against ctx=64000; the later catwalk candidate wins.
	if got := glm.MaxOutputTokens.Data; !glm.MaxOutputTokens.Present || got != 32000 {
		t.Fatalf("glm-5.3 max output = %d present=%v, want catwalk's legal 32000", got, glm.MaxOutputTokens.Present)
	}
	if orig := glm.Origins[FieldMaxOutputTokens]; orig.Key.Source != SourceCatwalk {
		t.Fatalf("output origin source = %q, want catwalk", orig.Key.Source)
	}
	// Dynamic glm-5.3 has no manual config: models.dev's synchronized ladder wins.
	rc := glm.ReasoningConfig.Data
	if !glm.ReasoningConfig.Present || rc.Adapter != "thinking" || len(rc.Efforts) != 3 || rc.Efforts[2] != "max" {
		t.Fatalf("glm-5.3 reasoning config = %+v, want models.dev's thinking/[low high max]", rc)
	}
	if orig := glm.Origins[FieldReasoningEfforts]; orig.Key.Source != SourceModelsDev {
		t.Fatalf("glm-5.3 efforts origin = %q, want models.dev", orig.Key.Source)
	}
	// The seed model's hand-reviewed config keeps priority (manual wins).
	seedM := byID["glm-seed"]
	rcSeed := seedM.ReasoningConfig.Data
	if !seedM.ReasoningConfig.Present || rcSeed.Adapter != "thinking" || len(rcSeed.Efforts) != 2 || rcSeed.Efforts[1] != "high" {
		t.Fatalf("glm-seed reasoning config = %+v, want seed's thinking/low-high kept", rcSeed)
	}
	if orig := seedM.Origins[FieldReasoningEfforts]; orig.Key.Source != SourceSeed {
		t.Fatalf("glm-seed efforts origin = %q, want seed (manual efforts keep priority)", orig.Key.Source)
	}

	// reasoning=false is an explicit value, not an absent field.
	flash := byID["glm-5.3-flash"]
	if !flash.Reasoning.Present || flash.Reasoning.Data != false {
		t.Fatalf("glm-5.3-flash reasoning present=%v data=%v, want explicit false", flash.Reasoning.Present, flash.Reasoning.Data)
	}

	// FieldOrder override applies only to the intl site: catwalk provides
	// efforts there (falling back per-field to models.dev when absent), while
	// the cn site keeps models.dev's array.
	intl := snap.Models("zhipu-intl-codingplan")
	var intlGlm ResolvedModel
	found := false
	for _, m := range intl {
		if m.ID == "glm-5.3" {
			intlGlm, found = m, true
		}
	}
	if !found {
		t.Fatal("glm-5.3 missing from intl site")
	}
	if orig := intlGlm.Origins[FieldReasoningEfforts]; orig.Key.Source != SourceCatwalk {
		t.Fatalf("intl efforts origin = %q, want catwalk (FieldOrder override)", orig.Key.Source)
	}
	// The FieldOrder override hands the efforts sub-field to catwalk first,
	// so the intl site shows catwalk's ladder while the config body (adapter)
	// still comes from the first binding.
	rcInt := intlGlm.ReasoningConfig.Data
	if len(rcInt.Efforts) != 2 || rcInt.Efforts[0] != "high" || rcInt.Efforts[1] != "max" {
		t.Fatalf("intl efforts = %v, want catwalk's [high max]", rcInt.Efforts)
	}
	if rcInt.Adapter != "thinking" {
		t.Fatalf("intl adapter = %q, want models.dev's thinking", rcInt.Adapter)
	}
}

// TestMergeSiteIsolation pins that identical model IDs under different sites
// keep independent values and origins.
func TestMergeSiteIsolation(t *testing.T) {
	cnKey := Key{Source: SourceModelsDev, Scope: "zhipuai-coding-plan"}
	openKey := Key{Source: SourceModelsDev, Scope: "zhipu-open-platform"}
	confirmed := testStart

	seed := Seed{
		Version: "test-seed",
		Snapshot: Snapshot{Sites: []Site{
			{ID: "zhipu-cn-codingplan"},
			{ID: "zhipu-open-platform"},
		}},
	}
	policy := Policy{
		Version: CatalogRulesVersion,
		Sites: map[string]SitePolicy{
			"zhipu-cn-codingplan": {Bindings: []Binding{{Key: cnKey, AllowAdd: true}}},
			"zhipu-open-platform": {Bindings: []Binding{{Key: openKey, AllowAdd: true}}},
		},
	}
	observations := map[Key]Observation{
		cnKey:   {Key: cnKey, ConfirmedAt: confirmed, Models: []Model{obsModel("glm-5.3", func(m *Model) { m.ContextWindow = num(128000) })}},
		openKey: {Key: openKey, ConfirmedAt: confirmed, Models: []Model{obsModel("glm-5.3", func(m *Model) { m.ContextWindow = num(64000) })}},
	}

	snap, err := Merge(seed, policy, Snapshot{}, observations)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	cn := snap.Models("zhipu-cn-codingplan")
	open := snap.Models("zhipu-open-platform")
	if len(cn) != 1 || len(open) != 1 {
		t.Fatalf("site sizes cn=%d open=%d, want 1/1", len(cn), len(open))
	}
	if cn[0].ContextWindow.Data != 128000 || cn[0].Origins[FieldContextWindow].Key.Scope != "zhipuai-coding-plan" {
		t.Fatalf("cn glm-5.3 = %+v, want cn origin", cn[0])
	}
	if open[0].ContextWindow.Data != 64000 || open[0].Origins[FieldContextWindow].Key.Scope != "zhipu-open-platform" {
		t.Fatalf("open glm-5.3 = %+v, want open-platform origin", open[0])
	}
}

// TestMergeRetirement pins: catwalk-only models enter only explicit AllowAdd
// sites; the last authoritative observation dropping a dynamic model retires
// it in place (Active=false, ID and last content auditable); seed models never
// retire offline.
func TestMergeRetirement(t *testing.T) {
	devCN := Key{Source: SourceModelsDev, Scope: "zhipuai-coding-plan"}
	catwalk := Key{Source: SourceCatwalk, Scope: "zhipu"}
	devWildcard := Key{Source: SourceModelsDev, Scope: "openai"}
	confirmed := testStart.Add(2 * time.Hour)

	seed := Seed{
		Version: "test-seed",
		Snapshot: Snapshot{Sites: []Site{
			{
				ID: "zhipu-cn-codingplan",
				Models: []ResolvedModel{
					{Model: obsModel("glm-seed", nil), Active: true},
				},
			},
			{ID: "gpt-wildcard"},
		}},
	}
	policy := Policy{
		Version: CatalogRulesVersion,
		Sites: map[string]SitePolicy{
			"zhipu-cn-codingplan": {Bindings: []Binding{
				{Key: devCN, AllowAdd: true},
				{Key: catwalk, AllowAdd: true}, // explicit AllowAdd: catwalk-only enters
			}},
			// Wildcard catalog: cannot gain new models.
			"gpt-wildcard": {Bindings: []Binding{
				{Key: devWildcard, AllowAdd: true},
				{Key: catwalk, AllowAdd: false},
			}},
		},
	}
	observations := map[Key]Observation{
		// Authoritative: glm-dynamic no longer listed.
		devCN: {Key: devCN, ConfirmedAt: confirmed, Models: []Model{obsModel("glm-5.3", nil)}},
		catwalk: {Key: catwalk, ConfirmedAt: confirmed, Models: []Model{
			obsModel("glm-5.3", nil),
			obsModel("catwalk-exclusive", func(m *Model) { m.Name = str("Catwalk Only") }),
		}},
		devWildcard: {Key: devWildcard, ConfirmedAt: confirmed, Models: []Model{obsModel("gpt-6", nil)}},
	}

	previous := Snapshot{Sites: []Site{{
		ID: "zhipu-cn-codingplan",
		Models: []ResolvedModel{
			{Model: obsModel("glm-dynamic", func(m *Model) {
				m.Name = str("GLM Dynamic")
				m.ContextWindow = num(96000)
			}), Active: true},
		},
	}}}

	snap, err := Merge(seed, policy, previous, observations)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}

	zhipu := allSiteModels(snap, "zhipu-cn-codingplan")
	if _, ok := zhipu["catwalk-exclusive"]; !ok {
		t.Fatal("catwalk-exclusive must enter the explicitly AllowAdd zhipu site")
	}
	dyn, ok := zhipu["glm-dynamic"]
	if !ok {
		t.Fatal("retired dynamic model must stay auditable in the snapshot")
	}
	if dyn.Active {
		t.Fatal("glm-dynamic must be retired (Active=false) after the last authoritative observation dropped it")
	}
	if dyn.Name.Data != "GLM Dynamic" || dyn.ContextWindow.Data != 96000 {
		t.Fatalf("retired model lost its last content: %+v", dyn.Model)
	}
	if _, ok := zhipu["glm-seed"]; !ok {
		t.Fatal("seed model must remain present")
	}

	// Wildcard site keeps its known set and does not gain catwalk-only models.
	wild := allSiteModels(snap, "gpt-wildcard")
	if _, ok := wild["catwalk-exclusive"]; ok {
		t.Fatal("catwalk-only model must not enter an AllowAdd=false wildcard site")
	}
	if _, ok := wild["gpt-6"]; !ok {
		t.Fatal("wildcard site must still gain its own bound source's model")
	}

	// Offline (no observations at all): seed model stays active, the dynamic
	// model stays at its last known active state.
	offline, err := Merge(seed, policy, previous, map[Key]Observation{})
	if err != nil {
		t.Fatalf("offline merge: %v", err)
	}
	offZhipu := allSiteModels(offline, "zhipu-cn-codingplan")
	if !offZhipu["glm-seed"].Active || !offZhipu["glm-dynamic"].Active {
		t.Fatalf("offline merge must not retire: seed=%v dynamic=%v",
			offZhipu["glm-seed"].Active, offZhipu["glm-dynamic"].Active)
	}
}

func allSiteModels(s Snapshot, siteID string) map[string]ResolvedModel {
	out := map[string]ResolvedModel{}
	for _, site := range s.Sites {
		if site.ID != siteID {
			continue
		}
		for _, m := range site.Models {
			out[m.ID] = m
		}
	}
	return out
}

// TestMergeSeedSiteOrder pins: the snapshot's site order follows the seed
// order (a previous-only site appends after the seed sites).
func TestMergeSeedSiteOrder(t *testing.T) {
	seed := Seed{
		Version: "test-seed",
		Snapshot: Snapshot{Sites: []Site{
			{ID: "alpha"},
			{ID: "beta"},
			{ID: "gamma"},
		}},
	}
	previous := Snapshot{Sites: []Site{{ID: "delta-dynamic"}}}
	snap, err := Merge(seed, Policy{Version: CatalogRulesVersion}, previous, map[Key]Observation{})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	want := []string{"alpha", "beta", "gamma", "delta-dynamic"}
	if len(snap.Sites) != len(want) {
		t.Fatalf("sites = %d, want %d", len(snap.Sites), len(want))
	}
	for i, id := range want {
		if snap.Sites[i].ID != id {
			t.Fatalf("site[%d] = %s, want %s", i, snap.Sites[i].ID, id)
		}
	}
}

func TestMergeReasoningModeTransition(t *testing.T) {
	key := Key{Source: SourceModelsDev, Scope: "upstream"}
	const site = "site"
	policy := Policy{Sites: map[string]SitePolicy{site: {Bindings: []Binding{{Key: key, AllowAdd: true}}}}}
	merge := func(previous Snapshot, config ReasoningConfig) Snapshot {
		t.Helper()
		model := Model{ID: "m", ReasoningConfig: Value[ReasoningConfig]{Data: config, Present: true}}
		next, err := Merge(Seed{}, policy, previous, map[Key]Observation{key: {Key: key, Models: []Model{model}}})
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	first := merge(Snapshot{}, ReasoningConfig{Efforts: []string{"low", "high"}, DefaultEffort: "high"})
	second := merge(first, ReasoningConfig{ToggleOnly: true})
	got := second.Models(site)[0].ReasoningConfig.Data
	if !got.ToggleOnly || len(got.Efforts) != 0 || got.DefaultEffort != "" {
		t.Fatalf("toggle-only retained stale effort configuration: %+v", got)
	}
	third := merge(second, ReasoningConfig{Efforts: []string{"max"}})
	got = third.Models(site)[0].ReasoningConfig.Data
	if got.ToggleOnly || len(got.Efforts) != 1 || got.Efforts[0] != "max" {
		t.Fatalf("effort mode retained stale toggle-only flag: %+v", got)
	}
}
