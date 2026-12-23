package graph

import (
	"reflect"
	"testing"
)

func TestGetGraphMergesLinkAppendNodes(t *testing.T) {
	s := NewStore(t.TempDir())
	err := s.AppendNode(GraphNode{ID: "n_1", Name: "First Name", Statement: "S1", Aliases: []string{"a1"}, CreatedAt: "t1", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "m1"}}})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.AppendNode(GraphNode{ID: "n_1", Name: "Other Name", Statement: "S2", Aliases: []string{"a1", "a2"}, CreatedAt: "t2", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "m1"}, {ChatID: "c2", MessageID: "m2"}}})
	_ = s.AppendNode(GraphNode{ID: "n_2", Name: "Second", Statement: "Other", Aliases: []string{}, CreatedAt: "t3", Provenance: []ProvenancePoint{}})

	g, err := s.GetGraph()
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Nodes) != 2 || g.Nodes[0].ID != "n_1" || g.Nodes[1].ID != "n_2" {
		t.Fatalf("Nodes order/len wrong: %+v", g.Nodes)
	}
	n1 := g.Nodes[0]
	if n1.Name != "First Name" || n1.Statement != "S1" || n1.CreatedAt != "t1" {
		t.Fatalf("identity fields changed: %+v", n1)
	}
	wantAliases := []string{"a1", "S2", "a2"}
	if !reflect.DeepEqual(n1.Aliases, wantAliases) {
		t.Fatalf("Aliases = %v, want %v", n1.Aliases, wantAliases)
	}
	wantProv := []ProvenancePoint{{ChatID: "c1", MessageID: "m1"}, {ChatID: "c2", MessageID: "m2"}}
	if !reflect.DeepEqual(n1.Provenance, wantProv) {
		t.Fatalf("Provenance = %v, want %v", n1.Provenance, wantProv)
	}
}

func TestGetGraphMergesChainsByPremiseSet(t *testing.T) {
	s := NewStore(t.TempDir())
	_ = s.AppendChain(GraphChain{ID: "arg_1", Premises: []string{"n_b", "n_a"}, Conclusion: "n_c", CreatedAt: "t1", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: ""}}})
	_ = s.AppendChain(GraphChain{ID: "arg_2", Premises: []string{"n_a", "n_b"}, Conclusion: "n_c", CreatedAt: "t2", Provenance: []ProvenancePoint{{ChatID: "c2", MessageID: ""}, {ChatID: "c1", MessageID: ""}}})

	g, err := s.GetGraph()
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Chains) != 1 {
		t.Fatalf("expected 1 merged chain, got %d", len(g.Chains))
	}
	c := g.Chains[0]
	if c.ID != "arg_1" || c.CreatedAt != "t1" {
		t.Fatalf("first line identity lost: %+v", c)
	}
	if !reflect.DeepEqual(c.Premises, []string{"n_b", "n_a"}) {
		t.Fatalf("premises order should keep first line: %v", c.Premises)
	}
	wantProv := []ProvenancePoint{{ChatID: "c1", MessageID: ""}, {ChatID: "c2", MessageID: ""}}
	if !reflect.DeepEqual(c.Provenance, wantProv) {
		t.Fatalf("chain provenance = %v, want %v", c.Provenance, wantProv)
	}

	in := []string{"b", "a"}
	k1 := ChainKey(in, "z")
	k2 := ChainKey([]string{"a", "b"}, "z")
	if k1 != k2 || in[0] != "b" {
		t.Fatalf("ChainKey wrong or mutated input: k1=%s in=%v", k1, in)
	}
}

func TestDeriveViewSingleAndMultiPremise(t *testing.T) {
	nodes := []GraphNode{
		{ID: "n_a", Name: "A", Statement: "sa", Aliases: []string{}, Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "m1"}}},
		{ID: "n_b", Name: "B", Statement: "sb", Aliases: []string{}, Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "m2"}}},
		{ID: "n_c", Name: "C", Statement: "sc", Aliases: []string{}, Provenance: []ProvenancePoint{{ChatID: "c2", MessageID: "m3"}}},
	}
	chains := []GraphChain{
		{ID: "arg_1", Premises: []string{"n_a"}, Conclusion: "n_b", CreatedAt: "t1", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: ""}}},
		{ID: "arg_2", Premises: []string{"n_a", "n_b"}, Conclusion: "n_c", CreatedAt: "t2", Provenance: []ProvenancePoint{{ChatID: "c2", MessageID: ""}}},
		{ID: "arg_3", Premises: []string{"n_a", "n_missing"}, Conclusion: "n_c", CreatedAt: "t3", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: ""}}},
	}
	v := DeriveView(DerivedGraph{Nodes: nodes, Chains: chains})
	if len(v.Nodes) != 4 {
		t.Fatalf("view nodes = %d, want 4: %+v", len(v.Nodes), v.Nodes)
	}
	for i, id := range []string{"n_a", "n_b", "n_c", "arg_2"} {
		if v.Nodes[i].ID != id {
			t.Fatalf("view node[%d] = %s, want %s", i, v.Nodes[i].ID, id)
		}
	}
	imp := v.Nodes[3]
	if imp.Name != "⟹" || imp.Statement != "A, B → C" {
		t.Fatalf("imp node label/statement wrong: %+v", imp)
	}
	if imp.Aliases == nil || len(imp.Aliases) != 0 || !reflect.DeepEqual(imp.Provenance, chains[1].Provenance) || imp.CreatedAt != "t2" {
		t.Fatalf("imp node metadata wrong: %+v", imp)
	}

	wantEdges := []GraphEdge{{From: "n_a", To: "n_b"}, {From: "n_a", To: "arg_2"}, {From: "n_b", To: "arg_2"}, {From: "arg_2", To: "n_c"}}
	if !reflect.DeepEqual(v.Edges, wantEdges) {
		t.Fatalf("Edges = %v, want %v", v.Edges, wantEdges)
	}
	wantLogical := []GraphEdge{{From: "n_a", To: "n_b"}, {From: "n_a", To: "n_c"}, {From: "n_b", To: "n_c"}}
	if !reflect.DeepEqual(v.LogicalEdges, wantLogical) {
		t.Fatalf("LogicalEdges = %v, want %v", v.LogicalEdges, wantLogical)
	}
	if len(v.ImpLinks) != 1 || v.ImpLinks[0].ID != "arg_2" || !reflect.DeepEqual(v.ImpLinks[0].Premises, []string{"n_a", "n_b"}) || v.ImpLinks[0].Conclusion != "n_c" {
		t.Fatalf("ImpLinks = %+v", v.ImpLinks)
	}

	nameOf := func(id string) string {
		if id == "n_x" {
			return "XName"
		}
		return id
	}
	if got := FormatChainLine([]string{}, "n_x", nameOf); got != "XName (no premises)" {
		t.Fatalf("empty FormatChainLine = %q", got)
	}
	if got := FormatChainLine([]string{"n_b", "n_unknown"}, "n_x", func(id string) string {
		switch id {
		case "n_b":
			return "Bee"
		case "n_x":
			return "X"
		default:
			return id
		}
	}); got != "Bee, n_unknown → X" {
		t.Fatalf("sorted premises FormatChainLine = %q", got)
	}
}
