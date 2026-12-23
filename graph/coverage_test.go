package graph

import (
	"strings"
	"testing"
)

func TestCoverageFingerprintParityAndInvisibility(t *testing.T) {
	m1 := SourceMessage{ID: "m1", Role: "assistant", ViewLine: "[m1] hello world"}
	fp1 := MessageFingerprint(m1)
	if fp1 != MessageFingerprint(m1) {
		t.Fatal("fingerprint not deterministic")
	}
	if fp1 == MessageFingerprint(SourceMessage{ID: "m1", Role: "assistant", ViewLine: "[m1] changed"}) {
		t.Fatal("view change must change fingerprint")
	}
	if fp1 == MessageFingerprint(SourceMessage{ID: "m1", Role: "user", ViewLine: "[m1] hello world"}) {
		t.Fatal("role change must change fingerprint")
	}
	if fp1 != MessageFingerprint(SourceMessage{ID: "m1_copy", Role: "assistant", ViewLine: "[m1] hello world"}) {
		t.Fatal("fingerprint formula must be sha256(json([role, viewLines])) only")
	}

	invis := SourceMessage{ID: "u1", Role: "user", ViewLine: ""}
	if lines := MessageViewLines(invis); lines == nil || len(lines) != 0 || ViewTokens(lines) != 0 {
		t.Fatalf("invisible view lines must be empty non-nil: %v", lines)
	}
	if got := ViewTokens([]string{"一二三四五"}); got != 2 {
		t.Fatalf("5 runes tokens = %d, want 2", got)
	}
}

func TestCoverageOfDiffAndBatchRuns(t *testing.T) {
	mk := func(n int) SourceMessage {
		return SourceMessage{ID: strings.Repeat("x", 1), Role: "assistant", ViewLine: strings.Repeat("a", n)}
	}
	msgs := []SourceMessage{mk(12), mk(16), mk(20), mk(24), mk(28), {ID: "invis", Role: "user", ViewLine: ""}}
	slots := CoverageSlots(msgs)
	wantTokens := []int{3, 4, 5, 6, 7, 0}
	for i, w := range wantTokens {
		if slots[i].Tokens != w {
			t.Fatalf("slot[%d] tokens = %d, want %d", i, slots[i].Tokens, w)
		}
	}
	entries := []CoverageEntry{
		{ChatID: "c1", FP: slots[0].FP, Tokens: 3, FoldedAt: "t"},
		{ChatID: "c1", FP: slots[1].FP, Tokens: 4, FoldedAt: "t"},
		{ChatID: "other", FP: slots[2].FP, Tokens: 5, FoldedAt: "t"},
	}
	sum := CoverageOf(msgs, entries, "c1")
	if len(sum.Slots) != 6 || sum.CoveredCount != 2 || sum.UncoveredCount != 3 ||
		sum.CoveredTokens != 7 || sum.UncoveredTokens != 18 {
		t.Fatalf("summary wrong: %+v", sum)
	}
	if len(sum.Uncovered) != 3 || sum.Uncovered[0] != 2 || sum.Uncovered[1] != 3 || sum.Uncovered[2] != 4 {
		t.Fatalf("uncovered indexes = %v, want [2 3 4]", sum.Uncovered)
	}

	batches := BatchRuns(sum.Slots, sum.Uncovered, 11)
	if len(batches) != 2 || len(batches[0]) != 2 || len(batches[1]) != 1 {
		t.Fatalf("batches shape wrong: %+v", batches)
	}
	if batches[0][0].Tokens != 5 || batches[0][1].Tokens != 6 || batches[1][0].Tokens != 7 {
		t.Fatalf("batch contents wrong: %+v", batches)
	}

	over := BatchRuns(sum.Slots, []int{4}, 4)
	if len(over) != 1 || len(over[0]) != 1 || over[0][0].Tokens != 7 {
		t.Fatalf("over-budget single slot must ride alone: %+v", over)
	}
	if empty := BatchRuns(sum.Slots, sum.Uncovered, 0); empty == nil || len(empty) != 0 {
		t.Fatalf("budget<=0 must return non-nil empty: %v", empty)
	}

	tagA := BatchTag(batches[0])
	if len(tagA) != 12 || tagA != BatchTag(batches[0]) || tagA == BatchTag([]CoverageSlot{batches[0][1], batches[0][0]}) {
		t.Fatalf("BatchTag wrong: %q", tagA)
	}
}

func TestBuildTranscriptViewAndSourceDigest(t *testing.T) {
	msgs := []SourceMessage{
		{ID: "m1", ViewLine: "line one"},
		{ID: "m2", ViewLine: ""},
		{ID: "m3", ViewLine: "line two"},
	}
	view := BuildTranscriptView(msgs, "Title")
	if view != "# Title\n\nline one\n\nline two" {
		t.Fatalf("view = %q", view)
	}
	if BuildTranscriptView([]SourceMessage{{ViewLine: ""}}, "T") != "" {
		t.Fatal("empty lines must return empty view")
	}

	g := DerivedGraph{
		Nodes: []GraphNode{
			{ID: "n1", Name: "One", Statement: "multi   line\nstatement", Provenance: []ProvenancePoint{{ChatID: "src_1"}}},
			{ID: "n2", Name: "Two", Statement: "s2", Provenance: []ProvenancePoint{{ChatID: "src_1"}}},
			{ID: "n3", Name: "Other", Statement: "s3", Provenance: []ProvenancePoint{{ChatID: "src_2"}}},
		},
		Chains: []GraphChain{
			{ID: "arg_1", Premises: []string{"n1", "n2"}, Conclusion: "n3", Provenance: []ProvenancePoint{{ChatID: "src_1"}}},
		},
	}
	d := SourceDigest(g, "src_1")
	if !strings.Contains(d, "EXISTING NODES FROM THIS SOURCE") || !strings.Contains(d, "n1 | One | multi line statement") ||
		!strings.Contains(d, "n2 | Two | s2") || strings.Contains(d, "n3 | Other") ||
		!strings.Contains(d, "[n1+n2 => n3]") || !strings.Contains(d, "One & Two => Other") {
		t.Fatalf("digest format wrong:\n%s", d)
	}
	if SourceDigest(g, "src_none") != "" {
		t.Fatal("unknown source digest must be empty")
	}
}

func TestChunkNotesAndSourceID(t *testing.T) {
	l1 := strings.Repeat("a", 12)
	l2 := strings.Repeat("b", 12)
	l3 := strings.Repeat("c", 12)
	l4 := strings.Repeat("L", 80)
	l5 := strings.Repeat("d", 12)
	text := strings.Join([]string{l1, l2, l3, l4, l5}, "\n")
	chunks := ChunkNotes(text, 10)
	if len(chunks) != 3 || strings.Join(chunks, "\n") != text || len(chunks[1]) != 80 {
		t.Fatalf("ChunkNotes wrong: count=%d", len(chunks))
	}
	if c := ChunkNotes("   \n  \n", 10); len(c) != 0 {
		t.Fatalf("whitespace-only notes must yield no chunks: %v", c)
	}

	id1 := NotesSourceID("/a/b.md")
	if id1 != NotesSourceID("/a/b.md") || !strings.HasPrefix(id1, "src_") || len(id1) != 4+12 || id1 == NotesSourceID("/other.md") {
		t.Fatalf("NotesSourceID wrong: %q", id1)
	}
}
