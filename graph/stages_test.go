package graph

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/odysseythink/pantheon/harness/components/model"
	"github.com/odysseythink/pantheon/harness/schema"
)

type scriptState struct {
	mu        sync.Mutex
	calls     [][]*schema.Message
	callTools [][]*schema.ToolInfo
	handlers  []func(call int, input []*schema.Message) (*schema.Message, error)
	before    func()
}

type scriptedModel struct {
	state *scriptState
	tools []*schema.ToolInfo
}

func (m *scriptedModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return &scriptedModel{state: m.state, tools: tools}, nil
}

func (m *scriptedModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.call(ctx, input, opts...)
}

func (m *scriptedModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.call(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

func (m *scriptedModel) call(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	m.state.mu.Lock()
	before := m.state.before
	m.state.mu.Unlock()
	if before != nil {
		before()
	}

	m.state.mu.Lock()
	idx := len(m.state.calls)
	cp := append([]*schema.Message{}, input...)
	m.state.calls = append(m.state.calls, cp)
	toolsOpt := append([]*schema.ToolInfo{}, model.GetCommonOptions(nil, opts...).Tools...)
	m.state.callTools = append(m.state.callTools, toolsOpt)
	var h func(int, []*schema.Message) (*schema.Message, error)
	if idx < len(m.state.handlers) {
		h = m.state.handlers[idx]
	}
	m.state.mu.Unlock()

	if h != nil {
		return h(idx, input)
	}
	return &schema.Message{Role: schema.Assistant, Content: "no more script"}, nil
}

func tcMsg(id, name, argsJSON string) *schema.Message {
	return &schema.Message{
		Role: schema.Assistant,
		ToolCalls: []schema.ToolCall{{
			ID:       id,
			Type:     "function",
			Function: schema.FunctionCall{Name: name, Arguments: argsJSON},
		}},
	}
}

func testNow() time.Time { return time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC) }

func callCount(st *scriptState) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.calls)
}

func hasToolErrorFeedback(input []*schema.Message) bool {
	for _, m := range input {
		if m != nil && m.Role == schema.Tool && strings.Contains(m.Content, "error") {
			return true
		}
	}
	return false
}

func newTestPipeline(t *testing.T, s *Store, cfgMod func(*PipelineConfig)) *Pipeline {
	t.Helper()
	cfg := PipelineConfig{
		Store:   s,
		Prompts: Prompts{Extractor: "EXTRACTOR PROMPT v1", Auditor: "AUDITOR PROMPT v1"},
	}
	if cfgMod != nil {
		cfgMod(&cfg)
	}
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExtractRetriesOnBadSubmitThenStopsWithoutExtraModelCall(t *testing.T) {
	s := NewStore(t.TempDir())
	_ = s.AppendNode(GraphNode{ID: "n_existing", Name: "Existing", Statement: "Existing statement", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c0", MessageID: ""}}})

	st := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("t0", "submit_findings", `{"propositions":[{"id":"p1","name":"Alpha","statement":"Alpha statement","aliases":[],"messageId":"m1"}]}`), nil
		},
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("t1", "submit_findings", `{"propositions":[{"id":"p1","name":"Alpha","statement":"Alpha statement","aliases":[],"messageId":"m1"}],"chains":null}`), nil
		},
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("t2", "submit_findings", `{"propositions":"[{\"id\":\"p1\",\"name\":\"Alpha\",\"statement\":\"Alpha statement\",\"messageId\":\"m1\"}]","chains":[{"premises":["p1"],"conclusion":"p_missing"}]}`), nil
		},
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("t3", "submit_findings", `{"propositions":[{"id":"p1","name":"Alpha","statement":"Alpha statement","messageId":"m1"}],"chains":[{"premises":["p1"],"conclusion":"n_existing"}]}`), nil
		},
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("t4", "submit_findings", `{"propositions":[{"id":"p1","name":"Never","statement":"Should never run","messageId":"m1"}],"chains":[]}`), nil
		},
	}}
	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.Models = StageModels{Extractor: &scriptedModel{state: st}}
	})

	viewText := "[m1] proposition alpha premise text"
	out, err := p.Extract(context.Background(), ExtractRequest{
		SourceID:        "c1",
		ViewText:        viewText,
		BatchMessageIDs: map[string]bool{"m1": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Propositions) != 1 || out.Propositions[0].Aliases == nil || len(out.Propositions[0].Aliases) != 0 || out.Propositions[0].MessageID != "m1" {
		t.Fatalf("unexpected extracted output: %+v", out)
	}
	if cc := callCount(st); cc != 4 {
		t.Fatalf("callCount = %d, want exactly 4 (stop after accepted submit)", cc)
	}
	st.mu.Lock()
	firstInput := append([]*schema.Message{}, st.calls[0]...)
	secondInput := append([]*schema.Message{}, st.calls[1]...)
	st.mu.Unlock()

	if len(firstInput) == 0 || firstInput[0].Role != schema.System || firstInput[0].Content != "EXTRACTOR PROMPT v1" {
		t.Fatalf("system instruction not injected from Prompts: %+v", firstInput)
	}
	foundView := false
	for _, m := range firstInput {
		if m != nil && m.Role == schema.User && strings.Contains(m.Content, viewText) {
			foundView = true
		}
	}
	if !foundView {
		t.Fatal("view text missing from user prompt")
	}
	if !hasToolErrorFeedback(secondInput) {
		t.Fatal("second model call did not receive error tool feedback")
	}

	st.mu.Lock()
	var toolsSent []*schema.ToolInfo
	if len(st.callTools) > 0 {
		toolsSent = append([]*schema.ToolInfo{}, st.callTools[0]...)
	}
	st.mu.Unlock()
	foundSubmit := false
	for _, ti := range toolsSent {
		if ti != nil && ti.Name == "submit_findings" {
			foundSubmit = true
		}
	}
	if !foundSubmit {
		t.Fatalf("model did not receive submit_findings tool schema via opts: %+v", toolsSent)
	}
}

func TestExtractSessionAnchorLawAndNotesStrip(t *testing.T) {
	s := NewStore(t.TempDir())
	st := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("a", "submit_findings", `{"propositions":[{"id":"p1","name":"N","statement":"S","messageId":"m_other"}],"chains":[]}`), nil
		},
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("b", "submit_findings", `{"propositions":[{"id":"p1","name":"N","statement":"S","messageId":"m1"}],"chains":[]}`), nil
		},
	}}
	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.Models = StageModels{Extractor: &scriptedModel{state: st}}
	})
	out, err := p.Extract(context.Background(), ExtractRequest{SourceID: "c1", ViewText: "view", BatchMessageIDs: map[string]bool{"m1": true}})
	if err != nil || callCount(st) != 2 || out.Propositions[0].MessageID != "m1" {
		t.Fatalf("anchor retry failed: out=%+v err=%v calls=%d", out, err, callCount(st))
	}
	st.mu.Lock()
	hasErr := hasToolErrorFeedback(st.calls[1])
	st.mu.Unlock()
	if !hasErr {
		t.Fatal("expected error feedback after out-of-batch anchor")
	}

	stN := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("n1", "submit_findings", `{"propositions":[{"id":"p1","name":"NotesProp","statement":"Notes statement","messageId":"should_strip"}],"chains":[]}`), nil
		},
	}}
	pN := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.Prompts.NotesExtractor = "NOTES PROMPT"
		cfg.Models = StageModels{Extractor: &scriptedModel{state: stN}}
	})
	outN, err := pN.Extract(context.Background(), ExtractRequest{SourceID: "src_1", ViewText: "raw notes", BatchMessageIDs: nil})
	if err != nil || outN.Propositions[0].MessageID != "" {
		t.Fatalf("notes messageId not stripped: %+v err %v", outN, err)
	}
	if _, err := s.Merge("src_1", outN, AuditVerdicts{}, MergeSource{FoldedAt: "f1"}, testNow()); err != nil {
		t.Fatal(err)
	}
	g, _ := s.GetGraph()
	foundProv := false
	for _, n := range g.Nodes {
		if n.Statement == "Notes statement" && len(n.Provenance) > 0 && n.Provenance[0].MessageID == "" {
			foundProv = true
		}
	}
	if !foundProv {
		t.Fatal("merged notes provenance should be chat-level with empty messageId")
	}
}

func TestSubmitFirstValidWinsAndStopsLoop(t *testing.T) {
	s := NewStore(t.TempDir())
	st := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			m := tcMsg("c_a", "submit_findings", `{"propositions":[{"id":"p1","name":"First","statement":"First wins","messageId":"m1"}],"chains":[]}`)
			m.ToolCalls = append(m.ToolCalls, schema.ToolCall{
				ID:       "c_b",
				Type:     "function",
				Function: schema.FunctionCall{Name: "submit_findings", Arguments: `{"propositions":[{"id":"p1","name":"Second","statement":"Second must lose","messageId":"m1"}],"chains":[]}`},
			})
			return m, nil
		},
	}}
	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.Models = StageModels{Extractor: &scriptedModel{state: st}}
	})
	out, err := p.Extract(context.Background(), ExtractRequest{SourceID: "c1", ViewText: "view", BatchMessageIDs: map[string]bool{"m1": true}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Propositions[0].Statement != "First wins" {
		t.Fatalf("expected first valid submit to win, got %+v", out.Propositions)
	}
	if cc := callCount(st); cc != 1 {
		t.Fatalf("callCount = %d, want 1 (no extra model call after valid submit)", cc)
	}
}

func TestSubmitHealUnitAndRequiredLinks(t *testing.T) {
	healed, err := healToolArguments(context.Background(), "submit_review", "{\"links\":\"[{\\\"id\\\":\\\"p1\\\",\\\"linkTo\\\":\\\"n1\\\"}]\"}")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if json.Unmarshal([]byte(healed), &m) != nil {
		t.Fatalf("healed not JSON: %s", healed)
	}
	if _, ok := m["links"].([]any); !ok {
		t.Fatalf("links not healed to array: %T", m["links"])
	}

	badIn := `{"links":"[{bad"}`
	badOut, err := healToolArguments(context.Background(), "submit_review", badIn)
	if err != nil {
		t.Fatal(err)
	}
	m2 := map[string]any{}
	_ = json.Unmarshal([]byte(badOut), &m2)
	if _, ok := m2["links"].(string); !ok {
		t.Fatalf("malformed string must stay untouched string: %v", m2["links"])
	}

	s := NewStore(t.TempDir())
	_ = s.AppendNode(GraphNode{ID: "n_raw", Name: "Raw", Statement: "RAW_SOURCE_MARKER unique marker", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{}})
	st := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("a0", "submit_review", `{}`), nil
		},
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("a1", "submit_review", `{"links":[{"id":"p1","linkTo":"n_raw"}]}`), nil
		},
	}}
	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.Models = StageModels{Auditor: &scriptedModel{state: st}}
	})
	out, err := p.Audit(context.Background(), AuditRequest{
		SourceID: "c1",
		Findings: SessionFindings{
			Propositions: []ExtractedProposition{{ID: "p1", Name: "Alpha", Statement: "Alpha statement", MessageID: "secret_mid"}},
			Chains:       []ExtractedChain{},
		},
	})
	if err != nil || len(out.Links) != 1 || out.Links[0].LinkTo != "n_raw" {
		t.Fatalf("Audit retry failed: %+v err %v", out, err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, call := range st.calls {
		for _, msg := range call {
			if msg == nil {
				continue
			}
			if strings.Contains(msg.Content, "secret_mid") || strings.Contains(msg.Content, "RAW_SOURCE_MARKER") {
				t.Fatalf("auditor input leaked messageId or raw source: %s", msg.Content)
			}
		}
	}
	if !hasToolErrorFeedback(st.calls[1]) {
		t.Fatal("auditor should have received error feedback for missing links")
	}
}

func TestAuditUsesReadOnlyToolsAndEmptyShortCircuitAndNeverSubmitted(t *testing.T) {
	s := NewStore(t.TempDir())
	st := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("f0", "find_candidates", `{"propositions":[{"id":"p1"}]}`), nil
		},
		func(int, []*schema.Message) (*schema.Message, error) {
			m := tcMsg("r1", "submit_review", `{"links":[]}`)
			m.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 11, CompletionTokens: 5, TotalTokens: 16, PromptTokenDetails: schema.PromptTokenDetails{CachedTokens: 3}, CompletionTokensDetails: schema.CompletionTokensDetails{ReasoningTokens: 2}}}
			return m, nil
		},
	}}
	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.Models = StageModels{Auditor: &scriptedModel{state: st}}
	})
	var usages []CallUsage
	out, err := p.auditWithUsage(context.Background(), AuditRequest{
		SourceID: "c1",
		Findings: SessionFindings{Propositions: []ExtractedProposition{{ID: "p1", Name: "A", Statement: "S", Aliases: []string{}}}},
	}, func(u CallUsage) { usages = append(usages, u) })
	if err != nil || out.Links == nil || len(out.Links) != 0 || callCount(st) != 2 {
		t.Fatalf("auditor tools run wrong: out=%+v err=%v calls=%d", out, err, callCount(st))
	}
	if len(usages) != 1 || usages[0].InputTokens != 11 || usages[0].OutputTokens != 5 || usages[0].CacheReadTokens != 3 || usages[0].ReasoningTokens != 2 {
		t.Fatalf("usage capture wrong: %+v", usages)
	}

	st.mu.Lock()
	var audTools []*schema.ToolInfo
	if len(st.callTools) > 0 {
		audTools = st.callTools[0]
	}
	st.mu.Unlock()
	audNames := map[string]bool{}
	for _, ti := range audTools {
		if ti != nil {
			audNames[ti.Name] = true
		}
	}
	for _, want := range []string{"submit_review", "find_candidates", "list_sessions", "list_propositions"} {
		if !audNames[want] {
			t.Fatalf("auditor model missing tool %s via model.WithTools opts: %v", want, audNames)
		}
	}

	// Empty propositions short-circuit
	stEmpty := &scriptState{}
	pEmpty := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.Models = StageModels{Auditor: &scriptedModel{state: stEmpty}}
	})
	emptyRes, err := pEmpty.Audit(context.Background(), AuditRequest{SourceID: "c1", Findings: SessionFindings{Propositions: []ExtractedProposition{}}})
	if err != nil || len(emptyRes.Links) != 0 || callCount(stEmpty) != 0 {
		t.Fatalf("empty propositions should short-circuit: %+v err %v calls %d", emptyRes, err, callCount(stEmpty))
	}

	// Nil models -> ErrModelUnavailable
	pNil := newTestPipeline(t, s, nil)
	if _, err := pNil.Audit(context.Background(), AuditRequest{SourceID: "c1", Findings: SessionFindings{}}); !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("nil auditor model should return ErrModelUnavailable, got %v", err)
	}
	if _, err := pNil.Extract(context.Background(), ExtractRequest{SourceID: "c1", ViewText: "view", BatchMessageIDs: map[string]bool{"m1": true}}); !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("nil extractor model should return ErrModelUnavailable, got %v", err)
	}

	// Never submitted
	stNever := &scriptState{}
	pNever := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.Models = StageModels{Extractor: &scriptedModel{state: stNever}}
	})
	if _, err := pNever.Extract(context.Background(), ExtractRequest{SourceID: "c1", ViewText: "view", BatchMessageIDs: map[string]bool{"m1": true}}); !errors.Is(err, ErrNeverSubmitted) {
		t.Fatalf("expected ErrNeverSubmitted, got %v", err)
	}

	// NewPipeline validation
	if _, err := NewPipeline(PipelineConfig{Prompts: Prompts{Extractor: "e", Auditor: "a"}}); err == nil {
		t.Fatal("nil store must be rejected")
	}
	if _, err := NewPipeline(PipelineConfig{Store: s, Prompts: Prompts{Auditor: "a"}}); err == nil {
		t.Fatal("missing extractor prompt must be rejected")
	}
	if _, err := NewPipeline(PipelineConfig{Store: s, Prompts: Prompts{Extractor: "e"}}); err == nil {
		t.Fatal("missing auditor prompt must be rejected")
	}

	// No checkpoint files created in store dir
	dir := s.Dir()
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		name := d.Name()
		ok := strings.HasSuffix(name, ".jsonl") || name == "sources.json" || name == "format.json" || name == "positions.json"
		if !ok {
			t.Fatalf("unexpected file generated during child run: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSubmitAcceptedBeforeSameTurnToolErrorStillReturned(t *testing.T) {
	for _, order := range []string{"submit-first", "unknown-first"} {
		t.Run(order, func(t *testing.T) {
			s := NewStore(t.TempDir())
			st := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
				func(int, []*schema.Message) (*schema.Message, error) {
					m := tcMsg("v_ok", "submit_findings", `{"propositions":[{"id":"p1","name":"Kept","statement":"Accepted despite sibling tool error","messageId":"m1"}],"chains":[]}`)
					bad := schema.ToolCall{
						ID:       "v_bad",
						Type:     "function",
						Function: schema.FunctionCall{Name: "hallucinated_missing_tool", Arguments: `{}`},
					}
					if order == "submit-first" {
						m.ToolCalls = append(m.ToolCalls, bad)
					} else {
						m.ToolCalls = append([]schema.ToolCall{bad}, m.ToolCalls...)
					}
					return m, nil
				},
			}}
			p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
				cfg.Models = StageModels{Extractor: &scriptedModel{state: st}}
			})
			out, err := p.Extract(context.Background(), ExtractRequest{SourceID: "c1", ViewText: "view text", BatchMessageIDs: map[string]bool{"m1": true}})
			if err != nil {
				t.Fatalf("expected accepted submit to survive sibling tool error, got err %v", err)
			}
			if len(out.Propositions) != 1 || out.Propositions[0].Statement != "Accepted despite sibling tool error" {
				t.Fatalf("wrong accepted findings: %+v", out.Propositions)
			}
			if cc := callCount(st); cc != 1 {
				t.Fatalf("callCount = %d, want 1", cc)
			}
		})
	}
}
