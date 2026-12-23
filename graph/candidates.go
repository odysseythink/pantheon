package graph

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"
)

type CandidateProposition struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Statement string   `json:"statement"`
	Aliases   []string `json:"aliases"`
}

type CandidateRequest struct {
	ID     string
	Hints  []string
	Offset int
}

type CandidateMatch struct {
	PropositionID   string   `json:"propositionId"`
	CandidateIDs    []string `json:"candidateIds"`
	Offset          int      `json:"offset"`
	TotalCandidates int      `json:"totalCandidates"`
	HasMore         bool     `json:"hasMore"`
	NextOffset      *int     `json:"nextOffset"`
}

type CandidateRecord struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Statement      string   `json:"statement"`
	MatchedAliases []string `json:"matchedAliases"`
	Sessions       []string `json:"sessions"`
}

type CandidateBatchResult struct {
	Matches    []CandidateMatch  `json:"matches"`
	Candidates []CandidateRecord `json:"candidates"`
}

var candidateWordRe = regexp.MustCompile(`[\p{L}\p{N}]+`)

var candidateStopWords = func() map[string]bool {
	s := "a an the and or of to in on at by for from with as is are was were be been being " +
		"it its this that these those which who whose their them they we our you your " +
		"can could may might must will would should has have had does do did " +
		"such than then when where each every any all also into through"
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}()

func candidateWords(text string) []string {
	normed := strings.ToLower(norm.NFKC.String(text))
	matches := candidateWordRe.FindAllString(normed, -1)
	out := make([]string, 0, len(matches))
	for _, w := range matches {
		if !candidateStopWords[w] {
			out = append(out, w)
		}
	}
	return out
}

type candidateText struct {
	terms  map[string]int
	length int
	alias  string
}

type candidateNodeEntry struct {
	node  GraphNode
	texts []candidateText
}

type candidateHit struct {
	node         GraphNode
	score        float64
	matchedAlias string
}

type CandidateSearch struct {
	entries []candidateNodeEntry
	freq    map[string]int
	avgLen  float64
	n       int
}

func indexCandidateText(text, alias string) candidateText {
	ws := candidateWords(text)
	terms := make(map[string]int, len(ws))
	for _, w := range ws {
		terms[w]++
	}
	return candidateText{terms: terms, length: len(ws), alias: alias}
}

func NewCandidateSearch(nodes []GraphNode) *CandidateSearch {
	cs := &CandidateSearch{
		entries: make([]candidateNodeEntry, 0, len(nodes)),
		freq:    map[string]int{},
		n:       len(nodes),
	}
	totalLen, textCount := 0, 0
	for _, node := range nodes {
		texts := []candidateText{indexCandidateText(node.Name+" "+node.Statement, "")}
		seenAlias := map[string]bool{}
		for _, alias := range node.Aliases {
			if alias == "" || alias == node.Statement || seenAlias[alias] {
				continue
			}
			seenAlias[alias] = true
			texts = append(texts, indexCandidateText(node.Name+" "+alias, alias))
		}
		cs.entries = append(cs.entries, candidateNodeEntry{node: node, texts: texts})

		nodeTerms := map[string]bool{}
		for _, t := range texts {
			totalLen += t.length
			textCount++
			for term := range t.terms {
				nodeTerms[term] = true
			}
		}
		for term := range nodeTerms {
			cs.freq[term]++
		}
	}
	avg := 0.0
	if textCount > 0 {
		avg = float64(totalLen) / float64(textCount)
	}
	if avg == 0 {
		avg = 1
	}
	cs.avgLen = avg
	return cs
}

func (cs *CandidateSearch) query(p CandidateProposition, hints []string) []candidateHit {
	parts := make([]string, 0, 2+len(p.Aliases)+len(hints))
	parts = append(parts, p.Name, p.Statement)
	parts = append(parts, p.Aliases...)
	parts = append(parts, hints...)
	ws := candidateWords(strings.Join(parts, " "))
	qSeen := map[string]bool{}
	qTerms := []string{}
	for _, w := range ws {
		if !qSeen[w] {
			qSeen[w] = true
			qTerms = append(qTerms, w)
		}
	}
	hits := []candidateHit{}
	if len(qTerms) == 0 {
		return hits
	}

	for _, entry := range cs.entries {
		bestScore := 0.0
		matchedAlias := ""
		for _, text := range entry.texts {
			score := 0.0
			for _, term := range qTerms {
				tf := text.terms[term]
				if tf == 0 {
					continue
				}
				df := cs.freq[term]
				idf := math.Log(1 + (float64(cs.n)-float64(df)+0.5)/(float64(df)+0.5))
				score += idf * (float64(tf) * 2.2) / (float64(tf) + 1.2*(0.25+0.75*float64(text.length)/cs.avgLen))
			}
			if score > bestScore {
				bestScore = score
				ma := ""
				if text.alias != "" {
					for _, aw := range candidateWords(text.alias) {
						if qSeen[aw] {
							ma = text.alias
							break
						}
					}
				}
				matchedAlias = ma
			}
		}
		if bestScore > 0 {
			hits = append(hits, candidateHit{node: entry.node, score: bestScore, matchedAlias: matchedAlias})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].node.ID < hits[j].node.ID
	})
	return hits
}

func (cs *CandidateSearch) Batch(props []CandidateProposition, reqs []CandidateRequest) (CandidateBatchResult, error) {
	byID := make(map[string]CandidateProposition, len(props))
	for _, p := range props {
		if _, ok := byID[p.ID]; !ok {
			byID[p.ID] = p
		}
	}
	seenReq := map[string]bool{}
	for _, r := range reqs {
		if _, ok := byID[r.ID]; !ok {
			return CandidateBatchResult{}, fmt.Errorf("unknown proposition id %q", r.ID)
		}
		if seenReq[r.ID] {
			return CandidateBatchResult{}, fmt.Errorf("repeated proposition id %q in batch", r.ID)
		}
		if r.Offset < 0 {
			return CandidateBatchResult{}, fmt.Errorf("offset must be a nonnegative integer")
		}
		seenReq[r.ID] = true
	}

	res := CandidateBatchResult{Matches: make([]CandidateMatch, 0, len(reqs)), Candidates: []CandidateRecord{}}
	candIdx := map[string]int{}
	for _, r := range reqs {
		hits := cs.query(byID[r.ID], r.Hints)
		offset := r.Offset
		start := min(offset, len(hits))
		end := min(offset+CandidatePageSize, len(hits))
		page := hits[start:end]
		candidateIDs := make([]string, 0, len(page))
		for _, h := range page {
			candidateIDs = append(candidateIDs, h.node.ID)
			ci, exists := candIdx[h.node.ID]
			if !exists {
				sessions := []string{}
				seenSess := map[string]bool{}
				for _, pt := range h.node.Provenance {
					if !seenSess[pt.ChatID] {
						seenSess[pt.ChatID] = true
						sessions = append(sessions, pt.ChatID)
					}
				}
				rec := CandidateRecord{
					ID:             h.node.ID,
					Name:           h.node.Name,
					Statement:      h.node.Statement,
					MatchedAliases: []string{},
					Sessions:       sessions,
				}
				ci = len(res.Candidates)
				candIdx[h.node.ID] = ci
				res.Candidates = append(res.Candidates, rec)
			}
			if h.matchedAlias != "" && !containsString(res.Candidates[ci].MatchedAliases, h.matchedAlias) {
				res.Candidates[ci].MatchedAliases = append(res.Candidates[ci].MatchedAliases, h.matchedAlias)
			}
		}
		hasMore := offset+len(page) < len(hits)
		var nextOffset *int
		if hasMore {
			no := offset + len(page)
			nextOffset = &no
		}
		res.Matches = append(res.Matches, CandidateMatch{
			PropositionID:   r.ID,
			CandidateIDs:    candidateIDs,
			Offset:          offset,
			TotalCandidates: len(hits),
			HasMore:         hasMore,
			NextOffset:      nextOffset,
		})
	}
	return res, nil
}
