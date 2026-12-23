package graph

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"time"
)

var graphRandReader io.Reader = rand.Reader

func mintID(prefix string, taken map[string]bool) (string, error) {
	for {
		var b [6]byte
		if _, err := io.ReadFull(graphRandReader, b[:]); err != nil {
			return "", fmt.Errorf("graph: read random bytes for id: %w", err)
		}
		id := prefix + hex.EncodeToString(b[:])
		if !taken[id] {
			taken[id] = true
			return id, nil
		}
	}
}

type simpRule struct {
	key          string
	conclusion   string
	premises     []string
	premiseCount int
}

type chainSimplifier struct {
	lines          []GraphChain
	premisesOf     map[string][][]string
	ancMemo        map[string]map[string]bool
	rules          []simpRule
	rulesByPremise map[string][]int
}

func newChainSimplifier(lines []GraphChain) *chainSimplifier {
	cs := &chainSimplifier{
		lines:          lines,
		premisesOf:     map[string][][]string{},
		ancMemo:        map[string]map[string]bool{},
		rulesByPremise: map[string][]int{},
	}
	seenKey := map[string]bool{}
	for _, l := range lines {
		cs.premisesOf[l.Conclusion] = append(cs.premisesOf[l.Conclusion], l.Premises)
		key := ChainKey(l.Premises, l.Conclusion)
		if seenKey[key] {
			continue
		}
		seenKey[key] = true
		d := distinctStrings(l.Premises)
		ri := len(cs.rules)
		cs.rules = append(cs.rules, simpRule{key: key, conclusion: l.Conclusion, premises: d, premiseCount: len(d)})
		for _, p := range d {
			cs.rulesByPremise[p] = append(cs.rulesByPremise[p], ri)
		}
	}
	return cs
}

func distinctStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (cs *chainSimplifier) ancestorsOf(id string) map[string]bool {
	if m, ok := cs.ancMemo[id]; ok {
		return m
	}
	out := map[string]bool{}
	visited := map[string]bool{id: true}
	queue := []string{id}
	for i := 0; i < len(queue); i++ {
		for _, plist := range cs.premisesOf[queue[i]] {
			for _, p := range plist {
				if !visited[p] {
					visited[p] = true
					out[p] = true
					queue = append(queue, p)
				}
			}
		}
	}
	cs.ancMemo[id] = out
	return out
}

func (cs *chainSimplifier) derivesPremises(available map[string]bool, wanted []string, targetConclusion string, droppedKeys map[string]bool) bool {
	missing := map[string]bool{}
	for _, w := range wanted {
		if !available[w] {
			missing[w] = true
		}
	}
	if len(missing) == 0 {
		return true
	}

	reachable := make(map[string]bool, len(available))
	queue := make([]string, 0, len(available))
	for k := range available {
		reachable[k] = true
		queue = append(queue, k)
	}
	sort.Strings(queue)
	remaining := map[int]int{}
	for i := 0; i < len(queue); i++ {
		x := queue[i]
		for _, ri := range cs.rulesByPremise[x] {
			r := cs.rules[ri]
			if r.conclusion == targetConclusion || droppedKeys[r.key] || reachable[r.conclusion] {
				continue
			}
			rem, ok := remaining[ri]
			if !ok {
				rem = r.premiseCount
			}
			rem--
			if rem > 0 {
				remaining[ri] = rem
				continue
			}
			reachable[r.conclusion] = true
			delete(missing, r.conclusion)
			if len(missing) == 0 {
				return true
			}
			queue = append(queue, r.conclusion)
		}
	}
	return false
}

func SimplifyChains(lines []GraphChain) []GraphChain {
	if len(lines) == 0 {
		return []GraphChain{}
	}
	if len(lines) < 2 {
		return append([]GraphChain{}, lines...)
	}

	cs := newChainSimplifier(lines)
	type candidate struct {
		key      string
		premises []string
		created  string
	}
	byConclusion := map[string][]candidate{}
	conclusionOrder := []string{}
	seenGroup := map[string]bool{}
	for _, l := range lines {
		key := ChainKey(l.Premises, l.Conclusion)
		if seenGroup[key] {
			continue
		}
		seenGroup[key] = true
		if _, exists := byConclusion[l.Conclusion]; !exists {
			conclusionOrder = append(conclusionOrder, l.Conclusion)
		}
		byConclusion[l.Conclusion] = append(byConclusion[l.Conclusion], candidate{key: key, premises: l.Premises, created: l.CreatedAt})
	}

	droppedKeys := map[string]bool{}
	for _, concl := range conclusionOrder {
		cands := byConclusion[concl]
		sort.Slice(cands, func(i, j int) bool {
			if len(cands[i].premises) != len(cands[j].premises) {
				return len(cands[i].premises) < len(cands[j].premises)
			}
			if cands[i].created != cands[j].created {
				return cands[i].created < cands[j].created
			}
			return cands[i].key < cands[j].key
		})

		keepers := []candidate{}
		for _, cand := range cands {
			var alt *candidate
			candSet := map[string]bool{}
			for _, p := range cand.premises {
				candSet[p] = true
			}
			for i := range keepers {
				k := &keepers[i]
				subset := true
				for _, p := range k.premises {
					if !candSet[p] {
						subset = false
						break
					}
				}
				if subset {
					alt = k
					break
				}
				covered := map[string]bool{}
				for _, p := range k.premises {
					covered[p] = true
					for a := range cs.ancestorsOf(p) {
						covered[a] = true
					}
				}
				allCov := true
				for _, p := range cand.premises {
					if !covered[p] {
						allCov = false
						break
					}
				}
				if allCov {
					alt = k
					break
				}
			}
			if alt == nil {
				keepers = append(keepers, cand)
			} else if cs.derivesPremises(candSet, alt.premises, concl, droppedKeys) {
				droppedKeys[cand.key] = true
			}
			// Proof failed: keep neither in keepers nor in droppedKeys (reference rule).
		}
	}

	if len(droppedKeys) == 0 {
		return append([]GraphChain{}, lines...)
	}
	kept := make([]GraphChain, 0, len(lines))
	for _, l := range lines {
		if !droppedKeys[ChainKey(l.Premises, l.Conclusion)] {
			kept = append(kept, l)
		}
	}
	return kept
}

func (s *Store) Merge(sourceID string, findings SessionFindings, verdicts AuditVerdicts, src MergeSource, now time.Time) (EmissionStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stats := EmissionStats{}
	if err := s.assertFormatLocked(); err != nil {
		return stats, err
	}

	nodeLines, err := s.readNodesLocked()
	if err != nil {
		return stats, err
	}
	existingIDs := make(map[string]bool, len(nodeLines))
	for _, n := range nodeLines {
		existingIDs[n.ID] = true
	}

	linkOf := make(map[string]string, len(verdicts.Links))
	for _, l := range verdicts.Links {
		linkOf[l.ID] = l.LinkTo
	}
	mapping := map[string]string{}
	nowStr := now.UTC().Format(time.RFC3339Nano)

	for _, p := range findings.Propositions {
		if _, done := mapping[p.ID]; done {
			continue
		}
		pt := []ProvenancePoint{{ChatID: sourceID, MessageID: p.MessageID}}
		if linkTo, ok := linkOf[p.ID]; ok && existingIDs[linkTo] {
			line := GraphNode{
				ID:         linkTo,
				Name:       p.Name,
				Statement:  p.Statement,
				Aliases:    nonNilStrings(p.Aliases),
				CreatedAt:  nowStr,
				Provenance: pt,
			}
			if err := s.appendNodeLocked(line); err != nil {
				return stats, err
			}
			mapping[p.ID] = linkTo
		} else {
			newID, err := mintID("n_", existingIDs)
			if err != nil {
				return stats, err
			}
			line := GraphNode{
				ID:         newID,
				Name:       p.Name,
				Statement:  p.Statement,
				Aliases:    nonNilStrings(p.Aliases),
				CreatedAt:  nowStr,
				Provenance: pt,
			}
			if err := s.appendNodeLocked(line); err != nil {
				return stats, err
			}
			stats.Nodes++
			mapping[p.ID] = newID
		}
	}

	chainLines, err := s.readChainsLocked()
	if err != nil {
		return stats, err
	}
	idOfKey := map[string]string{}
	assertedByChat := map[string]bool{}
	takenChainIDs := map[string]bool{}
	for _, line := range chainLines {
		key := ChainKey(line.Premises, line.Conclusion)
		if _, ok := idOfKey[key]; !ok {
			idOfKey[key] = line.ID
		}
		takenChainIDs[line.ID] = true
		for _, pt := range line.Provenance {
			if pt.ChatID == sourceID {
				assertedByChat[key] = true
				break
			}
		}
	}

	resolve := func(ep string) string {
		if id, ok := mapping[ep]; ok {
			return id
		}
		if existingIDs[ep] {
			return ep
		}
		return ""
	}

	for _, c := range findings.Chains {
		conclusion := resolve(c.Conclusion)
		if conclusion == "" {
			continue
		}
		premises := []string{}
		for _, p := range c.Premises {
			rp := resolve(p)
			if rp == "" || rp == conclusion || containsString(premises, rp) {
				continue
			}
			premises = append(premises, rp)
		}
		if len(premises) == 0 {
			continue
		}
		key := ChainKey(premises, conclusion)
		if assertedByChat[key] {
			continue
		}
		id, ok := idOfKey[key]
		if !ok {
			id, err = mintID("arg_", takenChainIDs)
			if err != nil {
				return stats, err
			}
		}
		line := GraphChain{
			ID:         id,
			Premises:   premises,
			Conclusion: conclusion,
			Provenance: []ProvenancePoint{{ChatID: sourceID, MessageID: ""}},
			CreatedAt:  nowStr,
		}
		if err := s.appendChainLocked(line); err != nil {
			return stats, err
		}
		idOfKey[key] = id
		assertedByChat[key] = true
		stats.Chains++
	}

	allChains, err := s.readChainsLocked()
	if err != nil {
		return stats, err
	}
	kept := SimplifyChains(allChains)
	if len(kept) != len(allChains) {
		if err := s.rewriteLedgersLocked(LedgerRewrite{Chains: &kept}); err != nil {
			return stats, err
		}
		stats.DroppedChains = len(allChains) - len(kept)
	}

	if src.Coverage != nil {
		for _, e := range src.Coverage {
			if err := s.appendCoverageLocked(e); err != nil {
				return stats, err
			}
		}
	} else {
		if err := s.appendCheckpointLocked(SessionCheckpoint{ChatID: sourceID, FoldedAt: src.FoldedAt}); err != nil {
			return stats, err
		}
	}
	return stats, nil
}
