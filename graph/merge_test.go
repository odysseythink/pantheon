package graph

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMergeCreatesLinksAndUnionsProvenance(t *testing.T) {
	s := NewStore(t.TempDir())
	_ = s.AppendNode(GraphNode{ID: "n_old", Name: "OldName", Statement: "Existing", Aliases: []string{"e1"}, CreatedAt: "t0", Provenance: []ProvenancePoint{{ChatID: "c0", MessageID: "m0"}}})
	_ = s.AppendNode(GraphNode{ID: "n_old2", Name: "Old2", Statement: "Old2 stmt", Aliases: []string{}, CreatedAt: "t0", Provenance: []ProvenancePoint{{ChatID: "c0", MessageID: "m0"}}})
	_ = s.AppendChain(GraphChain{ID: "arg_existing", Premises: []string{"n_old"}, Conclusion: "n_old2", CreatedAt: "t0", Provenance: []ProvenancePoint{{ChatID: "c0", MessageID: ""}}})

	beforeNodeLines, _ := s.ReadNodes()
	findings := SessionFindings{
		Propositions: []ExtractedProposition{
			{ID: "p1", Name: "P1", Statement: "S1", Aliases: []string{"a1"}},
			{ID: "p2", Name: "P2 alias", Statement: "S2 phrasing", Aliases: []string{"b1"}, MessageID: "m1"},
			{ID: "p2", Name: "Duplicate", Statement: "Should be ignored", Aliases: []string{"dup"}},
			{ID: "p3", Name: "P3", Statement: "S3"},
		},
		Chains: []ExtractedChain{
			{Premises: []string{"p1"}, Conclusion: "p2"},
			{Premises: []string{"p1", "p1", "p2"}, Conclusion: "p2"},
			{Premises: []string{"p1"}, Conclusion: "n_old"},
			{Premises: []string{"n_old"}, Conclusion: "p1"},
			{Premises: []string{"p_missing"}, Conclusion: "p1"},
			{Premises: []string{"n_old"}, Conclusion: "p_missing"},
		},
	}
	verdicts := AuditVerdicts{Links: []IdentityLink{{ID: "p2", LinkTo: "n_old"}, {ID: "p3", LinkTo: "n_missing"}}}
	entries := []CoverageEntry{{ChatID: "c1", FP: "fp1", Tokens: 3, FoldedAt: "f1"}}
	now := time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC)

	stats, err := s.Merge("c1", findings, verdicts, MergeSource{FoldedAt: "f1", Coverage: entries}, now)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Nodes != 2 || stats.Chains != 2 {
		t.Fatalf("stats = %+v, want Nodes=2 Chains=2", stats)
	}

	afterNodeLines, _ := s.ReadNodes()
	if len(afterNodeLines) != len(beforeNodeLines)+3 {
		t.Fatalf("node lines = %d, want %d (2 creates + 1 link)", len(afterNodeLines), len(beforeNodeLines)+3)
	}

	g, err := s.GetGraph()
	if err != nil {
		t.Fatal(err)
	}
	var nOld *GraphNode
	newIDs := map[string]bool{}
	for i, n := range g.Nodes {
		if n.ID == "n_old" {
			nOld = &g.Nodes[i]
		} else if n.ID != "n_old2" {
			newIDs[n.ID] = true
		}
	}
	if nOld == nil {
		t.Fatal("n_old missing")
	}
	if nOld.Statement != "Existing" || nOld.Name != "OldName" {
		t.Fatalf("link changed canonical fields: %+v", nOld)
	}
	if !containsString(nOld.Aliases, "S2 phrasing") || !containsString(nOld.Aliases, "b1") || containsString(nOld.Aliases, "Should be ignored") {
		t.Fatalf("link aliases wrong: %v", nOld.Aliases)
	}
	wantNOldProv := []ProvenancePoint{{ChatID: "c0", MessageID: "m0"}, {ChatID: "c1", MessageID: "m1"}}
	if !reflect.DeepEqual(nOld.Provenance, wantNOldProv) {
		t.Fatalf("n_old provenance = %v, want %v", nOld.Provenance, wantNOldProv)
	}
	if len(newIDs) != 2 {
		t.Fatalf("expected 2 new nodes, found %d", len(newIDs))
	}

	if len(g.Chains) != 3 {
		t.Fatalf("merged chains = %d, want 3 (1 pre-existing + 2 new)", len(g.Chains))
	}
	for _, c := range g.Chains {
		if c.ID == "arg_existing" {
			continue
		}
		if !strings.HasPrefix(c.ID, "arg_") || len(c.ID) != 16 {
			t.Fatalf("minted chain id = %q", c.ID)
		}
		if !reflect.DeepEqual(c.Provenance, []ProvenancePoint{{ChatID: "c1", MessageID: ""}}) {
			t.Fatalf("new chain provenance = %v", c.Provenance)
		}
	}
	cov, _ := s.ReadCoverage()
	if len(cov) != 1 || cov[0].FP != "fp1" {
		t.Fatalf("coverage not appended: %+v", cov)
	}
}

func TestMergeChainIdentityByKeyAndChatDedupe(t *testing.T) {
	s := NewStore(t.TempDir())
	_ = s.AppendNode(GraphNode{ID: "n_a", Name: "A", Statement: "A", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c0", MessageID: "x"}}})
	_ = s.AppendNode(GraphNode{ID: "n_b", Name: "B", Statement: "B", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c0", MessageID: "y"}}})
	_ = s.AppendNode(GraphNode{ID: "n_c", Name: "C", Statement: "C", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c0", MessageID: "z"}}})

	f1 := SessionFindings{Chains: []ExtractedChain{{Premises: []string{"n_a", "n_b"}, Conclusion: "n_c"}}}
	st1, err := s.Merge("c1", f1, AuditVerdicts{}, MergeSource{FoldedAt: "f1"}, time.Unix(100, 0))
	if err != nil || st1.Chains != 1 {
		t.Fatalf("first merge: %+v err %v", st1, err)
	}
	chains1, _ := s.ReadChains()
	argID := chains1[0].ID

	// Same chat re-asserts same key with permuted premises -> no new line.
	st2, err := s.Merge("c1", SessionFindings{Chains: []ExtractedChain{{Premises: []string{"n_b", "n_a"}, Conclusion: "n_c"}}}, AuditVerdicts{}, MergeSource{FoldedAt: "f2"}, time.Unix(200, 0))
	if err != nil || st2.Chains != 0 {
		t.Fatalf("same chat duplicate should append 0 chains, got %+v err %v", st2, err)
	}

	// Another chat asserts same argument -> link-style append under SAME arg_ id.
	st3, err := s.Merge("c2", SessionFindings{Chains: []ExtractedChain{{Premises: []string{"n_b", "n_a"}, Conclusion: "n_c"}}}, AuditVerdicts{}, MergeSource{FoldedAt: "f3"}, time.Unix(300, 0))
	if err != nil || st3.Chains != 1 {
		t.Fatalf("other chat merge: %+v err %v", st3, err)
	}
	chains3, _ := s.ReadChains()
	if len(chains3) != 2 || chains3[1].ID != argID {
		t.Fatalf("expected reused chain id %s, got %+v", argID, chains3)
	}

	g, _ := s.GetGraph()
	if len(g.Chains) != 1 {
		t.Fatalf("merged chains should be 1, got %d", len(g.Chains))
	}
	if g.Chains[0].ID != argID || len(g.Chains[0].Provenance) != 2 {
		t.Fatalf("merged chain wrong: %+v", g.Chains[0])
	}

	ckpts, _ := s.ReadCheckpoints()
	if len(ckpts) != 3 || ckpts[2].ChatID != "c2" || ckpts[2].FoldedAt != "f3" {
		t.Fatalf("checkpoints with Coverage=nil = %+v", ckpts)
	}
	cov, _ := s.ReadCoverage()
	if len(cov) != 0 {
		t.Fatalf("coverage should stay empty: %+v", cov)
	}
}

func chainLine(id string, premises []string, conclusion, createdAt string) GraphChain {
	return GraphChain{ID: id, Premises: premises, Conclusion: conclusion, CreatedAt: createdAt, Provenance: []ProvenancePoint{{ChatID: "c", MessageID: ""}}}
}

func TestSimplifyChainsSubsetAndDerivedPremises(t *testing.T) {
	t.Run("strict subset and non-overlapping keep", func(t *testing.T) {
		lines := []GraphChain{
			chainLine("arg_a", []string{"X"}, "C", "t1"),
			chainLine("arg_b", []string{"X", "Y"}, "C", "t2"),
			chainLine("arg_d", []string{"P"}, "C", "t1"),
			chainLine("arg_e", []string{"Q"}, "C", "t1"),
		}
		kept := SimplifyChains(lines)
		ids := []string{}
		for _, k := range kept {
			ids = append(ids, k.ID)
		}
		if !reflect.DeepEqual(ids, []string{"arg_a", "arg_d", "arg_e"}) {
			t.Fatalf("kept ids = %v, want [arg_a arg_d arg_e]", ids)
		}
	})

	t.Run("ancestry cover plus proof drops all lines of key", func(t *testing.T) {
		lines := []GraphChain{
			chainLine("arg_ax", []string{"A"}, "X", "2026-01-01T00:00:00Z"),
			chainLine("arg_xy", []string{"X", "Y"}, "C", "2026-01-01T00:00:00Z"),
			chainLine("arg_ay_1", []string{"A", "Y"}, "C", "2026-01-02T00:00:00Z"),
			chainLine("arg_ay_2", []string{"A", "Y"}, "C", "2026-01-03T00:00:00Z"),
		}
		// Give the two lines of arg_ay_1 the same chain key (same premises & conclusion) via distinct IDs.
		lines[2].ID = "arg_ay"
		lines[3].ID = "arg_ay"
		kept := SimplifyChains(lines)
		if len(kept) != 2 || kept[0].ID != "arg_ax" || kept[1].ID != "arg_xy" {
			t.Fatalf("kept = %+v, want arg_ax and arg_xy", kept)
		}
	})

	t.Run("underivable kept", func(t *testing.T) {
		lines := []GraphChain{
			chainLine("arg_1", []string{"X", "Y"}, "C", "t1"),
			chainLine("arg_2", []string{"X"}, "C", "t2"), // [X] subset of [X,Y] drops [X,Y], not [X]
		}
		kept := SimplifyChains(lines)
		if len(kept) != 1 || kept[0].ID != "arg_2" {
			t.Fatalf("kept = %+v", kept)
		}
	})
}

func TestSimplifyChainsCycleAndProofGuards(t *testing.T) {
	t.Run("cycles terminate", func(t *testing.T) {
		lines := []GraphChain{
			chainLine("1", []string{"A"}, "B", "t1"),
			chainLine("2", []string{"B"}, "A", "t2"),
			chainLine("3", []string{"A", "C"}, "D", "t3"),
			chainLine("4", []string{"B"}, "D", "t4"),
		}
		kept := SimplifyChains(lines)
		for _, k := range kept {
			found := false
			for _, orig := range lines {
				if orig.ID == k.ID {
					found = true
				}
			}
			if !found {
				t.Fatalf("kept line not from input: %+v", k)
			}
		}
	})

	t.Run("target conclusion self-proof forbidden", func(t *testing.T) {
		lines := []GraphChain{
			chainLine("arg_k", []string{"X"}, "C", "2026-01-01T00:00:00Z"),
			chainLine("arg_w", []string{"W"}, "C", "2026-01-02T00:00:00Z"),
			chainLine("arg_h", []string{"C"}, "X", "2026-01-01T00:00:00Z"),
		}
		lines[0].ID = "arg_k"
		lines[1].ID = "arg_w"
		lines[2].ID = "arg_h"
		kept := SimplifyChains(lines)
		if len(kept) != 3 {
			t.Fatalf("expected all 3 lines kept (self-proof forbidden), got %+v", kept)
		}
		cs := newChainSimplifier(lines)
		if cs.derivesPremises(map[string]bool{"W": true}, []string{"X"}, "C", nil) {
			t.Fatal("derivesPremises used target conclusion rule to self-prove")
		}
		if !cs.derivesPremises(map[string]bool{"C": true}, []string{"X"}, "OtherTarget", nil) {
			t.Fatal("derivesPremises should derive X from C for a different target")
		}
	})

	t.Run("dropped rules excluded from proofs", func(t *testing.T) {
		lines := []GraphChain{
			chainLine("arg_q", []string{"Q"}, "M", "t"),
			chainLine("arg_m", []string{"M"}, "X", "t"),
		}
		cs := newChainSimplifier(lines)
		if !cs.derivesPremises(map[string]bool{"Q": true}, []string{"X"}, "T", nil) {
			t.Fatal("expected Q -> M -> X derivation")
		}
		dropped := map[string]bool{ChainKey([]string{"Q"}, "M"): true}
		if cs.derivesPremises(map[string]bool{"Q": true}, []string{"X"}, "T", dropped) {
			t.Fatal("dropped rule must not be used")
		}
	})
}

func TestMergeSimplificationRewritesAtomicallyAndCoverageCheckpoint(t *testing.T) {
	s := NewStore(t.TempDir())
	_ = s.AppendChain(chainLine("arg_keep", []string{"X"}, "C", "t1"))
	_ = s.AppendChain(chainLine("arg_drop", []string{"X", "Y"}, "C", "t2"))
	_ = s.AppendChain(chainLine("arg_other", []string{"X"}, "Y", "t1"))

	stats, err := s.Merge("c1", SessionFindings{}, AuditVerdicts{}, MergeSource{
		FoldedAt: "f1",
		Coverage: []CoverageEntry{{ChatID: "c1", FP: "fpa", Tokens: 1, FoldedAt: "fa"}, {ChatID: "c1", FP: "fpb", Tokens: 2, FoldedAt: "fb"}},
	}, time.Unix(1000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if stats.DroppedChains != 1 {
		t.Fatalf("DroppedChains = %d, want 1 (stats %+v)", stats.DroppedChains, stats)
	}
	ch, _ := s.ReadChains()
	if len(ch) != 2 {
		t.Fatalf("chains lines after simplify = %d, want 2: %+v", len(ch), ch)
	}
	cov, _ := s.ReadCoverage()
	if len(cov) != 2 {
		t.Fatalf("coverage lines = %d, want 2", len(cov))
	}
	ck, _ := s.ReadCheckpoints()
	if len(ck) != 0 {
		t.Fatalf("checkpoint must not be written when Coverage non-nil: %+v", ck)
	}

	if _, err := s.Merge("c2", SessionFindings{}, AuditVerdicts{}, MergeSource{FoldedAt: "f9"}, time.Unix(2000, 0)); err != nil {
		t.Fatal(err)
	}
	ck, _ = s.ReadCheckpoints()
	if len(ck) != 1 || ck[0].ChatID != "c2" || ck[0].FoldedAt != "f9" {
		t.Fatalf("checkpoint expected when Coverage=nil: %+v", ck)
	}
}

type errRandReader struct{}

func (errRandReader) Read([]byte) (int, error) { return 0, errors.New("injected rand failure") }

func TestMergePropagatesRandFailureWithoutPanicOrCoverage(t *testing.T) {
	s := NewStore(t.TempDir())
	orig := graphRandReader
	graphRandReader = errRandReader{}
	defer func() { graphRandReader = orig }()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Merge must not panic on rand failure, panicked: %v", r)
		}
	}()
	_, err := s.Merge("c1", SessionFindings{Propositions: []ExtractedProposition{{ID: "p1", Name: "P", Statement: "S"}}}, AuditVerdicts{}, MergeSource{FoldedAt: "f1", Coverage: []CoverageEntry{{ChatID: "c1", FP: "fp", Tokens: 1, FoldedAt: "f1"}}}, testNow())
	if err == nil {
		t.Fatal("expected Merge to return error when crypto/rand fails")
	}
	if cov, _ := s.ReadCoverage(); len(cov) != 0 {
		t.Fatalf("coverage must not be written after failed merge: %+v", cov)
	}
}
