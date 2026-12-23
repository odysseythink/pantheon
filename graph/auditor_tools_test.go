package graph

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/odysseythink/pantheon/harness/components/tool"
)

func invokeTool(t *testing.T, review *AuditorReview, name, args string) string {
	t.Helper()
	ctx := context.Background()
	for _, bt := range review.Tools {
		info, err := bt.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if info.Name != name {
			continue
		}
		it, ok := bt.(tool.InvokableTool)
		if !ok {
			t.Fatalf("tool %s is not InvokableTool", name)
		}
		out, err := it.InvokableRun(ctx, args)
		if err != nil {
			t.Fatalf("tool %s returned Go error %v (must return text feedback with nil error instead)", name, err)
		}
		return out
	}
	t.Fatalf("tool %s not found", name)
	return ""
}

func assertToolErrorJSON(t *testing.T, out string) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("expected error JSON, got %q: %v", out, err)
	}
	if _, ok := m["error"]; !ok {
		t.Fatalf("expected error key in %s", out)
	}
}

func TestAuditorInitialCandidatesAndFindToolPagination(t *testing.T) {
	s := NewStore(t.TempDir())
	for i := 0; i < 7; i++ {
		_ = s.AppendNode(GraphNode{
			ID:         fmt.Sprintf("n_%02d", i),
			Name:       fmt.Sprintf("zzcommon item %d", i),
			Statement:  fmt.Sprintf("zzcommon proposition number %d", i),
			Aliases:    []string{},
			CreatedAt:  "2026-12-01T00:00:00Z",
			Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "m"}},
		})
	}
	props := []ExtractedProposition{
		{ID: "p1", Name: "zzcommon target", Statement: "zzcommon target statement", Aliases: []string{}},
		{ID: "p1", Name: "duplicate", Statement: "different duplicate text", Aliases: []string{}},
	}
	review, err := PrepareAuditorReview(s, nil, props)
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Initial.Matches) != 1 || review.Initial.Matches[0].PropositionID != "p1" {
		t.Fatalf("Initial.Matches should have single p1: %+v", review.Initial.Matches)
	}
	im := review.Initial.Matches[0]
	if len(im.CandidateIDs) != 5 || im.NextCursor == nil || len(review.Initial.Candidates) != 5 {
		t.Fatalf("Initial first page wrong: %+v", review.Initial)
	}
	firstPage := map[string]bool{}
	for _, id := range im.CandidateIDs {
		firstPage[id] = true
	}

	cur := *im.NextCursor
	page2JSON := invokeTool(t, review, "find_candidates", fmt.Sprintf(`{"propositions":[{"id":"p1","cursor":%q}]}`, cur))
	var page2 AuditorCandidateBatch
	if err := json.Unmarshal([]byte(page2JSON), &page2); err != nil {
		t.Fatalf("page2 not JSON: %s err %v", page2JSON, err)
	}
	if len(page2.Matches) != 1 || len(page2.Matches[0].CandidateIDs) != 2 || page2.Matches[0].NextCursor != nil {
		t.Fatalf("page2 expected remaining 2 candidates and nil cursor: %+v", page2)
	}
	for _, id := range page2.Matches[0].CandidateIDs {
		if firstPage[id] {
			t.Fatalf("page2 overlaps page1 on %s", id)
		}
	}
	if len(page2.Candidates) != 2 || page2.Candidates[0].Statement == "" {
		t.Fatalf("page2 candidates records wrong: %+v", page2.Candidates)
	}

	// cursor + hints conflict
	out := invokeTool(t, review, "find_candidates", fmt.Sprintf(`{"propositions":[{"id":"p1","cursor":%q,"hints":["x"]}]}`, cur))
	assertToolErrorJSON(t, out)
	assertToolErrorJSON(t, invokeTool(t, review, "find_candidates", `{"propositions":[{"id":"p1","cursor":"deadbeef"}]}`))
	assertToolErrorJSON(t, invokeTool(t, review, "find_candidates", `{"propositions":[]}`))
	assertToolErrorJSON(t, invokeTool(t, review, "find_candidates", `{}`))
	assertToolErrorJSON(t, invokeTool(t, review, "find_candidates", `{"propositions":[{"id":"p_unknown"}]}`))
}

func TestAuditorListToolsAndEmptyGraph(t *testing.T) {
	s := NewStore(t.TempDir())
	resolve := func(id string) (SourceMeta, bool) {
		if id == "c1" {
			return SourceMeta{ID: "c1", Name: "Title One", Kind: "chat", CreatedAt: "2099-01-01T00:00:00Z"}, true
		}
		return SourceMeta{}, false
	}
	review, err := PrepareAuditorReview(s, resolve, []ExtractedProposition{})
	if err != nil {
		t.Fatal(err)
	}
	if out := invokeTool(t, review, "list_sessions", `{}`); out != "No sessions have contributed propositions yet." {
		t.Fatalf("empty list_sessions = %q", out)
	}
	if out := invokeTool(t, review, "list_propositions", `{"session":"c1"}`); !strings.Contains(out, "No propositions") {
		t.Fatalf("empty list_propositions = %q", out)
	}
	assertToolErrorJSON(t, invokeTool(t, review, "list_propositions", `{}`))

	_ = s.AppendNode(GraphNode{ID: "n_a", Name: "Alpha", Statement: "Full statement alpha", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "1"}}})
	_ = s.AppendNode(GraphNode{ID: "n_b", Name: "Beta", Statement: "Full statement beta", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "2"}}})
	review2, err := PrepareAuditorReview(s, resolve, []ExtractedProposition{})
	if err != nil {
		t.Fatal(err)
	}
	ls := invokeTool(t, review2, "list_sessions", `{}`)
	if ls != "1 session(s) with graph propositions:\n1. Title One (chat, 2 propositions) - id: c1" || strings.Contains(ls, "2099") {
		t.Fatalf("list_sessions = %q", ls)
	}
	lp := invokeTool(t, review2, "list_propositions", `{"session":"c1"}`)
	if !strings.Contains(lp, "statement:") || !strings.Contains(lp, "Full statement alpha") || !strings.Contains(lp, "n_a") {
		t.Fatalf("list_propositions = %q", lp)
	}
}

func TestCursorTokenRandFailureReturnsErrors(t *testing.T) {
	s := NewStore(t.TempDir())
	for i := 0; i < 6; i++ {
		_ = s.AppendNode(GraphNode{ID: fmt.Sprintf("n%d", i), Name: "common", Statement: "common", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{{ChatID: "c"}}})
	}
	orig := graphRandReader
	graphRandReader = errRandReader{}
	defer func() { graphRandReader = orig }()

	_, err := PrepareAuditorReview(s, nil, []ExtractedProposition{{ID: "p1", Name: "common", Statement: "common", Aliases: []string{}}})
	if err == nil {
		t.Fatal("PrepareAuditorReview must return error when cursor token mint fails, not return a predictable token")
	}

	// Tool-time token failure must return error JSON with nil Go error (not a fake cursor).
	graphRandReader = orig
	review, err := PrepareAuditorReview(s, nil, []ExtractedProposition{{ID: "p1", Name: "common", Statement: "common", Aliases: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	graphRandReader = errRandReader{}
	out := invokeTool(t, review, "find_candidates", `{"propositions":[{"id":"p1","hints":["extra_hint_word"]}]}`)
	assertToolErrorJSON(t, out)
}
