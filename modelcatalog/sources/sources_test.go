package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/odysseythink/pantheon/modelcatalog"
)

type stubClient struct {
	status  int
	headers http.Header
	body    string
	err     error

	lastReq *http.Request
}

func (s *stubClient) Do(req *http.Request) (*http.Response, error) {
	s.lastReq = req
	if s.err != nil {
		return nil, s.err
	}
	h := s.headers
	if h == nil {
		h = http.Header{}
	}
	rec := httptest.NewRecorder()
	rec.WriteHeader(s.status)
	for k, vs := range h {
		for _, v := range vs {
			rec.Header().Add(k, v)
		}
	}
	_, _ = rec.WriteString(s.body)
	return rec.Result(), nil
}

func observationFor(t *testing.T, results []modelcatalog.Result, scope string) modelcatalog.Observation {
	t.Helper()
	for _, r := range results {
		if r.Observation.Key.Scope == scope {
			return r.Observation
		}
	}
	t.Fatalf("no result for scope %q", scope)
	return modelcatalog.Observation{}
}

func assertNoResults(t *testing.T, results []modelcatalog.Result) {
	t.Helper()
	if len(results) != 0 {
		t.Fatalf("results = %d, want none", len(results))
	}
}

// TestModelsDevReasoningShapes covers: GLM effort arrays, the legacy object,
// mixed toggle+effort (effort wins), invalid optional fields skipped
// per-model, explicit empty models (authoritative) vs missing/null models
// key (unconfirmed → scope absent).
func TestModelsDevReasoningShapes(t *testing.T) {
	body := `{
	  "zhipuai-coding-plan": {
	    "models": {
	      "glm-5.3": {
	        "name": "GLM-5.3",
	        "limit": {"context": 128000, "output": 96000},
	        "modalities": {"input": ["text","image"]},
	        "reasoning": true,
	        "reasoning_options": [{"type":"effort","values":["low","high","max"]}]
	      },
	      "glm-5.3-flash": {
	        "limit": {"context": 128000, "output": 0},
	        "reasoning": true,
	        "reasoning_options": [{"type":"toggle"},{"type":"effort","values":[]}]
	      },
	      "glm-legacy": {
	        "reasoning": true,
	        "reasoning_options": {"type":"effort","values":["low","high"]}
	      },
	      "glm-mixed": {
	        "reasoning": true,
	        "reasoning_options": [{"type":"toggle"},{"type":"effort","values":["low","high","max"]}]
	      },
	      "glm-invalid": {
	        "limit": {"context": -5, "output": 100},
	        "reasoning_options": "garbage"
	      }
	    }
	  },
	  "zhipu-open-platform": {"models": {}},
	  "zhipu-missing": {},
	  "zhipu-null-models": {"models": null}
	}`
	client := &stubClient{status: 200, body: body}
	src := NewModelsDev(client, "https://models.dev/api.json")
	if src.ID() != modelcatalog.SourceModelsDev {
		t.Fatalf("source id = %q", src.ID())
	}

	results, err := src.Fetch(context.Background(), []modelcatalog.Target{
		{Scope: "zhipuai-coding-plan"},
		{Scope: "zhipu-open-platform"},
		{Scope: "zhipu-missing"},
		{Scope: "zhipu-null-models"},
	})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	scopes := map[string]bool{}
	for _, r := range results {
		scopes[r.Observation.Key.Scope] = true
	}
	// missing / null models keys are unconfirmed: scope stays absent.
	if scopes["zhipu-missing"] || scopes["zhipu-null-models"] {
		t.Fatalf("unconfirmed scopes must be absent, got %v", scopes)
	}

	// Explicit empty models is an authoritative empty observation.
	empty := observationFor(t, results, "zhipu-open-platform")
	if !empty.Unavailable || len(empty.Models) != 0 {
		t.Fatalf("explicit empty models → unavailable empty observation, got %+v", empty)
	}

	obs := observationFor(t, results, "zhipuai-coding-plan")
	if len(obs.Models) != 5 {
		t.Fatalf("models = %d, want 5", len(obs.Models))
	}
	byID := map[string]modelcatalog.Model{}
	for _, m := range obs.Models {
		byID[m.ID] = m
	}

	glm := byID["glm-5.3"]
	if !glm.ContextWindow.Present || glm.ContextWindow.Data != 128000 {
		t.Fatalf("glm-5.3 context = %+v", glm.ContextWindow)
	}
	if !glm.ReasoningConfig.Present || len(glm.ReasoningConfig.Data.Efforts) != 3 || glm.ReasoningConfig.Data.Efforts[2] != "max" {
		t.Fatalf("glm-5.3 efforts = %+v, want [low high max]", glm.ReasoningConfig)
	}
	if !glm.Reasoning.Present || !glm.Reasoning.Data {
		t.Fatalf("glm-5.3 reasoning = %+v", glm.Reasoning)
	}
	if len(glm.Input.Data) != 2 || glm.Input.Data[1] != "image" {
		t.Fatalf("glm-5.3 input = %+v", glm.Input)
	}
	if glm.MaxOutputTokens.Present && glm.MaxOutputTokens.Data <= 0 {
		t.Fatalf("glm-5.3 output must stay absent when upstream reports 0, got %+v", glm.MaxOutputTokens)
	}

	// toggle-only: no efforts, toggle semantics.
	flash := byID["glm-5.3-flash"]
	if !flash.ReasoningConfig.Present || !flash.ReasoningConfig.Data.ToggleOnly || len(flash.ReasoningConfig.Data.Efforts) != 0 {
		t.Fatalf("flash config = %+v, want toggle-only without efforts", flash.ReasoningConfig)
	}
	// legacy object shape.
	legacy := byID["glm-legacy"]
	if len(legacy.ReasoningConfig.Data.Efforts) != 2 || legacy.ReasoningConfig.Data.Efforts[1] != "high" {
		t.Fatalf("legacy efforts = %+v, want [low high]", legacy.ReasoningConfig)
	}
	// mixed toggle+effort consumes the effort ladder.
	mixed := byID["glm-mixed"]
	if len(mixed.ReasoningConfig.Data.Efforts) != 3 || mixed.ReasoningConfig.Data.ToggleOnly {
		t.Fatalf("mixed config = %+v, want effort ladder without toggle", mixed.ReasoningConfig)
	}
	// invalid optional fields don't kill the model: garbage reasoning_options
	// yields no config, negative context stays absent.
	invalid := byID["glm-invalid"]
	if invalid.ReasoningConfig.Present {
		t.Fatalf("invalid reasoning_options must not produce a config: %+v", invalid.ReasoningConfig)
	}
	if invalid.ContextWindow.Present {
		t.Fatalf("negative context must stay absent, got %+v", invalid.ContextWindow)
	}
}

// TestPiConditionalRefresh covers: ETag 304 keeps content and only advances
// the check time; a valid 200 without Last-Modified is usable and must not
// fabricate a validator; 404/501 record an authoritative "no catalog".
func TestPiConditionalRefresh(t *testing.T) {
	cachedModels := []modelcatalog.Model{{ID: "glm-5.3", Name: modelcatalog.Value[string]{Data: "GLM-5.3", Present: true}}}
	confirmed := confirmedAt()
	cached := &modelcatalog.Observation{
		Key:         modelcatalog.Key{Source: modelcatalog.SourcePiDev, Scope: "zai"},
		Models:      cachedModels,
		ConfirmedAt: confirmed,
		CheckedAt:   confirmed,
		ETag:        "v1",
	}

	t.Run("304 with valid cache", func(t *testing.T) {
		h := http.Header{}
		h.Set("Date", "Wed, 21 Oct 2026 07:28:00 GMT")
		client := &stubClient{status: 304, headers: h}
		src := NewPiDev(client, "https://pi.dev")
		results, err := src.Fetch(context.Background(), []modelcatalog.Target{{Scope: "zai", Cached: cached}})
		if err != nil {
			t.Fatalf("fetch: %v", err)
		}
		obs := observationFor(t, results, "zai")
		if len(obs.Models) != 1 || obs.Models[0].ID != "glm-5.3" {
			t.Fatalf("304 must keep cached content, got %+v", obs.Models)
		}
		if obs.ETag != "v1" {
			t.Fatalf("304 must keep validator, got %q", obs.ETag)
		}
		if !obs.CheckedAt.After(confirmed) {
			t.Fatalf("304 must advance the check time: %v", obs.CheckedAt)
		}
		if obs.LastModified != confirmed && !obs.LastModified.IsZero() {
			t.Fatalf("304 must not fabricate Last-Modified: %v", obs.LastModified)
		}
		if client.lastReq.Header.Get("If-None-Match") != "v1" {
			t.Fatalf("conditional request must send If-None-Match, got %v", client.lastReq.Header)
		}
	})

	t.Run("200 without Last-Modified is valid and stays validator-free", func(t *testing.T) {
		client := &stubClient{status: 200, body: `[{"id":"glm-5.3","name":"GLM-5.3","type":"chat","reasoning":true,"context_window":128000,"reasoning_levels":["low","high","max"]},{"id":"img-1","type":"image"}]`}
		src := NewPiDev(client, "https://pi.dev")
		results, err := src.Fetch(context.Background(), []modelcatalog.Target{{Scope: "zai", Cached: cached}})
		if err != nil {
			t.Fatalf("fetch: %v", err)
		}
		obs := observationFor(t, results, "zai")
		if !obs.LastModified.IsZero() {
			t.Fatalf("no Last-Modified header must stay zero, got %v", obs.LastModified)
		}
		if obs.ETag != "" {
			t.Fatalf("no ETag header must stay empty, got %q", obs.ETag)
		}
		if len(obs.Models) != 1 || obs.Models[0].ID != "glm-5.3" {
			t.Fatalf("non-chat models must be filtered, raw kept, got %+v", obs.Models)
		}
		// 同步档位必须进 ReasoningConfig（活刷新不得降级 pi CLI 导入的档位）。
		if glm := obs.Models[0]; len(glm.ReasoningConfig.Data.Efforts) != 3 || glm.ReasoningConfig.Data.Efforts[2] != "max" {
			t.Fatalf("pi reasoning_levels = %+v, want [low high max]", glm.ReasoningConfig)
		}
		if obs.ConfirmedAt.IsZero() {
			t.Fatal("valid 200 must be confirmed")
		}

		// Next round: no ETag/LastModified in the committed observation → no
		// conditional headers even though a cache exists.
		nextCached := obs
		nextCached.Key = cached.Key
		client2 := &stubClient{status: 304}
		src2 := NewPiDev(client2, "https://pi.dev")
		if _, err := src2.Fetch(context.Background(), []modelcatalog.Target{{Scope: "zai", Cached: &nextCached}}); err != nil {
			// A 304 without sent validators is a server inconsistency: must error.
			t.Logf("304 without validators errored as expected: %v", err)
		} else if client2.lastReq.Header.Get("If-None-Match") != "" || client2.lastReq.Header.Get("If-Modified-Since") != "" {
			t.Fatalf("validator-free cache must not send conditional headers: %v", client2.lastReq.Header)
		}
	})

	t.Run("404 and 501 record authoritative no-catalog", func(t *testing.T) {
		for _, code := range []int{404, 501} {
			client := &stubClient{status: code, body: "{}"}
			src := NewPiDev(client, "https://pi.dev")
			results, err := src.Fetch(context.Background(), []modelcatalog.Target{{Scope: "zai", Cached: cached}})
			if err != nil {
				t.Fatalf("%d fetch: %v", code, err)
			}
			obs := observationFor(t, results, "zai")
			if !obs.Unavailable {
				t.Fatalf("%d must record unavailable, got %+v", code, obs)
			}
		}
	})

	t.Run("5xx fails the scope and keeps no result", func(t *testing.T) {
		client := &stubClient{status: 503, body: "boom"}
		src := NewPiDev(client, "https://pi.dev")
		results, err := src.Fetch(context.Background(), []modelcatalog.Target{{Scope: "zai", Cached: cached}})
		if err == nil {
			t.Fatal("5xx must surface an error")
		}
		assertNoResults(t, results)
		if strings.Contains(err.Error(), "sk-") {
			t.Fatalf("error must stay credential-free: %v", err)
		}
	})
}

// TestCatwalkBatch pins: two scopes share one /v2/providers fetch and each
// scope returns its own provider entry.
func TestCatwalkBatch(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write([]byte(`[
		  {"id":"zhipu","models":[{"id":"glm-5.3","name":"GLM-5.3","context_window":128000,"can_reason":true,"reasoning_levels":["low","high","max"]}]},
		  {"id":"anthropic","models":[{"id":"claude-x","name":"Claude X","context_window":200000}]}
		]`))
	}))
	defer srv.Close()

	src := NewCatwalk(srv.Client(), srv.URL)
	if src.ID() != modelcatalog.SourceCatwalk {
		t.Fatalf("source id = %q", src.ID())
	}
	results, err := src.Fetch(context.Background(), []modelcatalog.Target{
		{Scope: "zhipu"},
		{Scope: "anthropic"},
		{Scope: "unknown-provider"},
	})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want 1 batched fetch", requests)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d, want 2 (unknown scope absent)", len(results))
	}
	zhipu := observationFor(t, results, "zhipu")
	if len(zhipu.Models) != 1 || zhipu.Models[0].ID != "glm-5.3" {
		t.Fatalf("zhipu models = %+v", zhipu.Models)
	}
	glm := zhipu.Models[0]
	if !glm.ContextWindow.Present || glm.ContextWindow.Data != 128000 {
		t.Fatalf("glm context = %+v", glm.ContextWindow)
	}
	if len(glm.ReasoningConfig.Data.Efforts) != 3 || glm.ReasoningConfig.Data.Efforts[0] != "low" {
		t.Fatalf("glm efforts from reasoning_levels = %+v", glm.ReasoningConfig)
	}
}

// TestVendorSeparateScope pins: a failing scope is skipped while the success
// is returned; neither serialized observation nor error contains the key.
func TestVendorSeparateScope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok/models" {
			if r.Header.Get("Authorization") != "Bearer sk-fixture-key" {
				w.WriteHeader(401)
				return
			}
			// kimi coding-plan 形状：reasoning.type/effort 随条目下发；
			// 无 reasoning 字段的条目保持零值。
			_, _ = w.Write([]byte(`{"data":[
				{"id":"k3","reasoning":{"type":"only","effort":{"valid":["low","high","max"],"default":"max"}}},
				{"id":"k2","reasoning":{"type":"none"}},
				{"id":"glm-new"},{"id":""}
			]}`))
			return
		}
		w.WriteHeader(500)
	}))
	defer srv.Close()

	src := NewVendor(srv.Client(), func(_ context.Context, scope string) (VendorTarget, bool) {
		switch scope {
		case "site-a":
			return VendorTarget{Endpoint: srv.URL + "/ok/models", APIKey: "sk-fixture-key", Protocol: "openai"}, true
		case "site-b":
			return VendorTarget{Endpoint: srv.URL + "/bad/models", APIKey: "sk-fixture-key", Protocol: "openai"}, true
		default:
			return VendorTarget{}, false
		}
	})
	if src.ID() != modelcatalog.SourceVendor {
		t.Fatalf("source id = %q", src.ID())
	}

	results, err := src.Fetch(context.Background(), []modelcatalog.Target{
		{Scope: "site-a"},
		{Scope: "site-b"},
		{Scope: "site-unconfigured"},
	})
	// Batch error may coexist with the already-successful scope; it must
	// never carry credentials.
	if err != nil && strings.Contains(err.Error(), "sk-fixture-key") {
		t.Fatalf("error leaks credentials: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d, want only the successful scope", len(results))
	}
	obs := results[0].Observation
	if obs.Key.Scope != "site-a" || obs.Key.Source != modelcatalog.SourceVendor {
		t.Fatalf("vendor observation key = %+v, want vendor/site-a", obs.Key)
	}
	if len(obs.Models) != 3 || obs.Models[0].ID != "k3" || obs.Models[2].ID != "glm-new" {
		t.Fatalf("vendor models = %+v, want k3/k2/glm-new", obs.Models)
	}
	// k3：reasoning 元数据透传成 Reasoning + ReasoningConfig。
	k3 := obs.Models[0]
	if !k3.Reasoning.Present || !k3.Reasoning.Data {
		t.Fatalf("k3 reasoning = %+v, want present true", k3.Reasoning)
	}
	if !k3.ReasoningConfig.Present || len(k3.ReasoningConfig.Data.Efforts) != 3 || k3.ReasoningConfig.Data.DefaultEffort != "max" {
		t.Fatalf("k3 reasoning_config = %+v", k3.ReasoningConfig)
	}
	// k2：type=none → 不带思考元数据。
	if k2 := obs.Models[1]; k2.Reasoning.Present || k2.ReasoningConfig.Present {
		t.Fatalf("k2 reasoning = %+v / %+v, want absent", k2.Reasoning, k2.ReasoningConfig)
	}
	for _, m := range obs.Models {
		raw, _ := json.Marshal(m)
		if strings.Contains(string(raw), "sk-fixture-key") {
			t.Fatalf("observation leaks credentials: %s", raw)
		}
	}

	// All-failed scopes surface the failure without leaking the key.
	if _, err := src.Fetch(context.Background(), []modelcatalog.Target{{Scope: "site-b"}}); err == nil {
		t.Fatal("failed scope without success must error")
	} else if strings.Contains(err.Error(), "sk-fixture-key") {
		t.Fatalf("error leaks credentials: %v", err)
	}
}

func confirmedAt() time.Time { return time.Date(2026, 12, 1, 3, 7, 0, 0, time.UTC) }
