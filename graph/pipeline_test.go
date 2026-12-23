package graph

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/odysseythink/pantheon/harness/schema"
)

func slotMsg(id, text string) SourceMessage {
	return SourceMessage{ID: id, Role: "assistant", ViewLine: fmt.Sprintf("[%s] %s", id, text)}
}

func fixedToolHandlers(n int, name, args string) []func(int, []*schema.Message) (*schema.Message, error) {
	out := make([]func(int, []*schema.Message) (*schema.Message, error), n)
	for i := 0; i < n; i++ {
		out[i] = func(_ int, _ []*schema.Message) (*schema.Message, error) {
			return tcMsg(fmt.Sprintf("fixed-%d", time.Now().UnixNano()), name, args), nil
		}
	}
	return out
}

func TestPipelineRunSessionMergesAndSkipsCovered(t *testing.T) {
	s := NewStore(t.TempDir())
	_ = s.AppendNode(GraphNode{ID: "n_root", Name: "Root", Statement: "Root stmt", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c0", MessageID: ""}}})

	m1 := slotMsg("m1", strings.Repeat("a", 75))
	m2 := slotMsg("m2", strings.Repeat("b", 75))
	m3 := slotMsg("m3", strings.Repeat("c", 75))

	var p *Pipeline
	extSt := &scriptState{}
	extSt.handlers = []func(int, []*schema.Message) (*schema.Message, error){
		func(_ int, input []*schema.Message) (*schema.Message, error) {
			joined := messagesText(input)
			if strings.Contains(joined, "[m2]") || !strings.Contains(joined, "[m1]") {
				t.Errorf("batch 0 input not isolated: %s", joined)
			}
			if !p.IsRunning("c1") || len(p.Status()) == 0 {
				t.Errorf("pipeline should be registered running during extract")
			}
			return tcMsg("e0", "submit_findings", `{"propositions":[{"id":"p1","name":"PropOne","statement":"First extracted proposition","aliases":[],"messageId":"m1"}],"chains":[{"premises":["p1"],"conclusion":"n_root"}]}`), nil
		},
		func(_ int, input []*schema.Message) (*schema.Message, error) {
			g, _ := s.GetGraph()
			firstNewID := ""
			for _, n := range g.Nodes {
				if n.Name == "PropOne" {
					firstNewID = n.ID
				}
			}
			joined := messagesText(input)
			if firstNewID == "" || !strings.Contains(joined, "EXISTING NODES FROM THIS SOURCE") || !strings.Contains(joined, firstNewID) {
				t.Errorf("batch 1 did not receive digest with first node id %s: %s", firstNewID, joined)
			}
			args := fmt.Sprintf(`{"propositions":[{"id":"p2","name":"PropTwo","statement":"Second extracted proposition","aliases":[],"messageId":"m2"}],"chains":[{"premises":["p2"],"conclusion":%q}]}`, firstNewID)
			return tcMsg("e1", "submit_findings", args), nil
		},
		func(_ int, input []*schema.Message) (*schema.Message, error) {
			return tcMsg("e2", "submit_findings", `{"propositions":[{"id":"p3","name":"PropThree","statement":"Third extracted proposition","aliases":[],"messageId":"m3"}],"chains":[]}`), nil
		},
	}
	audSt := &scriptState{handlers: fixedToolHandlers(10, "submit_review", `{"links":[]}`)}

	var usageMu sync.Mutex
	var usages []RunUsage
	var err error
	p, err = NewPipeline(PipelineConfig{
		Store:       s,
		ChunkTokens: 30,
		Prompts:     Prompts{Extractor: "EXT", Auditor: "AUD"},
		Models:      StageModels{Extractor: &scriptedModel{state: extSt}, ExtractorName: "ext-m", Auditor: &scriptedModel{state: audSt}, AuditorName: "aud-m"},
		Now:         testNow,
		OnUsage:     func(u RunUsage) { usageMu.Lock(); usages = append(usages, u); usageMu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}

	stats, err := p.RunSession(context.Background(), SessionInput{ChatID: "c1", Title: "T", Messages: []SourceMessage{m1, m2}})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Nodes != 2 || stats.Chains != 2 {
		t.Fatalf("stats = %+v, want Nodes=2 Chains=2", stats)
	}
	cov, _ := s.ReadCoverage()
	if len(cov) != 2 {
		t.Fatalf("coverage rows = %d, want 2", len(cov))
	}
	g, _ := s.GetGraph()
	if len(g.Nodes) != 3 {
		t.Fatalf("propositions = %d, want 3", len(g.Nodes))
	}
	if p.IsRunning("c1") || len(p.Status()) != 0 {
		t.Fatal("pipeline must clear running state after completion")
	}
	usageMu.Lock()
	if len(usages) != 2 || usages[0].Stats == nil || usages[0].SourceID != "c1" {
		t.Errorf("OnUsage calls = %+v", usages)
	}
	usageMu.Unlock()

	// Second run same messages -> all covered, zero new model calls.
	beforeExt := callCount(extSt)
	stats2, err := p.RunSession(context.Background(), SessionInput{ChatID: "c1", Title: "T", Messages: []SourceMessage{m1, m2}})
	if err != nil || stats2.Nodes != 0 || callCount(extSt) != beforeExt {
		t.Fatalf("covered session re-extracted: %+v err %v calls %d", stats2, err, callCount(extSt))
	}

	// Append new message m3 -> only m3 extracted.
	stats3, err := p.RunSession(context.Background(), SessionInput{ChatID: "c1", Title: "T", Messages: []SourceMessage{m1, m2, m3}})
	if err != nil || stats3.Nodes != 1 {
		t.Fatalf("incremental run stats = %+v err %v", stats3, err)
	}
	cov, _ = s.ReadCoverage()
	if len(cov) != 3 {
		t.Fatalf("coverage after m3 = %d, want 3", len(cov))
	}
}

func messagesText(input []*schema.Message) string {
	var b strings.Builder
	for _, m := range input {
		if m != nil {
			b.WriteString(m.Content)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func TestPipelineSingleFlightAndAbortKeepEarlierBatchCoverage(t *testing.T) {
	t.Run("single flight session and notes busy", func(t *testing.T) {
		s := NewStore(t.TempDir())
		gate := make(chan struct{})
		started := make(chan struct{})
		var closeOnce sync.Once
		extSt := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
			func(_ int, input []*schema.Message) (*schema.Message, error) {
				closeOnce.Do(func() { close(started) })
				<-gate
				mid := "m_sf"
				if strings.Contains(messagesText(input), "[m_sf]") {
					mid = "m_sf"
				}
				return tcMsg("sf", "submit_findings", `{"propositions":[{"id":"p1","name":"SF","statement":"SF stmt","messageId":"`+mid+`"}],"chains":[]}`), nil
			},
		}}
		audSt := &scriptState{handlers: fixedToolHandlers(5, "submit_review", `{"links":[]}`)}
		p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
			cfg.Models = StageModels{Extractor: &scriptedModel{state: extSt}, Auditor: &scriptedModel{state: audSt}}
		})

		doneCh := make(chan error, 1)
		go func() {
			_, err := p.RunSession(context.Background(), SessionInput{ChatID: "c_sf", Messages: []SourceMessage{slotMsg("m_sf", "hello")}})
			doneCh <- err
		}()
		<-started
		if _, err := p.RunSession(context.Background(), SessionInput{ChatID: "c_sf", Messages: []SourceMessage{slotMsg("m_sf", "hello")}}); !errors.Is(err, ErrAlreadyRunning) {
			t.Fatalf("expected ErrAlreadyRunning, got %v", err)
		}
		close(gate)
		if err := <-doneCh; err != nil {
			t.Fatalf("first run failed: %v", err)
		}

		// Notes busy on same source id
		noteGate := make(chan struct{})
		noteStarted := make(chan struct{})
		var noteOnce sync.Once
		extSt2 := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
			func(int, []*schema.Message) (*schema.Message, error) {
				noteOnce.Do(func() { close(noteStarted) })
				<-noteGate
				return tcMsg("n", "submit_findings", `{"propositions":[],"chains":[]}`), nil
			},
		}}
		audSt2 := &scriptState{handlers: fixedToolHandlers(5, "submit_review", `{"links":[]}`)}
		p2 := newTestPipeline(t, s, func(cfg *PipelineConfig) {
			cfg.Models = StageModels{Extractor: &scriptedModel{state: extSt2}, Auditor: &scriptedModel{state: audSt2}}
		})
		noteDone := make(chan error, 1)
		go func() {
			_, err := p2.ImportNotes(context.Background(), NotesInput{FilePath: "/tmp/busy.md", Text: "note body"})
			noteDone <- err
		}()
		<-noteStarted
		_, err2 := p2.ImportNotes(context.Background(), NotesInput{FilePath: "/tmp/busy.md", Text: "other"})
		var nerr *NotesImportError
		if !errors.As(err2, &nerr) || nerr.Outcome != OutcomeBusy {
			t.Fatalf("expected OutcomeBusy NotesImportError, got %T %v", err2, err2)
		}
		close(noteGate)
		if err := <-noteDone; err != nil {
			t.Fatal(err)
		}
	})

	t.Run("abort mid run keeps earlier coverage", func(t *testing.T) {
		s := NewStore(t.TempDir())
		ctx, cancel := context.WithCancel(context.Background())
		extSt := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
			func(int, []*schema.Message) (*schema.Message, error) {
				return tcMsg("b0", "submit_findings", `{"propositions":[{"id":"p1","name":"B1","statement":"Batch one node","messageId":"m1"}],"chains":[]}`), nil
			},
			func(int, []*schema.Message) (*schema.Message, error) {
				cancel()
				return nil, context.Canceled
			},
		}}
		audSt := &scriptState{handlers: fixedToolHandlers(5, "submit_review", `{"links":[]}`)}
		p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
			cfg.ChunkTokens = 30
			cfg.Models = StageModels{Extractor: &scriptedModel{state: extSt}, Auditor: &scriptedModel{state: audSt}}
		})
		m1 := slotMsg("m1", strings.Repeat("a", 75))
		m2 := slotMsg("m2", strings.Repeat("b", 75))
		stats, err := p.RunSession(ctx, SessionInput{ChatID: "c_abort_mid", Messages: []SourceMessage{m1, m2}})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if stats.Nodes != 1 {
			t.Fatalf("partial stats Nodes = %d, want 1", stats.Nodes)
		}
		cov, _ := s.ReadCoverage()
		m1FP := MessageFingerprint(m1)
		if len(cov) != 1 || cov[0].FP != m1FP {
			t.Fatalf("coverage should contain only batch 1 fp: %+v", cov)
		}
	})

	t.Run("external Abort method", func(t *testing.T) {
		s := NewStore(t.TempDir())
		var p *Pipeline
		abortedOK := false
		extSt := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
			func(int, []*schema.Message) (*schema.Message, error) {
				abortedOK = p.Abort("c_abort")
				return nil, context.Canceled
			},
		}}
		audSt := &scriptState{handlers: fixedToolHandlers(5, "submit_review", `{"links":[]}`)}
		p = newTestPipeline(t, s, func(cfg *PipelineConfig) {
			cfg.Models = StageModels{Extractor: &scriptedModel{state: extSt}, Auditor: &scriptedModel{state: audSt}}
		})
		_, err := p.RunSession(context.Background(), SessionInput{ChatID: "c_abort", Messages: []SourceMessage{slotMsg("m1", "text")}})
		if err == nil || !abortedOK || p.Abort("c_abort") {
			t.Fatalf("Abort method behavior wrong: err=%v abortedOK=%v", err, abortedOK)
		}
	})
}

func TestPipelineAuditMergeSerializedAcrossSources(t *testing.T) {
	s := NewStore(t.TempDir())
	extSt := &scriptState{}
	extSt.handlers = nil
	// Repeating handler via large slice with input-dependent messageId
	extSt.handlers = make([]func(int, []*schema.Message) (*schema.Message, error), 10)
	for i := range extSt.handlers {
		extSt.handlers[i] = func(_ int, input []*schema.Message) (*schema.Message, error) {
			txt := messagesText(input)
			mid := "mA"
			if strings.Contains(txt, "[mB]") {
				mid = "mB"
			}
			return tcMsg("ex-"+mid, "submit_findings", `{"propositions":[{"id":"p1","name":"P-`+mid+`","statement":"Stmt `+mid+`","messageId":"`+mid+`"}],"chains":[]}`), nil
		}
	}

	var activeAudits atomic.Int32
	var maxAudits atomic.Int32
	audSt := &scriptState{
		before: func() {
			cur := activeAudits.Add(1)
			for {
				m := maxAudits.Load()
				if cur <= m || maxAudits.CompareAndSwap(m, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			activeAudits.Add(-1)
		},
	}
	// One auditor handler enough because accepted submit stops before second model call;
	// give 4 handlers as safety for 2 jobs.
	audSt.handlers = fixedToolHandlers(4, "submit_review", `{"links":[]}`)

	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.Models = StageModels{Extractor: &scriptedModel{state: extSt}, Auditor: &scriptedModel{state: audSt}}
	})

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = p.RunSession(context.Background(), SessionInput{ChatID: "cA", Messages: []SourceMessage{slotMsg("mA", "text A")}})
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = p.RunSession(context.Background(), SessionInput{ChatID: "cB", Messages: []SourceMessage{slotMsg("mB", "text B")}})
	}()
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent runs errors: %v %v", errs[0], errs[1])
	}
	if got := maxAudits.Load(); got != 1 {
		t.Fatalf("max concurrent auditor executions = %d, want 1", got)
	}
}

func TestPipelineSourceDeletedMidRunSkipsMerge(t *testing.T) {
	s := NewStore(t.TempDir())
	var alive atomic.Bool
	alive.Store(true)
	extSt := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("e", "submit_findings", `{"propositions":[{"id":"p1","name":"P","statement":"Prop","messageId":"m1"}],"chains":[]}`), nil
		},
	}}
	audSt := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			alive.Store(false)
			return tcMsg("a", "submit_review", `{"links":[]}`), nil
		},
	}}
	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.SourceExists = func(string) bool { return alive.Load() }
		cfg.Models = StageModels{Extractor: &scriptedModel{state: extSt}, Auditor: &scriptedModel{state: audSt}}
	})
	stats, err := p.RunSession(context.Background(), SessionInput{ChatID: "c_gone", Messages: []SourceMessage{slotMsg("m1", "text")}})
	if err == nil || stats.Nodes != 0 {
		t.Fatalf("expected deleted-mid-run error and zero stats, got %+v err %v", stats, err)
	}
	if cov, _ := s.ReadCoverage(); len(cov) != 0 {
		t.Fatalf("coverage must not be recorded for deleted source: %+v", cov)
	}
	if nodes, _ := s.ReadNodes(); len(nodes) != 0 {
		t.Fatalf("nodes must not be appended for deleted source: %+v", nodes)
	}
}

func TestPipelineIsolatedBatchFailureContinues(t *testing.T) {
	s := NewStore(t.TempDir())
	extSt := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			return nil, errors.New("provider boom")
		},
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("ok", "submit_findings", `{"propositions":[{"id":"p1","name":"P2","statement":"Batch two prop","messageId":"m2"}],"chains":[]}`), nil
		},
	}}
	audSt := &scriptState{handlers: fixedToolHandlers(5, "submit_review", `{"links":[]}`)}
	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.ChunkTokens = 30
		cfg.Models = StageModels{Extractor: &scriptedModel{state: extSt}, Auditor: &scriptedModel{state: audSt}}
	})
	m1 := slotMsg("m1", strings.Repeat("a", 75))
	m2 := slotMsg("m2", strings.Repeat("b", 75))
	stats, err := p.RunSession(context.Background(), SessionInput{ChatID: "c_iso", Messages: []SourceMessage{m1, m2}})
	var bfe *BatchFailureError
	if !errors.As(err, &bfe) || bfe.Failed != 1 || bfe.Total != 2 || stats.Nodes != 1 {
		t.Fatalf("isolated failure result = %+v err = %v (bfe %+v)", stats, err, bfe)
	}
	cov, _ := s.ReadCoverage()
	if len(cov) != 1 || cov[0].FP != MessageFingerprint(m2) {
		t.Fatalf("only batch 2 should be covered: %+v", cov)
	}
}

func TestImportNotesChunksProvenanceUsageAndPartialError(t *testing.T) {
	s := NewStore(t.TempDir())
	extSt := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("n0", "submit_findings", `{"propositions":[{"id":"p1","name":"NoteP","statement":"Note statement","messageId":"m_stray"}],"chains":[]}`), nil
		},
		func(int, []*schema.Message) (*schema.Message, error) {
			return nil, errors.New("chunk2 model down")
		},
	}}
	audSt := &scriptState{handlers: fixedToolHandlers(5, "submit_review", `{"links":[]}`)}
	var usageMu sync.Mutex
	var usages []RunUsage
	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		cfg.ChunkTokens = 30
		cfg.OnUsage = func(u RunUsage) { usageMu.Lock(); usages = append(usages, u); usageMu.Unlock() }
		cfg.Models = StageModels{Extractor: &scriptedModel{state: extSt}, Auditor: &scriptedModel{state: audSt}}
	})

	text := strings.Repeat("a", 80) + "\n" + strings.Repeat("b", 80)
	stats, err := p.ImportNotes(context.Background(), NotesInput{FilePath: "/tmp/notes_a.md", Text: text})
	var nerr *NotesImportError
	if !errors.As(err, &nerr) || nerr.Outcome != OutcomePartial || nerr.PartialStats.Nodes != 1 || stats.Nodes != 1 {
		t.Fatalf("partial notes import wrong: stats=%+v err=%v", stats, err)
	}
	srcID := NotesSourceID("/tmp/notes_a.md")
	srcs, _ := s.ReadSources()
	if len(srcs) != 1 || srcs[0].ID != srcID || srcs[0].FilePath != "/tmp/notes_a.md" || srcs[0].ImportedAt == "" {
		t.Fatalf("sources.json wrong: %+v", srcs)
	}
	g, _ := s.GetGraph()
	found := false
	for _, n := range g.Nodes {
		if n.Statement == "Note statement" {
			if !reflectDeepEqualPoint(n.Provenance, ProvenancePoint{ChatID: srcID, MessageID: ""}) {
				t.Fatalf("notes provenance wrong: %+v", n.Provenance)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("note node missing")
	}
	ck, _ := s.ReadCheckpoints()
	hasSrcCk := false
	for _, c := range ck {
		if c.ChatID == srcID {
			hasSrcCk = true
		}
	}
	if !hasSrcCk {
		t.Fatal("notes checkpoint missing")
	}
	if cov, _ := s.ReadCoverage(); len(cov) != 0 {
		t.Fatal("notes must not write message coverage")
	}
	if len(p.Status()) != 0 {
		t.Fatal("Status should be cleared after import")
	}
	usageMu.Lock()
	if len(usages) != 2 || usages[0].Stats == nil || usages[1].Stats != nil {
		t.Fatalf("usage for notes chunks wrong: %+v", usages)
	}
	usageMu.Unlock()
}

func reflectDeepEqualPoint(pts []ProvenancePoint, want ProvenancePoint) bool {
	return len(pts) == 1 && pts[0] == want
}

func TestImportNotesNotBlockedByChatOnlySourceExists(t *testing.T) {
	s := NewStore(t.TempDir())
	extSt := &scriptState{handlers: []func(int, []*schema.Message) (*schema.Message, error){
		func(int, []*schema.Message) (*schema.Message, error) {
			return tcMsg("n", "submit_findings", `{"propositions":[{"id":"p1","name":"NoteNode","statement":"Notes statement survives chat-only liveness","aliases":[]}],"chains":[]}`), nil
		},
	}}
	audSt := &scriptState{handlers: fixedToolHandlers(5, "submit_review", `{"links":[]}`)}
	p := newTestPipeline(t, s, func(cfg *PipelineConfig) {
		// Natural caller wiring: SourceExists checks chat records only and returns false for src_ ids.
		cfg.SourceExists = func(id string) bool { return !strings.HasPrefix(id, "src_") }
		cfg.Models = StageModels{Extractor: &scriptedModel{state: extSt}, Auditor: &scriptedModel{state: audSt}}
	})
	stats, err := p.ImportNotes(context.Background(), NotesInput{FilePath: "/tmp/notes_chat_exists.md", Text: "note body text"})
	if err != nil || stats.Nodes != 1 {
		t.Fatalf("ImportNotes must not invoke chat-only SourceExists on src_ id: stats=%+v err=%v", stats, err)
	}
}
