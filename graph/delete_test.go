package graph

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func fileMtime(t *testing.T, p string) time.Time {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.ModTime()
}

func TestDeleteSourcesPreserveGraph(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	_ = s.AppendNode(GraphNode{ID: "n1", Name: "N1", Statement: "S1", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "m1"}}})
	_ = s.AppendChain(chainLine("arg_1", []string{"n1"}, "n2", "t"))
	_ = s.AppendCoverage(CoverageEntry{ChatID: "c1", FP: "fp1", Tokens: 1, FoldedAt: "t"})
	_ = s.AppendCoverage(CoverageEntry{ChatID: "c2", FP: "fp2", Tokens: 1, FoldedAt: "t"})
	_ = s.AppendCheckpoint(SessionCheckpoint{ChatID: "c1", FoldedAt: "t"})
	_ = s.AppendCheckpoint(SessionCheckpoint{ChatID: "c2", FoldedAt: "t"})

	nb, _ := os.ReadFile(filepath.Join(dir, "nodes.jsonl"))
	cb, _ := os.ReadFile(filepath.Join(dir, "chains.jsonl"))
	nm := fileMtime(t, filepath.Join(dir, "nodes.jsonl"))
	cm := fileMtime(t, filepath.Join(dir, "chains.jsonl"))

	stats, err := s.DeleteSources([]string{"c1"}, DeleteModePreserveGraph)
	if err != nil {
		t.Fatal(err)
	}
	if stats.CoverageRemoved != 1 || stats.CheckpointsRemoved != 1 || stats.NodesRemoved != 0 || stats.ChainsRemoved != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	na, _ := os.ReadFile(filepath.Join(dir, "nodes.jsonl"))
	ca, _ := os.ReadFile(filepath.Join(dir, "chains.jsonl"))
	if string(na) != string(nb) || string(ca) != string(cb) ||
		fileMtime(t, filepath.Join(dir, "nodes.jsonl")) != nm || fileMtime(t, filepath.Join(dir, "chains.jsonl")) != cm {
		t.Fatal("preserve-graph touched nodes or chains ledger")
	}
	cov, _ := s.ReadCoverage()
	ck, _ := s.ReadCheckpoints()
	if len(cov) != 1 || cov[0].ChatID != "c2" || len(ck) != 1 || ck[0].ChatID != "c2" {
		t.Fatalf("coverage/checkpoint filtering wrong: %+v %+v", cov, ck)
	}
}

func TestDeleteSourcesDeleteNodesSurvivalAndCreateLine(t *testing.T) {
	s := NewStore(t.TempDir())
	pt := func(c, m string) []ProvenancePoint { return []ProvenancePoint{{ChatID: c, MessageID: m}} }

	// n_shared: create from c1, link from c2
	_ = s.AppendNode(GraphNode{ID: "n_shared", Name: "Shared", Statement: "Canon", Aliases: []string{"s-a"}, CreatedAt: "t1", Provenance: pt("c1", "m1")})
	_ = s.AppendNode(GraphNode{ID: "n_shared", Name: "Shared link", Statement: "S-other", Aliases: []string{}, CreatedAt: "t2", Provenance: pt("c2", "m2")})
	// n_linkonly: create from c2, link from c1 (link line dies, create untouched)
	_ = s.AppendNode(GraphNode{ID: "n_linkonly", Name: "LO", Statement: "LO stmt", Aliases: []string{"lo"}, CreatedAt: "t1", Provenance: pt("c2", "m1")})
	_ = s.AppendNode(GraphNode{ID: "n_linkonly", Name: "LO2", Statement: "LO other", Aliases: []string{}, CreatedAt: "t2", Provenance: pt("c1", "m9")})
	// n_mintedByC1LinkedByC2: create c1 only, link c2 only -> create stripped, link survives, birth reattributed to c2
	_ = s.AppendNode(GraphNode{ID: "n_rebirth", Name: "RB", Statement: "RB stmt", Aliases: []string{"rb-a"}, CreatedAt: "t1", Provenance: pt("c1", "m3")})
	_ = s.AppendNode(GraphNode{ID: "n_rebirth", Name: "RB2", Statement: "RB link", Aliases: []string{}, CreatedAt: "t2", Provenance: pt("c2", "m3")})
	// n_dead: only c1
	_ = s.AppendNode(GraphNode{ID: "n_dead", Name: "Dead", Statement: "D", Aliases: []string{}, CreatedAt: "t1", Provenance: pt("c1", "m5")})

	_ = s.AppendChain(chainLine("arg_dead", []string{"n_shared", "n_dead"}, "n_shared", "t3")) // references dead node -> removed
	_ = s.AppendCoverage(CoverageEntry{ChatID: "c1", FP: "f1", Tokens: 1, FoldedAt: "t"})
	_ = s.WritePositions(map[string]Position{"n_dead": {X: 1, Y: 2}, "arg_dead": {X: 3, Y: 4}, "keep_me": {X: 5, Y: 6}})

	stats, err := s.DeleteSources([]string{"c1"}, DeleteModeDeleteNodes)
	if err != nil {
		t.Fatal(err)
	}
	if stats.NodesRemoved != 1 || stats.ChainsRemoved != 1 || stats.CoverageRemoved != 1 {
		t.Fatalf("stats = %+v", stats)
	}

	nodesRaw, _ := s.ReadNodes()
	countByID := map[string]int{}
	for _, l := range nodesRaw {
		countByID[l.ID]++
	}
	if countByID["n_dead"] != 0 || countByID["n_shared"] != 2 || countByID["n_linkonly"] != 1 || countByID["n_rebirth"] != 2 {
		t.Fatalf("raw node line counts wrong: %v", countByID)
	}
	// create line of n_shared stripped to identity only
	firstShared := nodesRaw[0]
	if firstShared.ID != "n_shared" || firstShared.Name != "Shared" || firstShared.Statement != "Canon" || firstShared.CreatedAt != "t1" ||
		firstShared.Aliases == nil || len(firstShared.Aliases) != 0 || firstShared.Provenance == nil || len(firstShared.Provenance) != 0 {
		t.Fatalf("stripped create line wrong: %+v", firstShared)
	}

	g, _ := s.GetGraph()
	var rb *GraphNode
	for i := range g.Nodes {
		if g.Nodes[i].ID == "n_rebirth" {
			rb = &g.Nodes[i]
		}
	}
	if rb == nil || birthSessionOf(*rb) != "c2" || !reflect.DeepEqual(rb.Provenance, []ProvenancePoint{{ChatID: "c2", MessageID: "m3"}}) {
		t.Fatalf("rebirth provenance wrong: %+v", rb)
	}

	pos, _ := s.ReadPositions()
	if len(pos) != 1 || pos["keep_me"] != (Position{X: 5, Y: 6}) {
		t.Fatalf("positions pruning wrong: %+v", pos)
	}
}

func TestDeleteSourcesPreservesForeignDanglingChainsAndSharedIdentity(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	pt := func(c string) []ProvenancePoint { return []ProvenancePoint{{ChatID: c, MessageID: "m"}} }
	_ = s.AppendNode(GraphNode{ID: "n_dead", Name: "D", Statement: "D", Aliases: []string{}, CreatedAt: "t", Provenance: pt("c1")})
	_ = s.AppendNode(GraphNode{ID: "n_ok", Name: "OK", Statement: "OK", Aliases: []string{}, CreatedAt: "t", Provenance: pt("c2")})
	// chain referencing ghost id (never in nodes ledger) with c1+c2 provenance
	_ = s.AppendChain(GraphChain{ID: "arg_ghost", Premises: []string{"n_ghost"}, Conclusion: "n_ok", CreatedAt: "t", Provenance: append(pt("c1"), pt("c2")...)})
	// empty-provenance chain referencing n_dead -> dies because n_dead dies
	_ = s.AppendChain(GraphChain{ID: "arg_ref_dead", Premises: []string{"n_dead"}, Conclusion: "n_ok", CreatedAt: "t", Provenance: []ProvenancePoint{}})
	// empty-provenance chain not touching dead node -> untouched
	_ = s.AppendChain(GraphChain{ID: "arg_legacy", Premises: []string{"n_ok"}, Conclusion: "n_other", CreatedAt: "t", Provenance: []ProvenancePoint{}})

	stats, err := s.DeleteSources([]string{"c1"}, DeleteModeDeleteNodes)
	if err != nil {
		t.Fatal(err)
	}
	if stats.NodesRemoved != 1 || stats.ChainsRemoved != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	chains, _ := s.ReadChains()
	ids := []string{}
	for _, c := range chains {
		ids = append(ids, c.ID)
	}
	if !reflect.DeepEqual(ids, []string{"arg_ghost", "arg_legacy"}) {
		t.Fatalf("kept chain ids = %v, want [arg_ghost arg_legacy]", ids)
	}
	if !reflect.DeepEqual(chains[0].Provenance, []ProvenancePoint{{ChatID: "c2", MessageID: "m"}}) {
		t.Fatalf("arg_ghost provenance not stripped: %v", chains[0].Provenance)
	}

	// Idempotency + mtime stability on second run
	files := []string{"nodes.jsonl", "chains.jsonl", "coverage.jsonl", "sessions.jsonl"}
	mtimes := map[string]time.Time{}
	for _, f := range files {
		p := filepath.Join(dir, f)
		if _, err := os.Stat(p); err == nil {
			mtimes[f] = fileMtime(t, p)
		}
	}
	time.Sleep(10 * time.Millisecond)
	stats2, err := s.DeleteSources([]string{"c1"}, DeleteModeDeleteNodes)
	if err != nil || stats2 != (DeletionStats{}) {
		t.Fatalf("second run stats = %+v err %v", stats2, err)
	}
	for f, mt := range mtimes {
		if got := fileMtime(t, filepath.Join(dir, f)); !got.Equal(mt) {
			t.Fatalf("mtime of %s moved on no-op delete", f)
		}
	}

	if _, err := s.DeleteSources([]string{"c2"}, DeleteMode("bogus")); err == nil {
		t.Fatal("unknown mode must error")
	}
	s3 := NewStore(t.TempDir())
	_ = s3.AppendNode(GraphNode{ID: "n1", Name: "N", Statement: "S", Aliases: []string{}, CreatedAt: "t", Provenance: pt("c1")})
	if _, err := s3.DeleteChat("c1", DeleteModeDeleteNodes); err != nil {
		t.Fatal(err)
	}
	if n, _ := s3.ReadNodes(); len(n) != 0 {
		t.Fatal("DeleteChat wrapper failed")
	}
}

func TestDeleteNodeFullDeathAndArgumentBranch(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	_ = s.AppendNode(GraphNode{ID: "n_1", Name: "N1", Statement: "S1", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "a"}}})
	_ = s.AppendNode(GraphNode{ID: "n_1", Name: "N1b", Statement: "S1b", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c2", MessageID: "b"}}})
	_ = s.AppendNode(GraphNode{ID: "n_2", Name: "N2", Statement: "S2", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "a"}}})
	_ = s.AppendNode(GraphNode{ID: "n_iso", Name: "Iso", Statement: "I", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "a"}}})

	_ = s.AppendChain(chainLine("arg_p", []string{"n_1"}, "n_2", "t"))
	_ = s.AppendChain(chainLine("arg_c", []string{"n_2"}, "n_1", "t"))
	_ = s.AppendChain(chainLine("arg_ok", []string{"n_2"}, "n_2", "t"))
	_ = s.WritePositions(map[string]Position{"n_1": {X: 1, Y: 1}, "arg_p": {X: 2, Y: 2}, "n_2": {X: 3, Y: 3}})

	nmBefore := fileMtime(t, filepath.Join(dir, "nodes.jsonl"))
	st, err := s.DeleteNode("n_1")
	if err != nil || st.ChainsRemoved != 2 {
		t.Fatalf("DeleteNode stats=%+v err=%v", st, err)
	}
	if fileMtime(t, filepath.Join(dir, "nodes.jsonl")) == nmBefore {
		t.Fatal("nodes ledger mtime should move")
	}
	g, _ := s.GetGraph()
	if len(g.Nodes) != 2 || len(g.Chains) != 1 || g.Chains[0].ID != "arg_ok" {
		t.Fatalf("after node delete graph wrong: nodes=%d chains=%d", len(g.Nodes), len(g.Chains))
	}
	pos, _ := s.ReadPositions()
	if _, ok := pos["n_1"]; ok {
		t.Fatal("position for n_1 not pruned")
	}
	if _, ok := pos["arg_p"]; ok {
		t.Fatal("position for dead chain arg_p not pruned")
	}
	if _, err := s.DeleteNode("n_1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// Isolated node with no referencing chains -> chains.jsonl mtime unchanged
	cmBefore := fileMtime(t, filepath.Join(dir, "chains.jsonl"))
	cb, _ := os.ReadFile(filepath.Join(dir, "chains.jsonl"))
	if _, err := s.DeleteNode("n_iso"); err != nil {
		t.Fatal(err)
	}
	ca, _ := os.ReadFile(filepath.Join(dir, "chains.jsonl"))
	if string(ca) != string(cb) || fileMtime(t, filepath.Join(dir, "chains.jsonl")) != cmBefore {
		t.Fatal("chains ledger rewritten despite no chain changes")
	}

	// Argument branch
	_ = s.AppendChain(chainLine("arg_c1", []string{"n_2"}, "n_2", "t"))
	_ = s.WritePositions(map[string]Position{"arg_c1": {X: 9, Y: 9}})
	ast, err := s.DeleteNode("arg_c1")
	if err != nil || ast.ChainsRemoved != 1 {
		t.Fatalf("arg delete = %+v err %v", ast, err)
	}
	if nodesAfter, _ := s.ReadNodes(); len(nodesAfter) != 1 {
		t.Fatalf("member propositions should survive arg delete: %d", len(nodesAfter))
	}
	if pos, _ := s.ReadPositions(); pos != nil {
		if _, ok := pos["arg_c1"]; ok {
			t.Fatal("arg position not pruned")
		}
	}
	if _, err := s.DeleteNode("arg_nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown arg, got %v", err)
	}
}
