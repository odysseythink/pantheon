package graph

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/eino-contrib/jsonschema"
	orderedmap "github.com/wk8/go-ordered-map/v2"

	"github.com/odysseythink/pantheon/harness/components/tool"
	"github.com/odysseythink/pantheon/harness/schema"
)

type funcTool struct {
	info *schema.ToolInfo
	run  func(ctx context.Context, args string) (string, error)
}

func (t *funcTool) Info(ctx context.Context) (*schema.ToolInfo, error) { return t.info, nil }

func (t *funcTool) InvokableRun(ctx context.Context, args string, opts ...tool.Option) (string, error) {
	return t.run(ctx, args)
}

func errorToolJSON(msg string) string {
	b, err := json.Marshal(map[string]string{"error": msg})
	if err != nil {
		return `{"error":"error"}`
	}
	return string(b)
}

func jsObj(props map[string]*jsonschema.Schema, required ...string) *jsonschema.Schema {
	om := orderedmap.New[string, *jsonschema.Schema]()
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		om.Set(k, props[k])
	}
	if required == nil {
		required = []string{}
	}
	return &jsonschema.Schema{Type: "object", Properties: om, Required: required}
}

func jsStr(desc string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: desc}
}

func jsStrArr(desc string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "array", Description: desc, Items: jsStr("")}
}

func u64Ptr(v uint64) *uint64 { return &v }

func strPtr(s string) *string { return &s }

type AuditorMatch struct {
	PropositionID string   `json:"propositionId"`
	CandidateIDs  []string `json:"candidateIds"`
	NextCursor    *string  `json:"nextCursor"`
}

type AuditorCandidateBatch struct {
	Matches    []AuditorMatch    `json:"matches"`
	Candidates []CandidateRecord `json:"candidates"`
}

type AuditorReview struct {
	Initial AuditorCandidateBatch
	Tools   []tool.BaseTool
}

type findItem struct {
	ID     *string   `json:"id"`
	Hints  *[]string `json:"hints"`
	Cursor *string   `json:"cursor"`
}

func newCursorToken() (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(graphRandReader, b[:]); err != nil {
		return "", fmt.Errorf("graph: read random bytes for cursor token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func PrepareAuditorReview(store *Store, resolve SourceResolver, propositions []ExtractedProposition) (*AuditorReview, error) {
	graphAtStart, err := store.GetGraph()
	if err != nil {
		return nil, err
	}
	search := NewCandidateSearch(graphAtStart.Nodes)
	propsForSearch := make([]CandidateProposition, 0, len(propositions))
	for _, p := range propositions {
		propsForSearch = append(propsForSearch, CandidateProposition{ID: p.ID, Name: p.Name, Statement: p.Statement, Aliases: p.Aliases})
	}

	var mu sync.Mutex
	continuations := map[string]CandidateRequest{}
	tokens := map[string]string{}

	lookup := func(items []findItem) (AuditorCandidateBatch, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(items) == 0 {
			return AuditorCandidateBatch{Matches: []AuditorMatch{}, Candidates: []CandidateRecord{}}, nil
		}
		reqs := make([]CandidateRequest, 0, len(items))
		for _, it := range items {
			if it.ID == nil || strings.TrimSpace(*it.ID) == "" {
				return AuditorCandidateBatch{}, errors.New("each proposition entry requires a non-empty id")
			}
			if it.Cursor != nil {
				if *it.Cursor == "" {
					return AuditorCandidateBatch{}, errors.New("cursor must be non-empty when provided")
				}
				if it.Hints != nil {
					return AuditorCandidateBatch{}, errors.New("cursor continues a fixed query; omit hints or omit cursor")
				}
				q, ok := continuations[*it.Cursor]
				if !ok || q.ID != *it.ID {
					return AuditorCandidateBatch{}, errors.New("unknown cursor for this proposition id")
				}
				q.Hints = nonNilStrings(q.Hints)
				reqs = append(reqs, q)
				continue
			}
			cr := CandidateRequest{ID: *it.ID, Hints: []string{}, Offset: 0}
			if it.Hints != nil {
				cp := make([]string, 0, len(*it.Hints))
				for _, h := range *it.Hints {
					if strings.TrimSpace(h) == "" {
						return AuditorCandidateBatch{}, errors.New("hints must be non-empty strings")
					}
					cp = append(cp, h)
				}
				cr.Hints = cp
			}
			reqs = append(reqs, cr)
		}

		batch, err := search.Batch(propsForSearch, reqs)
		if err != nil {
			return AuditorCandidateBatch{}, err
		}
		out := AuditorCandidateBatch{
			Matches:    make([]AuditorMatch, 0, len(batch.Matches)),
			Candidates: nonNilCandidates(batch.Candidates),
		}
		for i, m := range batch.Matches {
			am := AuditorMatch{
				PropositionID: m.PropositionID,
				CandidateIDs:  append([]string{}, m.CandidateIDs...),
				NextCursor:    nil,
			}
			if m.NextOffset != nil {
				q := reqs[i]
				nextQ := CandidateRequest{ID: q.ID, Hints: nonNilStrings(q.Hints), Offset: *m.NextOffset}
				key := nextQ.ID + "\x00" + strconv.Itoa(nextQ.Offset) + "\x00" + strings.Join(nextQ.Hints, "\x01")
				tok, ok := tokens[key]
				if !ok {
					var terr error
					tok, terr = newCursorToken()
					if terr != nil {
						return AuditorCandidateBatch{}, terr
					}
					tokens[key] = tok
				}
				continuations[tok] = nextQ
				tc := tok
				am.NextCursor = &tc
			}
			out.Matches = append(out.Matches, am)
		}
		return out, nil
	}

	// Initial page: unique proposition ids in first-seen order.
	seenIDs := map[string]bool{}
	initItems := []findItem{}
	for _, p := range propositions {
		if seenIDs[p.ID] {
			continue
		}
		seenIDs[p.ID] = true
		id := p.ID
		initItems = append(initItems, findItem{ID: &id})
	}
	initial, err := lookup(initItems)
	if err != nil {
		return nil, err
	}

	findInfo := &schema.ToolInfo{
		Name: "find_candidates",
		Desc: "Look up existing graph propositions by word overlap with proposed finding text plus optional hints. Each request returns up to five candidates and an optional nextCursor that continues the same fixed query.",
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(jsObj(map[string]*jsonschema.Schema{
			"propositions": {
				Type:        "array",
				Description: "Propositions to look up",
				MinItems:    u64Ptr(1),
				Items: jsObj(map[string]*jsonschema.Schema{
					"id":     jsStr("Finding id to search for"),
					"hints":  jsStrArr("Optional additional words or phrases to search"),
					"cursor": jsStr("Continuation cursor from a previous result"),
				}, "id"),
			},
		}, "propositions")),
	}

	findRun := func(ctx context.Context, args string) (string, error) {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(args), &raw); err != nil || raw == nil {
			return errorToolJSON("invalid JSON arguments"), nil
		}
		propRaw, ok := raw["propositions"]
		if !ok || string(propRaw) == "null" {
			return errorToolJSON("propositions must be a non-empty array"), nil
		}
		var itemsRaw []json.RawMessage
		if err := json.Unmarshal(propRaw, &itemsRaw); err != nil || len(itemsRaw) == 0 {
			return errorToolJSON("propositions must be a non-empty array"), nil
		}
		items := make([]findItem, 0, len(itemsRaw))
		for _, ir := range itemsRaw {
			var it findItem
			if err := json.Unmarshal(ir, &it); err != nil {
				return errorToolJSON("invalid proposition entry in find_candidates"), nil
			}
			items = append(items, it)
		}
		b, err := lookup(items)
		if err != nil {
			return errorToolJSON(err.Error()), nil
		}
		bj, err := json.Marshal(b)
		if err != nil {
			return errorToolJSON(err.Error()), nil
		}
		return string(bj), nil
	}

	listSessionsInfo := &schema.ToolInfo{
		Name:        "list_sessions",
		Desc:        "List source sessions that contributed propositions to the graph, with each session's name, kind, proposition count and id.",
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(jsObj(nil)),
	}
	listSessionsRun := func(ctx context.Context, args string) (string, error) {
		g, err := store.GetGraph()
		if err != nil {
			return errorToolJSON(err.Error()), nil
		}
		list := SessionIndex(g, resolve)
		if len(list) == 0 {
			return "No sessions have contributed propositions yet.", nil
		}
		lines := make([]string, 0, len(list)+1)
		lines = append(lines, fmt.Sprintf("%d session(s) with graph propositions:", len(list)))
		for i, s := range list {
			lines = append(lines, fmt.Sprintf("%d. %s (%s, %d propositions) - id: %s", i+1, s.Name, s.Kind, s.Propositions, s.ID))
		}
		return strings.Join(lines, "\n"), nil
	}

	listPropsInfo := &schema.ToolInfo{
		Name: "list_propositions",
		Desc: "List propositions first recorded in one graph source session, with full statement text, for identity comparison.",
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(jsObj(map[string]*jsonschema.Schema{
			"session": jsStr("Session or source id"),
		}, "session")),
	}
	listPropsRun := func(ctx context.Context, args string) (string, error) {
		var in struct {
			Session *string `json:"session"`
		}
		if err := json.Unmarshal([]byte(args), &in); err != nil || in.Session == nil || strings.TrimSpace(*in.Session) == "" {
			return errorToolJSON("session is required"), nil
		}
		g, err := store.GetGraph()
		if err != nil {
			return errorToolJSON(err.Error()), nil
		}
		sessionID := *in.Session
		born := SessionPropositions(g, sessionID)
		if len(born) == 0 {
			return fmt.Sprintf("No propositions were first recorded in session %q.", sessionID), nil
		}
		nodesByID := make(map[string]GraphNode, len(g.Nodes))
		for _, n := range g.Nodes {
			nodesByID[n.ID] = n
		}
		lines := make([]string, 0, len(born)+1)
		lines = append(lines, fmt.Sprintf("%d propositions first recorded in session %s:", len(born), sessionID))
		for _, p := range born {
			lines = append(lines, fmt.Sprintf("- %s :: %s\n  statement: %s", p.NodeID, p.Name, nodesByID[p.NodeID].Statement))
		}
		return strings.Join(lines, "\n"), nil
	}

	return &AuditorReview{
		Initial: initial,
		Tools: []tool.BaseTool{
			&funcTool{info: findInfo, run: findRun},
			&funcTool{info: listSessionsInfo, run: listSessionsRun},
			&funcTool{info: listPropsInfo, run: listPropsRun},
		},
	}, nil
}

func nonNilCandidates(in []CandidateRecord) []CandidateRecord {
	if in == nil {
		return []CandidateRecord{}
	}
	return in
}
