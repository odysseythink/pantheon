package graph

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func ptrSlice[T any](v []T) *[]T { return &v }

func sampleNode(id string) GraphNode {
	return GraphNode{
		ID:         id,
		Name:       "Name " + id,
		Statement:  "Statement " + id,
		Aliases:    []string{"alias " + id},
		CreatedAt:  "2026-12-23T00:00:00Z",
		Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "m1"}},
	}
}

func TestStoreAppendAndReadRawLines(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "graphdir")
	s := NewStore(dir)
	if s.Dir() != dir {
		t.Fatalf("Dir() = %q, want %q", s.Dir(), dir)
	}

	nodes, err := s.ReadNodes()
	if err != nil || nodes == nil || len(nodes) != 0 {
		t.Fatalf("initial ReadNodes = (%v, %v), want empty non-nil", nodes, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("read should not create dir, stat err = %v", err)
	}

	n := sampleNode("n1")
	if err := s.AppendNode(n); err != nil {
		t.Fatal(err)
	}
	c := GraphChain{ID: "arg_1", Premises: []string{"n1"}, Conclusion: "n2", CreatedAt: "2026-12-23T00:00:01Z", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: ""}}}
	if err := s.AppendChain(c); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendCheckpoint(SessionCheckpoint{ChatID: "c1", FoldedAt: "2026-12-23T00:00:02Z"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendCoverage(CoverageEntry{ChatID: "c1", FP: "fp1", Tokens: 5, FoldedAt: "2026-12-23T00:00:03Z"}); err != nil {
		t.Fatal(err)
	}

	gotN, err := s.ReadNodes()
	if err != nil || len(gotN) != 1 || gotN[0].Statement != n.Statement || gotN[0].Aliases[0] != "alias n1" {
		t.Fatalf("ReadNodes = %+v, err %v", gotN, err)
	}
	gotC, err := s.ReadChains()
	if err != nil || len(gotC) != 1 || gotC[0].ID != "arg_1" {
		t.Fatalf("ReadChains = %+v, err %v", gotC, err)
	}
	gotS, err := s.ReadCheckpoints()
	if err != nil || len(gotS) != 1 || gotS[0].ChatID != "c1" {
		t.Fatalf("ReadCheckpoints = %+v, err %v", gotS, err)
	}
	gotV, err := s.ReadCoverage()
	if err != nil || len(gotV) != 1 || gotV[0].FP != "fp1" {
		t.Fatalf("ReadCoverage = %+v, err %v", gotV, err)
	}

	f, err := os.OpenFile(filepath.Join(dir, "nodes.jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"id":"n1","name":"Link name","statement":"Restated","aliases":["b"],"createdAt":"2026-12-23T00:01:00Z","provenance":[{"chatId":"c2","messageId":"m2"}]}` + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	gotN, err = s.ReadNodes()
	if err != nil || len(gotN) != 2 {
		t.Fatalf("expected 2 raw lines for same node id, got %+v err %v", gotN, err)
	}
}

func TestStoreSkipsCorruptAndInvalidLines(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)

	writeLines := func(name string, lines []string) {
		t.Helper()
		content := ""
		for _, l := range lines {
			content += l + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	validNode := `{"id":"ok","name":"N","statement":"S","aliases":["a"],"createdAt":"t","provenance":[{"chatId":"c","messageId":"m"}]}`
	writeLines("nodes.jsonl", []string{
		validNode,
		`{bad json`,
		``,
		`   `,
		`{"id":"x","name":"N","statement":"S","aliases":null,"createdAt":"t","provenance":[]}`,
		`{"id":"x","name":"N","aliases":[],"createdAt":"t","provenance":[]}`,
		`{"id":"x","name":"N","statement":"S","aliases":[],"createdAt":"t","provenance":[{"chatId":"c"}]}`,
		`{"id":"x","name":"N","statement":"S","aliases":[123],"createdAt":"t","provenance":[]}`,
	})
	validChain := `{"id":"arg_1","premises":["ok"],"conclusion":"ok2","createdAt":"t","provenance":[]}`
	writeLines("chains.jsonl", []string{
		validChain,
		`{"id":"arg_2","premises":[],"conclusion":"ok2","createdAt":"t","provenance":[]}`,
		`{"id":"arg_3","premises":[1],"conclusion":"ok2","createdAt":"t","provenance":[]}`,
	})
	writeLines("coverage.jsonl", []string{
		`{"chatId":"c1","fp":"a","tokens":"4","foldedAt":"t"}`,
		`{"chatId":"c1","fp":"b","tokens":4,"foldedAt":"t"}`,
	})
	writeLines("sessions.jsonl", []string{
		`{"chatId":"c1"}`,
		`{"chatId":"c1","foldedAt":"t1"}`,
	})

	files := []string{"nodes.jsonl", "chains.jsonl", "coverage.jsonl", "sessions.jsonl"}
	type snap struct {
		data []byte
		mt   time.Time
	}
	before := map[string]snap{}
	for _, f := range files {
		p := filepath.Join(dir, f)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		before[f] = snap{b, st.ModTime()}
	}

	n, err := s.ReadNodes()
	if err != nil || len(n) != 1 || n[0].ID != "ok" {
		t.Fatalf("ReadNodes = %+v err %v", n, err)
	}
	ch, err := s.ReadChains()
	if err != nil || len(ch) != 1 || ch[0].ID != "arg_1" {
		t.Fatalf("ReadChains = %+v err %v", ch, err)
	}
	cov, err := s.ReadCoverage()
	if err != nil || len(cov) != 1 || cov[0].FP != "b" {
		t.Fatalf("ReadCoverage = %+v err %v", cov, err)
	}
	ses, err := s.ReadCheckpoints()
	if err != nil || len(ses) != 1 || ses[0].FoldedAt != "t1" {
		t.Fatalf("ReadCheckpoints = %+v err %v", ses, err)
	}

	for _, f := range files {
		p := filepath.Join(dir, f)
		b, _ := os.ReadFile(p)
		st, _ := os.Stat(p)
		if !bytes.Equal(b, before[f].data) || !st.ModTime().Equal(before[f].mt) {
			t.Fatalf("read modified ledger %s", f)
		}
	}
}

func TestStoreRewriteLedgersPartialAndClears(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	_ = s.AppendNode(sampleNode("n1"))
	_ = s.AppendChain(GraphChain{ID: "arg_1", Premises: []string{"n1"}, Conclusion: "n2", CreatedAt: "t", Provenance: []ProvenancePoint{}})
	_ = s.AppendCoverage(CoverageEntry{ChatID: "c1", FP: "fp", Tokens: 1, FoldedAt: "t"})
	_ = s.AppendCheckpoint(SessionCheckpoint{ChatID: "c1", FoldedAt: "t"})

	if err := s.RewriteLedgers(LedgerRewrite{Chains: ptrSlice([]GraphChain{})}); err != nil {
		t.Fatal(err)
	}
	ch, err := s.ReadChains()
	if err != nil || len(ch) != 0 {
		t.Fatalf("chains should be empty, got %+v err %v", ch, err)
	}
	st, err := os.Stat(filepath.Join(dir, "chains.jsonl"))
	if err != nil || st.Size() != 0 {
		t.Fatalf("chains file should be 0 bytes, stat %+v err %v", st, err)
	}
	n, _ := s.ReadNodes()
	if len(n) != 1 || n[0].ID != "n1" {
		t.Fatalf("nodes should be untouched, got %+v", n)
	}

	crashFile := filepath.Join(dir, "nodes.jsonl.tmp-crash")
	if err := os.WriteFile(crashFile, []byte("crash"), 0o600); err != nil {
		t.Fatal(err)
	}
	repl := []GraphNode{sampleNode("n2"), sampleNode("n3")}
	newCov := []CoverageEntry{{ChatID: "c2", FP: "f2", Tokens: 2, FoldedAt: "t2"}}
	if err := s.RewriteLedgers(LedgerRewrite{Nodes: &repl, Coverage: &newCov}); err != nil {
		t.Fatal(err)
	}
	gotN, _ := s.ReadNodes()
	if len(gotN) != 2 || gotN[0].ID != "n2" || gotN[1].ID != "n3" {
		t.Fatalf("replaced nodes mismatch: %+v", gotN)
	}
	gotCov, _ := s.ReadCoverage()
	if len(gotCov) != 1 || gotCov[0].FP != "f2" {
		t.Fatalf("replaced coverage mismatch: %+v", gotCov)
	}
	if _, err := os.Stat(crashFile); !os.IsNotExist(err) {
		t.Fatalf("crash leftover should be removed, err %v", err)
	}
	glob, _ := filepath.Glob(filepath.Join(dir, "*tmp*"))
	if len(glob) != 0 {
		t.Fatalf("leftover temp files: %v", glob)
	}
}

func TestStoreFormatStampGuard(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	if _, err := s.ReadNodes(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "format.json")); !os.IsNotExist(err) {
		t.Fatalf("read must not create format.json, err %v", err)
	}

	if err := s.AppendNode(sampleNode("n1")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "format.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) == "" || !bytes.Contains(b, []byte(`"version":1`)) {
		t.Fatalf("format.json = %s", b)
	}

	beforeLedger, _ := os.ReadFile(filepath.Join(dir, "nodes.jsonl"))
	if err := os.WriteFile(filepath.Join(dir, "format.json"), []byte(`{"version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}

	checks := map[string]func() error{
		"ReadNodes":       func() error { _, e := s.ReadNodes(); return e },
		"ReadChains":      func() error { _, e := s.ReadChains(); return e },
		"ReadCoverage":    func() error { _, e := s.ReadCoverage(); return e },
		"ReadCheckpoints": func() error { _, e := s.ReadCheckpoints(); return e },
		"ReadSources":     func() error { _, e := s.ReadSources(); return e },
		"AppendNode":      func() error { return s.AppendNode(sampleNode("n9")) },
		"AppendChain": func() error {
			return s.AppendChain(GraphChain{ID: "arg_9", Premises: []string{"n1"}, Conclusion: "n2", CreatedAt: "t", Provenance: []ProvenancePoint{}})
		},
		"AppendCoverage":   func() error { return s.AppendCoverage(CoverageEntry{ChatID: "c", FP: "f", Tokens: 1, FoldedAt: "t"}) },
		"AppendCheckpoint": func() error { return s.AppendCheckpoint(SessionCheckpoint{ChatID: "c", FoldedAt: "t"}) },
		"RewriteLedgers":   func() error { return s.RewriteLedgers(LedgerRewrite{Nodes: ptrSlice([]GraphNode{})}) },
		"UpsertSource":     func() error { return s.UpsertSource(NotesSource{ID: "src_1", FilePath: "/a", ImportedAt: "t"}) },
		"Merge": func() error {
			_, e := s.Merge("c9", SessionFindings{}, AuditVerdicts{}, MergeSource{FoldedAt: "f"}, time.Now())
			return e
		},
		"DeleteSourcesPreserve": func() error { _, e := s.DeleteSources([]string{"c1"}, DeleteModePreserveGraph); return e },
		"DeleteSourcesDelNodes": func() error { _, e := s.DeleteSources([]string{"c1"}, DeleteModeDeleteNodes); return e },
		"DeleteNode":            func() error { _, e := s.DeleteNode("n1"); return e },
		"GetGraph":              func() error { _, e := s.GetGraph(); return e },
		"Snapshot":              func() error { _, e := s.Snapshot(nil); return e },
	}
	for name, fn := range checks {
		err := fn()
		if !errors.Is(err, ErrUnsupportedFormat) {
			t.Errorf("%s: err = %v, want ErrUnsupportedFormat", name, err)
		}
	}
	afterLedger, _ := os.ReadFile(filepath.Join(dir, "nodes.jsonl"))
	if !bytes.Equal(beforeLedger, afterLedger) {
		t.Fatal("ledger changed during rejected writes")
	}
	entriesBefore, _ := os.ReadDir(dir)
	beforeAll := map[string][]byte{}
	for _, e := range entriesBefore {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		beforeAll[e.Name()] = b
	}
	for _, fn := range checks {
		_ = fn()
	}
	for fname, bb := range beforeAll {
		ab, err := os.ReadFile(filepath.Join(dir, fname))
		if err != nil || !bytes.Equal(bb, ab) {
			t.Fatalf("file %s changed after rejected format-v2 ops (err %v)", fname, err)
		}
	}

	for _, badStamp := range []string{`"corrupt"`, `corrupt`, `{}`} {
		if err := os.WriteFile(filepath.Join(dir, "format.json"), []byte(badStamp), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := s.ReadNodes()
		if err != nil || len(got) != 1 {
			t.Fatalf("bad stamp %s should read as v1, got %v %v", badStamp, got, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "format.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendNode(sampleNode("n4")); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(dir, "format.json"))
	if !bytes.Contains(b, []byte(`"version":1`)) {
		t.Fatalf("format.json not restamped: %s", b)
	}
}

func TestStoreSourcesPositionsAndRevision(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	if got := s.Revision(); got != 0 {
		t.Fatalf("empty revision = %d, want 0", got)
	}

	if err := s.UpsertSource(NotesSource{ID: "src_b", FilePath: "/b.md", ImportedAt: "t1", ContentFP: "legacy"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSource(NotesSource{ID: "src_a", FilePath: "/a.md", ImportedAt: "t2"}); err != nil {
		t.Fatal(err)
	}
	srcs, err := s.ReadSources()
	if err != nil || len(srcs) != 2 || srcs[0].ID != "src_a" || srcs[1].ID != "src_b" {
		t.Fatalf("ReadSources = %+v err %v", srcs, err)
	}
	if srcs[1].ContentFP != "" {
		t.Fatalf("ContentFP must not be persisted, got %q", srcs[1].ContentFP)
	}

	if err := s.WritePositions(map[string]Position{"n1": {X: 1.5, Y: -2.5}}); err != nil {
		t.Fatal(err)
	}
	pos, err := s.ReadPositions()
	if err != nil || len(pos) != 1 || pos["n1"].X != 1.5 || pos["n1"].Y != -2.5 {
		t.Fatalf("ReadPositions = %+v err %v", pos, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "positions.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	pos, err = s.ReadPositions()
	if err != nil || len(pos) != 0 || pos == nil {
		t.Fatalf("corrupt positions should read as empty map, got %+v err %v", pos, err)
	}
	if err := s.WritePositions(map[string]Position{"n2": {X: 3, Y: 4}}); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dir, "positions.json"))
	r1 := s.Revision()
	r2 := s.Revision()
	if r1 != st.ModTime().UnixMilli() || r2 != r1 {
		t.Fatalf("Revision() = %d, %d, want mtime ms %d", r1, r2, st.ModTime().UnixMilli())
	}
}

func TestReadFormatVersionClampsHugeValues(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "format.json"), []byte(`{"version":1e30}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readFormatVersion(dir); got != math.MaxInt32 {
		t.Fatalf("huge positive version should clamp to math.MaxInt32 (%d), got %d", math.MaxInt32, got)
	}
	s := NewStore(dir)
	if _, err := s.ReadNodes(); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("huge version must refuse reads with ErrUnsupportedFormat, got %v", err)
	}
	if err := s.AppendNode(sampleNode("nx")); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("huge version must refuse writes with ErrUnsupportedFormat, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "format.json"), []byte(`{"version":-1e30}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readFormatVersion(dir); got != math.MinInt32 {
		t.Fatalf("huge negative version should clamp to math.MinInt32 (%d), got %d", math.MinInt32, got)
	}
}
