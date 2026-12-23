package graph

import "sort"

type SourceMeta struct {
	ID        string
	Name      string
	FilePath  string
	Kind      string
	CreatedAt string
	UpdatedAt string
}

type SourceResolver func(id string) (SourceMeta, bool)

type SessionEntry struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	CreatedAt    string `json:"createdAt,omitempty"`
	UpdatedAt    string `json:"updatedAt,omitempty"`
	Propositions int    `json:"propositions"`
}

type SessionProposition struct {
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
}

func birthSessionOf(n GraphNode) string {
	if len(n.Provenance) == 0 || n.Provenance[0].ChatID == "" {
		return ""
	}
	return n.Provenance[0].ChatID
}

func birthSessionPartition(nodes []GraphNode) []Cluster {
	membersByID := map[string][]string{}
	seenNode := map[string]bool{}
	for _, n := range nodes {
		if seenNode[n.ID] {
			continue
		}
		seenNode[n.ID] = true
		birth := birthSessionOf(n)
		if birth == "" {
			continue
		}
		membersByID[birth] = append(membersByID[birth], n.ID)
	}
	out := make([]Cluster, 0, len(membersByID))
	for id, list := range membersByID {
		sort.Strings(list)
		out = append(out, Cluster{ID: id, Label: nil, Members: list})
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].Members) != len(out[j].Members) {
			return len(out[i].Members) > len(out[j].Members)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func impClusterKey(chain GraphChain, birthOf func(nodeID string) string) string {
	counts := map[string]int{}
	for _, p := range chain.Premises {
		b := birthOf(p)
		if b != "" {
			counts[b]++
		}
	}
	own := ""
	if len(chain.Provenance) > 0 {
		own = chain.Provenance[0].ChatID
	}
	if len(counts) == 0 {
		return own
	}
	maxCount := 0
	for _, c := range counts {
		if c > maxCount {
			maxCount = c
		}
	}
	winners := []string{}
	for id, c := range counts {
		if c == maxCount {
			winners = append(winners, id)
		}
	}
	if len(winners) == 1 {
		return winners[0]
	}
	for _, w := range winners {
		if w == own {
			return w
		}
	}
	sort.Strings(winners)
	return winners[0]
}

func (s *Store) Snapshot(resolve SourceResolver) (GraphSnapshot, error) {
	s.mu.RLock()
	if err := s.assertFormatLocked(); err != nil {
		s.mu.RUnlock()
		return GraphSnapshot{}, err
	}
	nodeLines, err := s.readNodesLocked()
	if err != nil {
		s.mu.RUnlock()
		return GraphSnapshot{}, err
	}
	chainLines, err := s.readChainsLocked()
	if err != nil {
		s.mu.RUnlock()
		return GraphSnapshot{}, err
	}
	positions, err := s.readPositionsLocked()
	if err != nil {
		s.mu.RUnlock()
		return GraphSnapshot{}, err
	}
	s.mu.RUnlock()

	props := MergeNodeLines(nodeLines)
	chains := MergeChainLines(chainLines)
	g := DerivedGraph{Nodes: props, Chains: chains}
	view := DeriveView(g)

	sessions := map[string]string{}
	fileSources := map[string]string{}
	sourceIDs := map[string]bool{}
	seenChatByNode := map[string][]string{}
	for _, n := range view.Nodes {
		seen := map[string]bool{}
		for _, pt := range n.Provenance {
			if !seen[pt.ChatID] {
				seen[pt.ChatID] = true
				sourceIDs[pt.ChatID] = true
				seenChatByNode[n.ID] = append(seenChatByNode[n.ID], pt.ChatID)
			}
		}
	}
	for id := range sourceIDs {
		if resolve == nil {
			continue
		}
		meta, ok := resolve(id)
		if !ok {
			continue
		}
		switch meta.Kind {
		case "chat":
			sessions[id] = meta.Name
		case "file":
			p := meta.FilePath
			if p == "" {
				p = meta.Name
			}
			fileSources[id] = p
		}
	}

	nodeSessions := map[string][]string{}
	for _, n := range view.Nodes {
		known := []string{}
		for _, id := range seenChatByNode[n.ID] {
			if _, ok := sessions[id]; ok {
				known = append(known, id)
			} else if _, ok := fileSources[id]; ok {
				known = append(known, id)
			}
		}
		if len(known) > 0 {
			sort.Strings(known)
			nodeSessions[n.ID] = known
		}
	}

	partition := birthSessionPartition(props)
	clusters := make([]Cluster, 0, len(partition))
	for _, c := range partition {
		if len(c.Members) < MinClusterSize {
			continue
		}
		if title, ok := sessions[c.ID]; ok {
			label := title
			c.Label = &label
		} else if fpath, ok := fileSources[c.ID]; ok {
			label := fpath
			if resolve != nil {
				if meta, okMeta := resolve(c.ID); okMeta && meta.Name != "" {
					label = meta.Name
				}
			}
			c.Label = &label
		}
		clusters = append(clusters, c)
	}

	birthByID := map[string]string{}
	liveProp := map[string]bool{}
	for _, n := range props {
		birthByID[n.ID] = birthSessionOf(n)
		liveProp[n.ID] = true
	}
	clusterIdxByID := map[string]int{}
	for i, c := range clusters {
		clusterIdxByID[c.ID] = i
	}
	for _, chain := range chains {
		if len(chain.Premises) < 2 || !liveProp[chain.Conclusion] {
			continue
		}
		liveOK := true
		for _, p := range chain.Premises {
			if !liveProp[p] {
				liveOK = false
				break
			}
		}
		if !liveOK {
			continue
		}
		key := impClusterKey(chain, func(id string) string { return birthByID[id] })
		if key == "" {
			continue
		}
		if idx, ok := clusterIdxByID[key]; ok {
			clusters[idx].Members = append(clusters[idx].Members, chain.ID)
		}
	}
	for i := range clusters {
		sort.Strings(clusters[i].Members)
	}

	snap := GraphSnapshot{
		Nodes:        view.Nodes,
		Propositions: props,
		Edges:        view.Edges,
		LogicalEdges: view.LogicalEdges,
		ImpLinks:     view.ImpLinks,
		Chains:       chains,
		Sessions:     sessions,
		FileSources:  fileSources,
		NodeSessions: nodeSessions,
		Clusters:     clusters,
	}
	if len(positions) > 0 {
		snap.Positions = positions
	}
	return snap, nil
}

func SessionIndex(g DerivedGraph, resolve SourceResolver) []SessionEntry {
	partition := birthSessionPartition(g.Nodes)
	entries := make([]SessionEntry, 0, len(partition))
	for _, p := range partition {
		e := SessionEntry{ID: p.ID, Name: p.ID, Kind: "file", Propositions: len(p.Members)}
		if resolve != nil {
			if meta, ok := resolve(p.ID); ok {
				e.Name = meta.Name
				if meta.Kind != "" {
					e.Kind = meta.Kind
				} else if meta.FilePath != "" {
					e.Kind = "file"
				} else {
					e.Kind = "chat"
				}
				e.CreatedAt = meta.CreatedAt
				e.UpdatedAt = meta.UpdatedAt
			}
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].UpdatedAt != entries[j].UpdatedAt {
			return entries[i].UpdatedAt > entries[j].UpdatedAt
		}
		if entries[i].CreatedAt != entries[j].CreatedAt {
			return entries[i].CreatedAt > entries[j].CreatedAt
		}
		return entries[i].ID < entries[j].ID
	})
	return entries
}

func SessionPropositions(g DerivedGraph, sessionID string) []SessionProposition {
	out := []SessionProposition{}
	if sessionID == "" {
		return out
	}
	for _, n := range g.Nodes {
		if birthSessionOf(n) == sessionID {
			out = append(out, SessionProposition{NodeID: n.ID, Name: n.Name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeID < out[j].NodeID })
	return out
}
