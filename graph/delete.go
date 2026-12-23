package graph

import (
	"fmt"
	"slices"
	"strings"
)

func filterPoints(points []ProvenancePoint, srcSet map[string]bool) []ProvenancePoint {
	out := make([]ProvenancePoint, 0, len(points))
	for _, pt := range points {
		if !srcSet[pt.ChatID] {
			out = append(out, pt)
		}
	}
	return out
}

func hasSourcePoint(points []ProvenancePoint, srcSet map[string]bool) bool {
	for _, pt := range points {
		if srcSet[pt.ChatID] {
			return true
		}
	}
	return false
}

func (s *Store) DeleteChat(chatID string, mode DeleteMode) (DeletionStats, error) {
	return s.DeleteSources([]string{chatID}, mode)
}

func (s *Store) DeleteSources(sourceIDs []string, mode DeleteMode) (DeletionStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if mode != DeleteModePreserveGraph && mode != DeleteModeDeleteNodes {
		return DeletionStats{}, fmt.Errorf("graph: unknown deletion mode %q", mode)
	}
	if err := s.assertFormatLocked(); err != nil {
		return DeletionStats{}, err
	}
	srcSet := make(map[string]bool, len(sourceIDs))
	for _, id := range sourceIDs {
		srcSet[id] = true
	}
	if len(srcSet) == 0 {
		return DeletionStats{}, nil
	}

	coverage, err := s.readCoverageLocked()
	if err != nil {
		return DeletionStats{}, err
	}
	checkpoints, err := s.readCheckpointsLocked()
	if err != nil {
		return DeletionStats{}, err
	}
	newCoverage := make([]CoverageEntry, 0, len(coverage))
	for _, row := range coverage {
		if !srcSet[row.ChatID] {
			newCoverage = append(newCoverage, row)
		}
	}
	newCheckpoints := make([]SessionCheckpoint, 0, len(checkpoints))
	for _, row := range checkpoints {
		if !srcSet[row.ChatID] {
			newCheckpoints = append(newCheckpoints, row)
		}
	}
	stats := DeletionStats{
		CoverageRemoved:    len(coverage) - len(newCoverage),
		CheckpointsRemoved: len(checkpoints) - len(newCheckpoints),
	}
	bookkeepingChanged := stats.CoverageRemoved > 0 || stats.CheckpointsRemoved > 0

	if mode == DeleteModePreserveGraph {
		if bookkeepingChanged {
			if err := s.rewriteLedgersLocked(LedgerRewrite{Coverage: &newCoverage, Checkpoints: &newCheckpoints}); err != nil {
				return stats, err
			}
		}
		return stats, nil
	}

	nodeLines, err := s.readNodesLocked()
	if err != nil {
		return stats, err
	}
	chainLines, err := s.readChainsLocked()
	if err != nil {
		return stats, err
	}

	touched := false
	for _, l := range nodeLines {
		if hasSourcePoint(l.Provenance, srcSet) {
			touched = true
			break
		}
	}
	if !touched {
		for _, l := range chainLines {
			if hasSourcePoint(l.Provenance, srcSet) {
				touched = true
				break
			}
		}
	}
	if !touched {
		if bookkeepingChanged {
			if err := s.rewriteLedgersLocked(LedgerRewrite{Coverage: &newCoverage, Checkpoints: &newCheckpoints}); err != nil {
				return stats, err
			}
		}
		return stats, nil
	}

	survives := func(points []ProvenancePoint) bool {
		for _, pt := range points {
			if !srcSet[pt.ChatID] {
				return true
			}
		}
		return false
	}

	touchedNodes := map[string]bool{}
	for _, l := range nodeLines {
		if hasSourcePoint(l.Provenance, srcSet) {
			touchedNodes[l.ID] = true
		}
	}
	live := map[string]bool{}
	knownNodeIDs := map[string]bool{}
	for _, l := range nodeLines {
		knownNodeIDs[l.ID] = true
		if !touchedNodes[l.ID] || survives(l.Provenance) {
			live[l.ID] = true
		}
	}

	outNodes := make([]GraphNode, 0, len(nodeLines))
	seen := map[string]bool{}
	for _, line := range nodeLines {
		id := line.ID
		first := !seen[id]
		seen[id] = true
		if !live[id] {
			continue
		}
		points := filterPoints(line.Provenance, srcSet)
		if len(points) == len(line.Provenance) {
			outNodes = append(outNodes, line)
			continue
		}
		if len(points) > 0 {
			cp := line
			cp.Provenance = points
			outNodes = append(outNodes, cp)
			continue
		}
		if first {
			cp := line
			cp.Aliases = []string{}
			cp.Provenance = []ProvenancePoint{}
			outNodes = append(outNodes, cp)
		}
	}

	deadNodes := map[string]bool{}
	for id := range knownNodeIDs {
		if !live[id] {
			deadNodes[id] = true
		}
	}
	stats.NodesRemoved = len(deadNodes)

	outChains := make([]GraphChain, 0, len(chainLines))
	for _, line := range chainLines {
		deadMember := deadNodes[line.Conclusion]
		if !deadMember {
			for _, p := range line.Premises {
				if deadNodes[p] {
					deadMember = true
					break
				}
			}
		}
		if deadMember {
			continue
		}
		points := filterPoints(line.Provenance, srcSet)
		if len(line.Provenance) > 0 && len(points) == 0 {
			continue
		}
		if len(points) == len(line.Provenance) {
			outChains = append(outChains, line)
		} else {
			cp := line
			cp.Provenance = points
			outChains = append(outChains, cp)
		}
	}
	stats.ChainsRemoved = len(chainLines) - len(outChains)

	if err := s.rewriteLedgersLocked(LedgerRewrite{
		Nodes:       &outNodes,
		Chains:      &outChains,
		Coverage:    &newCoverage,
		Checkpoints: &newCheckpoints,
	}); err != nil {
		return stats, err
	}

	positions, err := s.readPositionsLocked()
	if err != nil {
		return stats, err
	}
	liveChainIDs := map[string]bool{}
	for _, l := range outChains {
		liveChainIDs[l.ID] = true
	}
	deadChainIDs := map[string]bool{}
	for _, l := range chainLines {
		if !liveChainIDs[l.ID] {
			deadChainIDs[l.ID] = true
		}
	}
	pruned := map[string]Position{}
	for id, pos := range positions {
		if (live[id] || !knownNodeIDs[id]) && !deadChainIDs[id] {
			pruned[id] = pos
		}
	}
	if len(pruned) != len(positions) {
		if err := s.writePositionsLocked(pruned); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

func (s *Store) DeleteNode(id string) (NodeDeletionStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.assertFormatLocked(); err != nil {
		return NodeDeletionStats{}, err
	}
	chainLines, err := s.readChainsLocked()
	if err != nil {
		return NodeDeletionStats{}, err
	}

	if strings.HasPrefix(id, "arg_") {
		outChains := make([]GraphChain, 0, len(chainLines))
		for _, l := range chainLines {
			if l.ID != id {
				outChains = append(outChains, l)
			}
		}
		if len(outChains) == len(chainLines) {
			return NodeDeletionStats{}, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		if err := s.rewriteLedgersLocked(LedgerRewrite{Chains: &outChains}); err != nil {
			return NodeDeletionStats{}, err
		}
		positions, err := s.readPositionsLocked()
		if err != nil {
			return NodeDeletionStats{}, err
		}
		if _, ok := positions[id]; ok {
			delete(positions, id)
			if err := s.writePositionsLocked(positions); err != nil {
				return NodeDeletionStats{}, err
			}
		}
		return NodeDeletionStats{ChainsRemoved: len(chainLines) - len(outChains)}, nil
	}

	nodeLines, err := s.readNodesLocked()
	if err != nil {
		return NodeDeletionStats{}, err
	}
	found := false
	outNodes := make([]GraphNode, 0, len(nodeLines))
	for _, l := range nodeLines {
		if l.ID == id {
			found = true
		} else {
			outNodes = append(outNodes, l)
		}
	}
	if !found {
		return NodeDeletionStats{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	outChains := make([]GraphChain, 0, len(chainLines))
	for _, l := range chainLines {
		if l.Conclusion == id || slices.Contains(l.Premises, id) {
			continue
		}
		outChains = append(outChains, l)
	}
	rewrite := LedgerRewrite{Nodes: &outNodes}
	if len(outChains) != len(chainLines) {
		rewrite.Chains = &outChains
	}
	if err := s.rewriteLedgersLocked(rewrite); err != nil {
		return NodeDeletionStats{}, err
	}

	positions, err := s.readPositionsLocked()
	if err != nil {
		return NodeDeletionStats{}, err
	}
	liveChainIDs := map[string]bool{}
	for _, l := range outChains {
		liveChainIDs[l.ID] = true
	}
	pruned := map[string]Position{}
	for k, v := range positions {
		if k == id || (strings.HasPrefix(k, "arg_") && !liveChainIDs[k]) {
			continue
		}
		pruned[k] = v
	}
	if len(pruned) != len(positions) {
		if err := s.writePositionsLocked(pruned); err != nil {
			return NodeDeletionStats{}, err
		}
	}
	return NodeDeletionStats{ChainsRemoved: len(chainLines) - len(outChains)}, nil
}
