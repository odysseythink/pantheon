package graph

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestCandidateWordsNFKCStopwordsAndNegation(t *testing.T) {
	got := candidateWords("The Cat and NOT a DOG １２")
	want := []string{"cat", "not", "dog", "12"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("candidateWords = %v, want %v", got, want)
	}
	if w := candidateWords("the and"); w == nil || len(w) != 0 {
		t.Fatalf("all-stopwords input should yield non-nil empty slice, got %v", w)
	}
}

func TestCandidateBatchRankingAndAliasEvidence(t *testing.T) {
	nodes := []GraphNode{
		{ID: "n1", Name: "alpha", Statement: "omega delta", Aliases: []string{}, Provenance: []ProvenancePoint{{ChatID: "c1"}, {ChatID: "c1"}, {ChatID: "c2"}}},
		{ID: "n2", Name: "Thermodynamics", Statement: "Heat", Aliases: []string{"alpha beta gamma uniquephrase", "alpha beta gamma uniquephrase", "Heat"}, Provenance: []ProvenancePoint{{ChatID: "c9"}}},
		{ID: "n3", Name: "Unrelated", Statement: "Photosynthesis uses light", Aliases: []string{}},
	}
	cs := NewCandidateSearch(nodes)

	t.Run("score zero excluded", func(t *testing.T) {
		res, err := cs.Batch([]CandidateProposition{{ID: "p1", Name: "uniquephrase", Statement: "uniquephrase", Aliases: []string{}}}, []CandidateRequest{{ID: "p1"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Matches[0].TotalCandidates != 1 || !reflect.DeepEqual(res.Matches[0].CandidateIDs, []string{"n2"}) {
			t.Fatalf("unexpected matches: %+v", res.Matches)
		}
		for _, c := range res.Candidates {
			if c.ID == "n3" {
				t.Fatal("n3 must not appear")
			}
		}
	})

	t.Run("alias evidence and non-alias match not mislabeled", func(t *testing.T) {
		res, err := cs.Batch(
			[]CandidateProposition{{ID: "q", Name: "alpha", Statement: "beta gamma uniquephrase", Aliases: []string{}}},
			[]CandidateRequest{{ID: "q"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Matches[0].CandidateIDs) == 0 || res.Matches[0].CandidateIDs[0] != "n2" {
			t.Fatalf("n2 should rank first: %v", res.Matches[0].CandidateIDs)
		}
		var r2, r1 *CandidateRecord
		for i := range res.Candidates {
			switch res.Candidates[i].ID {
			case "n2":
				r2 = &res.Candidates[i]
			case "n1":
				r1 = &res.Candidates[i]
			}
		}
		if r2 == nil || !reflect.DeepEqual(r2.MatchedAliases, []string{"alpha beta gamma uniquephrase"}) {
			t.Fatalf("n2 matchedAliases = %+v", r2)
		}
		if r1 == nil || len(r1.MatchedAliases) != 0 || !reflect.DeepEqual(r1.Sessions, []string{"c1", "c2"}) {
			t.Fatalf("n1 record = %+v", r1)
		}
		b, err := json.Marshal(res)
		if err != nil || strings.Contains(string(b), `"matchedAliases":null`) || strings.Contains(string(b), `"sessions":null`) {
			t.Fatalf("JSON null array leaked: %s err %v", b, err)
		}

		// Alias that shares only the repeated node Name must not be marked matchedAlias.
		cs2 := NewCandidateSearch([]GraphNode{{ID: "z", Name: "zeta", Statement: "nothing", Aliases: []string{"unrelated phrase"}}})
		res2, err := cs2.Batch([]CandidateProposition{{ID: "z1", Name: "zeta", Statement: "zeta", Aliases: []string{}}}, []CandidateRequest{{ID: "z1"}})
		if err != nil || len(res2.Candidates) != 1 || len(res2.Candidates[0].MatchedAliases) != 0 {
			t.Fatalf("shared-name-only match wrongly labeled alias: %+v err %v", res2, err)
		}
	})
}

func TestCandidateBatchPaginationAndRequestValidation(t *testing.T) {
	nodes := []GraphNode{}
	for i := 1; i <= 8; i++ {
		nodes = append(nodes, GraphNode{ID: fmt.Sprintf("n_%02d", i), Name: "common", Statement: "zzzquark", Aliases: []string{}})
	}
	nodes = append(nodes, GraphNode{ID: "n_none", Name: "none", Statement: "unrelated", Aliases: []string{}})
	cs := NewCandidateSearch(nodes)
	props := []CandidateProposition{{ID: "p1", Name: "zzzquark", Statement: "zzzquark", Aliases: []string{}}, {ID: "p2", Name: "zzzquark", Statement: "zzzquark", Aliases: []string{}}}

	p1, err := cs.Batch(props, []CandidateRequest{{ID: "p1", Offset: 0}})
	if err != nil {
		t.Fatal(err)
	}
	m := p1.Matches[0]
	if !reflect.DeepEqual(m.CandidateIDs, []string{"n_01", "n_02", "n_03", "n_04", "n_05"}) ||
		m.TotalCandidates != 8 || !m.HasMore || m.NextOffset == nil || *m.NextOffset != 5 || m.Offset != 0 {
		t.Fatalf("page1 wrong: %+v", m)
	}
	p2, err := cs.Batch(props, []CandidateRequest{{ID: "p1", Offset: 5}})
	if err != nil {
		t.Fatal(err)
	}
	m2 := p2.Matches[0]
	if !reflect.DeepEqual(m2.CandidateIDs, []string{"n_06", "n_07", "n_08"}) || m2.HasMore || m2.NextOffset != nil {
		t.Fatalf("page2 wrong: %+v", m2)
	}

	// Dedupe candidates across multiple requests in one batch
	multi, err := cs.Batch(props, []CandidateRequest{{ID: "p1"}, {ID: "p2"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(multi.Matches) != 2 || len(multi.Candidates) != 5 {
		t.Fatalf("dedupe candidates wrong: matches=%d candidates=%d", len(multi.Matches), len(multi.Candidates))
	}

	// Validation failures
	badReqs := [][]CandidateRequest{
		{{ID: "unknown"}},
		{{ID: "p1"}, {ID: "p1"}},
		{{ID: "p1", Offset: -1}},
	}
	for _, br := range badReqs {
		res, err := cs.Batch(props, br)
		if err == nil || res.Matches != nil || res.Candidates != nil {
			t.Fatalf("expected clean error for %+v, got %+v err %v", br, res, err)
		}
	}

	// Duplicate proposition IDs in props -> first wins
	cs2 := NewCandidateSearch([]GraphNode{
		{ID: "n_alpha", Name: "alphaunique", Statement: "alphaunique", Aliases: []string{}},
		{ID: "n_omega", Name: "omegaunique", Statement: "omegaunique", Aliases: []string{}},
	})
	res, err := cs2.Batch(
		[]CandidateProposition{{ID: "dup", Name: "alphaunique", Statement: "alphaunique", Aliases: []string{}}, {ID: "dup", Name: "omegaunique", Statement: "omegaunique", Aliases: []string{}}},
		[]CandidateRequest{{ID: "dup"}},
	)
	if err != nil || len(res.Candidates) != 1 || res.Candidates[0].ID != "n_alpha" {
		t.Fatalf("first duplicate proposition must win: %+v err %v", res, err)
	}
}
