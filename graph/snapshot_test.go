package graph

import (
	"reflect"
	"testing"
)

func TestSnapshotSourcesAndNodeSessions(t *testing.T) {
	s := NewStore(t.TempDir())
	_ = s.AppendNode(GraphNode{ID: "n1", Name: "N1", Statement: "S1", Aliases: []string{}, CreatedAt: "t1", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "m1"}}})
	_ = s.AppendNode(GraphNode{ID: "n2", Name: "N2", Statement: "S2", Aliases: []string{}, CreatedAt: "t1", Provenance: []ProvenancePoint{{ChatID: "c2", MessageID: "m1"}}})
	_ = s.AppendNode(GraphNode{ID: "n2", Name: "N2 again", Statement: "S2 rephrased", Aliases: []string{}, CreatedAt: "t2", Provenance: []ProvenancePoint{{ChatID: "src_abc", MessageID: ""}}})
	_ = s.AppendNode(GraphNode{ID: "n3", Name: "N3", Statement: "S3", Aliases: []string{}, CreatedAt: "t1", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: "m2"}}})
	_ = s.AppendChain(GraphChain{ID: "arg_multi", Premises: []string{"n1", "n2"}, Conclusion: "n3", CreatedAt: "t2", Provenance: []ProvenancePoint{{ChatID: "c1", MessageID: ""}, {ChatID: "c2", MessageID: ""}}})

	resolveChatOnly := func(id string) (SourceMeta, bool) {
		if id == "c1" {
			return SourceMeta{ID: "c1", Name: "Chat One", Kind: "chat"}, true
		}
		return SourceMeta{}, false
	}

	snap, err := s.Snapshot(resolveChatOnly)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Nodes) != 4 || len(snap.Propositions) != 3 {
		t.Fatalf("nodes=%d propositions=%d, want 4/3", len(snap.Nodes), len(snap.Propositions))
	}
	if !reflect.DeepEqual(snap.Sessions, map[string]string{"c1": "Chat One"}) {
		t.Fatalf("Sessions = %v", snap.Sessions)
	}
	if len(snap.FileSources) != 0 || snap.FileSources == nil {
		t.Fatalf("FileSources should be empty non-nil: %v", snap.FileSources)
	}
	if !reflect.DeepEqual(snap.NodeSessions["n1"], []string{"c1"}) {
		t.Fatalf("NodeSessions[n1] = %v", snap.NodeSessions["n1"])
	}
	if _, ok := snap.NodeSessions["n2"]; ok {
		t.Fatalf("NodeSessions[n2] should be omitted when all its sources are unknown: %v", snap.NodeSessions["n2"])
	}
	if !reflect.DeepEqual(snap.NodeSessions["arg_multi"], []string{"c1"}) {
		t.Fatalf("imp NodeSessions = %v, want [c1]", snap.NodeSessions["arg_multi"])
	}
	if len(snap.Positions) != 0 {
		t.Fatalf("positions should be omitted when empty: %v", snap.Positions)
	}

	resolveWithFile := func(id string) (SourceMeta, bool) {
		switch id {
		case "c1":
			return SourceMeta{ID: "c1", Name: "Chat One", Kind: "chat"}, true
		case "src_abc":
			return SourceMeta{ID: "src_abc", Name: "a", FilePath: "/tmp/a.md", Kind: "file"}, true
		}
		return SourceMeta{}, false
	}
	snap2, err := s.Snapshot(resolveWithFile)
	if err != nil {
		t.Fatal(err)
	}
	if snap2.FileSources["src_abc"] != "/tmp/a.md" {
		t.Fatalf("FileSources = %v", snap2.FileSources)
	}
	if !reflect.DeepEqual(snap2.NodeSessions["n2"], []string{"src_abc"}) {
		t.Fatalf("subtest B NodeSessions[n2] = %v, want [src_abc]", snap2.NodeSessions["n2"])
	}
}

func TestSnapshotClusters(t *testing.T) {
	s := NewStore(t.TempDir())
	prov := func(chat, mid string) []ProvenancePoint { return []ProvenancePoint{{ChatID: chat, MessageID: mid}} }
	mk := func(id, chat, mid string) GraphNode {
		return GraphNode{ID: id, Name: id, Statement: "stmt " + id, Aliases: []string{}, CreatedAt: "t1", Provenance: prov(chat, mid)}
	}
	_ = s.AppendNode(mk("p1", "c1", "m1"))
	_ = s.AppendNode(mk("p2", "c1", "m2"))
	_ = s.AppendNode(mk("p2", "c2", "m9")) // link line from c2 must not change birth session c1
	_ = s.AppendNode(mk("p3", "c1", "m3"))
	_ = s.AppendNode(mk("p4", "c2", "m4"))
	_ = s.AppendNode(mk("p5", "c2", "m5"))
	_ = s.AppendNode(GraphNode{ID: "p6", Name: "p6", Statement: "orphan", Aliases: []string{}, CreatedAt: "t1", Provenance: []ProvenancePoint{}})
	_ = s.AppendChain(GraphChain{ID: "arg_tie", Premises: []string{"p1", "p4"}, Conclusion: "p3", CreatedAt: "t2", Provenance: prov("c1", "")})
	_ = s.AppendChain(GraphChain{ID: "arg_c2", Premises: []string{"p4", "p5"}, Conclusion: "p1", CreatedAt: "t3", Provenance: prov("c2", "")})

	resolve := func(id string) (SourceMeta, bool) {
		switch id {
		case "c1":
			return SourceMeta{ID: "c1", Name: "Chat One", Kind: "chat"}, true
		case "c2":
			return SourceMeta{ID: "c2", Name: "Chat Two", Kind: "chat"}, true
		}
		return SourceMeta{}, false
	}

	snap, err := s.Snapshot(resolve)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Clusters) != 1 {
		t.Fatalf("expected only c1 hull cluster, got %+v", snap.Clusters)
	}
	c := snap.Clusters[0]
	if c.ID != "c1" || c.Label == nil || *c.Label != "Chat One" {
		t.Fatalf("cluster label wrong: %+v", c)
	}
	wantMembers := []string{"arg_tie", "p1", "p2", "p3"}
	if !reflect.DeepEqual(c.Members, wantMembers) {
		t.Fatalf("c1 members = %v, want %v", c.Members, wantMembers)
	}

	// Unknown source (ghost) with 3 members gets a cluster with nil Label; no-provenance nodes stay unclustered.
	s2 := NewStore(t.TempDir())
	for _, id := range []string{"g1", "g2", "g3"} {
		_ = s2.AppendNode(mk(id, "ghost", id))
	}
	_ = s2.AppendNode(GraphNode{ID: "lone", Name: "lone", Statement: "x", Aliases: []string{}, CreatedAt: "t", Provenance: []ProvenancePoint{}})
	snap2, err := s2.Snapshot(func(id string) (SourceMeta, bool) { return SourceMeta{}, false })
	if err != nil {
		t.Fatal(err)
	}
	if len(snap2.Clusters) != 1 || snap2.Clusters[0].ID != "ghost" || snap2.Clusters[0].Label != nil {
		t.Fatalf("ghost cluster should exist with nil label: %+v", snap2.Clusters)
	}
	if len(snap2.Clusters[0].Members) != 3 {
		t.Fatalf("lone unprovenanced node leaked into cluster: %v", snap2.Clusters[0].Members)
	}
}
