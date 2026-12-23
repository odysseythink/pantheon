package graph

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

type SourceMessage struct {
	ID       string
	Role     string
	ViewLine string
}

type CoverageSlot struct {
	Message SourceMessage
	FP      string
	Tokens  int
}

type CoverageSummary struct {
	Slots           []CoverageSlot
	Uncovered       []int
	CoveredTokens   int
	UncoveredTokens int
	CoveredCount    int
	UncoveredCount  int
}

func MessageViewLines(m SourceMessage) []string {
	if m.ViewLine == "" {
		return []string{}
	}
	return []string{m.ViewLine}
}

func MessageFingerprint(m SourceMessage) string {
	b, _ := json.Marshal([]any{m.Role, MessageViewLines(m)})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func ViewTokens(lines []string) int {
	if len(lines) == 0 {
		return 0
	}
	n := utf8.RuneCountInString(strings.Join(lines, "\n"))
	if n == 0 {
		return 0
	}
	return (n + 3) / 4
}

func CoverageSlots(messages []SourceMessage) []CoverageSlot {
	out := make([]CoverageSlot, 0, len(messages))
	for _, m := range messages {
		out = append(out, CoverageSlot{Message: m, FP: MessageFingerprint(m), Tokens: ViewTokens(MessageViewLines(m))})
	}
	return out
}

func CoveredSet(entries []CoverageEntry, chatID string) map[string]bool {
	out := map[string]bool{}
	for _, e := range entries {
		if e.ChatID == chatID {
			out[e.FP] = true
		}
	}
	return out
}

func CoverageOf(messages []SourceMessage, entries []CoverageEntry, chatID string) CoverageSummary {
	slots := CoverageSlots(messages)
	covered := CoveredSet(entries, chatID)
	sum := CoverageSummary{Slots: slots, Uncovered: []int{}}
	visibleCount := 0
	for i, slot := range slots {
		if slot.Tokens == 0 {
			continue
		}
		visibleCount++
		if covered[slot.FP] {
			sum.CoveredTokens += slot.Tokens
		} else {
			sum.Uncovered = append(sum.Uncovered, i)
			sum.UncoveredTokens += slot.Tokens
		}
	}
	sum.CoveredCount = visibleCount - len(sum.Uncovered)
	sum.UncoveredCount = len(sum.Uncovered)
	return sum
}

func BatchRuns(slots []CoverageSlot, uncovered []int, budget int) [][]CoverageSlot {
	runs := [][]CoverageSlot{}
	if budget <= 0 || len(uncovered) == 0 {
		return runs
	}
	current := []CoverageSlot{}
	currentTokens := 0
	flush := func() {
		if len(current) > 0 {
			cp := append([]CoverageSlot{}, current...)
			runs = append(runs, cp)
			current = []CoverageSlot{}
			currentTokens = 0
		}
	}
	for _, idx := range uncovered {
		slot := slots[idx]
		if len(current) > 0 && currentTokens+slot.Tokens > budget {
			flush()
		}
		current = append(current, slot)
		currentTokens += slot.Tokens
	}
	flush()
	return runs
}

func BatchTag(batch []CoverageSlot) string {
	h := sha256.New()
	for _, slot := range batch {
		_, _ = h.Write([]byte(slot.FP))
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func BuildTranscriptView(messages []SourceMessage, title string) string {
	lines := make([]string, 0, len(messages))
	for _, m := range messages {
		if m.ViewLine != "" {
			lines = append(lines, m.ViewLine)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	body := strings.Join(lines, "\n\n")
	if title != "" {
		return "# " + title + "\n\n" + body
	}
	return body
}

func SourceDigest(g DerivedGraph, sourceID string) string {
	nameOf := make(map[string]string, len(g.Nodes))
	ours := []GraphNode{}
	ourChains := []GraphChain{}
	for _, n := range g.Nodes {
		nameOf[n.ID] = n.Name
	}
	for _, n := range g.Nodes {
		for _, pt := range n.Provenance {
			if pt.ChatID == sourceID {
				ours = append(ours, n)
				break
			}
		}
	}
	for _, c := range g.Chains {
		for _, pt := range c.Provenance {
			if pt.ChatID == sourceID {
				ourChains = append(ourChains, c)
				break
			}
		}
	}
	if len(ours) == 0 && len(ourChains) == 0 {
		return ""
	}
	nm := func(id string) string {
		if n, ok := nameOf[id]; ok {
			return n
		}
		return id
	}
	lines := []string{"EXISTING NODES FROM THIS SOURCE (reference these ids verbatim in chains):"}
	for _, n := range ours {
		collapsed := strings.Join(strings.Fields(n.Statement), " ")
		lines = append(lines, "  "+n.ID+" | "+n.Name+" | "+collapsed)
	}
	if len(ourChains) > 0 {
		lines = append(lines, "ARGUMENTS ALREADY MERGED (build on these; do not re-derive them):")
		for _, c := range ourChains {
			pNames := make([]string, 0, len(c.Premises))
			for _, p := range c.Premises {
				pNames = append(pNames, nm(p))
			}
			lines = append(lines, "  ["+strings.Join(c.Premises, "+")+" => "+c.Conclusion+"] "+strings.Join(pNames, " & ")+" => "+nm(c.Conclusion))
		}
	}
	return strings.Join(lines, "\n")
}

func ChunkNotes(text string, budget int) []string {
	out := []string{}
	if strings.TrimSpace(text) == "" {
		return out
	}
	if budget <= 0 {
		return []string{text}
	}
	current := ""
	for _, line := range strings.Split(text, "\n") {
		candidate := line
		if current != "" {
			candidate = current + "\n" + line
		}
		if current != "" && ViewTokens([]string{candidate}) > budget {
			out = append(out, current)
			current = line
		} else {
			current = candidate
		}
	}
	if strings.TrimSpace(current) != "" {
		out = append(out, current)
	}
	return out
}

func NotesSourceID(filePath string) string {
	sum := sha256.Sum256([]byte(filePath))
	return "src_" + hex.EncodeToString(sum[:])[:12]
}
