package graph

import (
	"sort"
	"strings"
)

func ChainKey(premises []string, conclusion string) string {
	cp := append([]string(nil), premises...)
	sort.Strings(cp)
	return strings.Join(cp, "+") + ">" + conclusion
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return append([]string{}, in...)
}

func nonNilPoints(in []ProvenancePoint) []ProvenancePoint {
	if in == nil {
		return []ProvenancePoint{}
	}
	return append([]ProvenancePoint{}, in...)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func containsPoint(list []ProvenancePoint, p ProvenancePoint) bool {
	for _, v := range list {
		if v.ChatID == p.ChatID && v.MessageID == p.MessageID {
			return true
		}
	}
	return false
}

func MergeNodeLines(lines []GraphNode) []GraphNode {
	out := make([]GraphNode, 0, len(lines))
	indexByID := make(map[string]int, len(lines))
	for _, line := range lines {
		if idx, ok := indexByID[line.ID]; ok {
			cur := &out[idx]
			phrasings := make([]string, 0, 1+len(line.Aliases))
			phrasings = append(phrasings, line.Statement)
			phrasings = append(phrasings, line.Aliases...)
			for _, ph := range phrasings {
				if ph != "" && !containsString(cur.Aliases, ph) {
					cur.Aliases = append(cur.Aliases, ph)
				}
			}
			for _, pt := range line.Provenance {
				if !containsPoint(cur.Provenance, pt) {
					cur.Provenance = append(cur.Provenance, pt)
				}
			}
			continue
		}
		cp := line
		cp.Aliases = nonNilStrings(line.Aliases)
		cp.Provenance = nonNilPoints(line.Provenance)
		indexByID[line.ID] = len(out)
		out = append(out, cp)
	}
	return out
}

func MergeChainLines(lines []GraphChain) []GraphChain {
	out := make([]GraphChain, 0, len(lines))
	indexByKey := make(map[string]int, len(lines))
	for _, line := range lines {
		key := ChainKey(line.Premises, line.Conclusion)
		if idx, ok := indexByKey[key]; ok {
			cur := &out[idx]
			for _, pt := range line.Provenance {
				if !containsPoint(cur.Provenance, pt) {
					cur.Provenance = append(cur.Provenance, pt)
				}
			}
			continue
		}
		cp := line
		cp.Premises = nonNilStrings(line.Premises)
		cp.Provenance = nonNilPoints(line.Provenance)
		indexByKey[key] = len(out)
		out = append(out, cp)
	}
	return out
}

func (s *Store) GetGraph() (DerivedGraph, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.assertFormatLocked(); err != nil {
		return DerivedGraph{}, err
	}
	nodeLines, err := s.readNodesLocked()
	if err != nil {
		return DerivedGraph{}, err
	}
	chainLines, err := s.readChainsLocked()
	if err != nil {
		return DerivedGraph{}, err
	}
	return DerivedGraph{Nodes: MergeNodeLines(nodeLines), Chains: MergeChainLines(chainLines)}, nil
}

func FormatChainLine(premises []string, conclusion string, nameOf func(id string) string) string {
	sorted := append([]string(nil), premises...)
	sort.Strings(sorted)
	names := make([]string, 0, len(sorted))
	for _, id := range sorted {
		names = append(names, nameOf(id))
	}
	if len(names) == 0 {
		return nameOf(conclusion) + " (no premises)"
	}
	return strings.Join(names, ", ") + " → " + nameOf(conclusion)
}

func DeriveView(g DerivedGraph) DerivedView {
	live := make(map[string]bool, len(g.Nodes))
	names := make(map[string]string, len(g.Nodes))
	for _, n := range g.Nodes {
		live[n.ID] = true
		names[n.ID] = n.Name
	}
	nameOf := func(id string) string {
		if n, ok := names[id]; ok {
			return n
		}
		return id
	}

	nodes := append([]GraphNode{}, g.Nodes...)
	impNodes := []GraphNode{}
	edges := []GraphEdge{}
	logicalEdges := []GraphEdge{}
	impLinks := []ImpLink{}
	logicalSeen := map[string]bool{}

	for _, chain := range g.Chains {
		if !live[chain.Conclusion] {
			continue
		}
		allLive := true
		for _, p := range chain.Premises {
			if !live[p] {
				allLive = false
				break
			}
		}
		if !allLive {
			continue
		}
		for _, p := range chain.Premises {
			key := p + "\x00" + chain.Conclusion
			if !logicalSeen[key] {
				logicalSeen[key] = true
				logicalEdges = append(logicalEdges, GraphEdge{From: p, To: chain.Conclusion})
			}
		}
		if len(chain.Premises) == 1 {
			edges = append(edges, GraphEdge{From: chain.Premises[0], To: chain.Conclusion})
			continue
		}
		impNodes = append(impNodes, GraphNode{
			ID:         chain.ID,
			Name:       "⟹",
			Statement:  FormatChainLine(chain.Premises, chain.Conclusion, nameOf),
			Aliases:    []string{},
			CreatedAt:  chain.CreatedAt,
			Provenance: nonNilPoints(chain.Provenance),
		})
		impLinks = append(impLinks, ImpLink{ID: chain.ID, Premises: nonNilStrings(chain.Premises), Conclusion: chain.Conclusion})
		for _, p := range chain.Premises {
			edges = append(edges, GraphEdge{From: p, To: chain.ID})
		}
		edges = append(edges, GraphEdge{From: chain.ID, To: chain.Conclusion})
	}

	return DerivedView{
		Nodes:        append(nodes, impNodes...),
		Edges:        edges,
		LogicalEdges: logicalEdges,
		ImpLinks:     impLinks,
	}
}
