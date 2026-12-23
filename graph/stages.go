package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/eino-contrib/jsonschema"
	"github.com/odysseythink/pantheon/harness/components/model"
	"github.com/odysseythink/pantheon/harness/schema"
)

var (
	ErrNeverSubmitted   = errors.New("graph: stage never submitted")
	ErrModelUnavailable = errors.New("graph: stage model not configured")
	ErrAlreadyRunning   = errors.New("graph: source extraction already running")
)

type Prompts struct {
	Extractor      string
	NotesExtractor string
	Auditor        string
}

type StageModels struct {
	Extractor     model.ToolCallingChatModel
	ExtractorName string
	Auditor       model.ToolCallingChatModel
	AuditorName   string
}

type CallUsage struct {
	InputTokens     int `json:"inputTokens"`
	OutputTokens    int `json:"outputTokens"`
	CacheReadTokens int `json:"cacheReadTokens"`
	ReasoningTokens int `json:"reasoningTokens"`
}

type StageUsage struct {
	Model string      `json:"model"`
	Steps []CallUsage `json:"steps"`
}

type StageUsagePair struct {
	Extractor StageUsage `json:"extractor"`
	Auditor   StageUsage `json:"auditor"`
}

type RunUsage struct {
	SourceID   string         `json:"sourceId"`
	Kind       string         `json:"kind"`
	StartedAt  int64          `json:"startedAt"`
	DurationMs int64          `json:"durationMs"`
	Stats      *EmissionStats `json:"stats,omitempty"`
	Usage      StageUsagePair `json:"usage"`
}

type Phase string

const (
	PhaseQueued     Phase = "queued"
	PhaseExtracting Phase = "extracting"
	PhaseWaiting    Phase = "waiting"
	PhaseAuditing   Phase = "auditing"
	PhaseMerging    Phase = "merging"
)

type RunStatus struct {
	SourceID  string         `json:"sourceId"`
	Kind      string         `json:"kind"`
	Label     string         `json:"label,omitempty"`
	PartIndex int            `json:"partIndex,omitempty"`
	PartTotal int            `json:"partTotal,omitempty"`
	Phase     Phase          `json:"phase"`
	StartedAt int64          `json:"startedAt"`
	Usage     StageUsagePair `json:"usage"`
}

type ExtractRequest struct {
	SourceID        string
	ViewText        string
	BatchMessageIDs map[string]bool
}

type AuditRequest struct {
	SourceID string
	Findings SessionFindings
}

type PipelineConfig struct {
	Store                  *Store
	ResolveSource          SourceResolver
	Models                 StageModels
	Prompts                Prompts
	ChunkTokens            int
	ExtractorMaxIterations int
	AuditorMaxIterations   int
	// SourceExists, when non-nil, is consulted only for session (chat) runs: during
	// pre-flight and immediately before merging each session batch. It is never
	// called with notes "src_" ids (notes sources are upserted by ImportNotes itself).
	// Nil defaults to always true.
	SourceExists func(sourceID string) bool
	OnUsage      func(RunUsage)
	Now          func() time.Time
}

type Pipeline struct {
	store        *Store
	resolve      SourceResolver
	models       StageModels
	prompts      Prompts
	chunkTokens  int
	extMaxIter   int
	audMaxIter   int
	sourceExists func(string) bool
	onUsage      func(RunUsage)
	now          func() time.Time

	mu        sync.Mutex
	inFlight  map[string]context.CancelFunc
	statuses  map[string]RunStatus
	lastStart int64
}

func NewPipeline(cfg PipelineConfig) (*Pipeline, error) {
	if cfg.Store == nil {
		return nil, errors.New("graph: pipeline store is required")
	}
	if cfg.Prompts.Extractor == "" || cfg.Prompts.Auditor == "" {
		return nil, errors.New("graph: extractor and auditor prompts are required")
	}
	chunkTokens := cfg.ChunkTokens
	if chunkTokens <= 0 {
		chunkTokens = 4096
	}
	extMaxIter := cfg.ExtractorMaxIterations
	if extMaxIter <= 0 {
		extMaxIter = 8
	}
	audMaxIter := cfg.AuditorMaxIterations
	if audMaxIter <= 0 {
		audMaxIter = 20
	}
	prompts := cfg.Prompts
	if prompts.NotesExtractor == "" {
		prompts.NotesExtractor = prompts.Extractor
	}
	exists := cfg.SourceExists
	if exists == nil {
		exists = func(string) bool { return true }
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Pipeline{
		store:        cfg.Store,
		resolve:      cfg.ResolveSource,
		models:       cfg.Models,
		prompts:      prompts,
		chunkTokens:  chunkTokens,
		extMaxIter:   extMaxIter,
		audMaxIter:   audMaxIter,
		sourceExists: exists,
		onUsage:      cfg.OnUsage,
		now:          now,
		inFlight:     map[string]context.CancelFunc{},
		statuses:     map[string]RunStatus{},
	}, nil
}

func findingsToolInfo(sessionMode bool) *schema.ToolInfo {
	props := map[string]*jsonschema.Schema{
		"id":        jsStr("Local proposition id, e.g. p1"),
		"name":      jsStr("Short label for this proposition"),
		"statement": jsStr("Precise self-contained statement"),
		"aliases":   jsStrArr("Alternative phrasings"),
	}
	required := []string{"id", "name", "statement"}
	if sessionMode {
		props["messageId"] = jsStr("Message id label copied from the view passage")
		required = append(required, "messageId")
	}
	itemSchema := jsObj(props, required...)
	propsArr := &jsonschema.Schema{
		Type:        "array",
		Description: "New propositions from this view; reference ids already in the digest directly in chains instead of restating them.",
		Items:       itemSchema,
	}
	chainProps := map[string]*jsonschema.Schema{
		"premises": {
			Type:     "array",
			MinItems: u64Ptr(1),
			Items:    jsStr("Proposition id used as a premise"),
		},
		"conclusion": jsStr("Proposition id of the conclusion"),
	}
	chainsArr := &jsonschema.Schema{
		Type:  "array",
		Items: jsObj(chainProps, "premises", "conclusion"),
	}
	root := jsObj(map[string]*jsonschema.Schema{
		"propositions": propsArr,
		"chains":       chainsArr,
	}, "propositions", "chains")
	return &schema.ToolInfo{
		Name:        "submit_findings",
		Desc:        "Submit proposed propositions and their chains once. Both top-level fields are required (use empty arrays when none). If a validation error is returned, correct and call again.",
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(root),
	}
}

func auditToolInfo() *schema.ToolInfo {
	linkArr := &jsonschema.Schema{
		Type: "array",
		Items: jsObj(map[string]*jsonschema.Schema{
			"id":     jsStr("Finding proposition id"),
			"linkTo": jsStr("Existing node id to link to"),
		}, "id", "linkTo"),
	}
	root := jsObj(map[string]*jsonschema.Schema{"links": linkArr}, "links")
	return &schema.ToolInfo{
		Name:        "submit_review",
		Desc:        "Submit identity links from proposed finding ids to existing node ids once. Findings omitted from links create new nodes. Use an empty links array when nothing matches.",
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(root),
	}
}

type propositionWire struct {
	ID        *string  `json:"id"`
	Name      *string  `json:"name"`
	Statement *string  `json:"statement"`
	Aliases   []string `json:"aliases"`
	MessageID *string  `json:"messageId"`
}

type chainWire struct {
	Premises   *[]string `json:"premises"`
	Conclusion *string   `json:"conclusion"`
}

type linkWire struct {
	ID     *string `json:"id"`
	LinkTo *string `json:"linkTo"`
}

func decodeFindings(args string, sessionMode bool) (SessionFindings, string) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(args), &raw); err != nil || raw == nil {
		return SessionFindings{}, "arguments must be a JSON object"
	}
	pRaw, ok := raw["propositions"]
	if !ok || stringsTrimNull(pRaw) {
		return SessionFindings{}, `missing required field "propositions"`
	}
	cRaw, ok := raw["chains"]
	if !ok || stringsTrimNull(cRaw) {
		return SessionFindings{}, `missing required field "chains"`
	}

	var pWire []propositionWire
	if err := json.Unmarshal(pRaw, &pWire); err != nil {
		return SessionFindings{}, "propositions must be an array of objects"
	}
	propositions := make([]ExtractedProposition, 0, len(pWire))
	for _, w := range pWire {
		if w.ID == nil || w.Name == nil || w.Statement == nil {
			return SessionFindings{}, "each proposition requires string fields id, name and statement"
		}
		if sessionMode && w.MessageID == nil {
			return SessionFindings{}, "each proposition requires a string messageId field"
		}
		mid := ""
		if sessionMode {
			mid = *w.MessageID
		}
		propositions = append(propositions, ExtractedProposition{
			ID:        *w.ID,
			Name:      *w.Name,
			Statement: *w.Statement,
			Aliases:   nonNilStrings(w.Aliases),
			MessageID: mid,
		})
	}

	var cWire []chainWire
	if err := json.Unmarshal(cRaw, &cWire); err != nil {
		return SessionFindings{}, "chains must be an array of objects"
	}
	chains := make([]ExtractedChain, 0, len(cWire))
	for _, w := range cWire {
		if w.Premises == nil || w.Conclusion == nil {
			return SessionFindings{}, "each chain requires premises array and conclusion string"
		}
		chains = append(chains, ExtractedChain{Premises: nonNilStrings(*w.Premises), Conclusion: *w.Conclusion})
	}
	return SessionFindings{Propositions: propositions, Chains: chains}, ""
}

func stringsTrimNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func (p *Pipeline) Extract(ctx context.Context, req ExtractRequest) (SessionFindings, error) {
	return p.extractWithUsage(ctx, req, nil)
}

func (p *Pipeline) extractWithUsage(ctx context.Context, req ExtractRequest, rec func(CallUsage)) (SessionFindings, error) {
	if p.models.Extractor == nil {
		return SessionFindings{}, fmt.Errorf("%w: extractor", ErrModelUnavailable)
	}
	if req.ViewText == "" {
		return SessionFindings{Propositions: []ExtractedProposition{}, Chains: []ExtractedChain{}}, nil
	}
	g, err := p.store.GetGraph()
	if err != nil {
		return SessionFindings{}, err
	}
	existingIDs := make(map[string]bool, len(g.Nodes))
	for _, n := range g.Nodes {
		existingIDs[n.ID] = true
	}
	userPrompt := req.ViewText
	if digest := SourceDigest(g, req.SourceID); digest != "" {
		userPrompt = digest + "\n\n" + userPrompt
	}

	sessionMode := req.BatchMessageIDs != nil
	instruction := p.prompts.NotesExtractor
	if sessionMode {
		instruction = p.prompts.Extractor
	}

	var capMu sync.Mutex
	var accepted *SessionFindings
	submitTool := &funcTool{
		info: findingsToolInfo(sessionMode),
		run: func(ctx context.Context, args string) (string, error) {
			capMu.Lock()
			defer capMu.Unlock()
			if accepted != nil {
				return `{"ok":true,"note":"already submitted"}`, nil
			}
			f, problem := decodeFindings(args, sessionMode)
			if problem != "" {
				return errorToolJSON(problem), nil
			}
			if sessionMode {
				if err := validateSessionAnchors(f, req.BatchMessageIDs); err != nil {
					return errorToolJSON(err.Error()), nil
				}
			}
			if err := validateFindingsChains(f, existingIDs); err != nil {
				return errorToolJSON(err.Error()), nil
			}
			fCopy := f
			accepted = &fCopy
			return `{"ok":true}`, nil
		},
	}

	spec := submitAgentSpec{
		agentName:     "graph-extractor",
		instruction:   instruction,
		userPrompt:    userPrompt,
		model:         p.models.Extractor,
		submitTool:    submitTool,
		extraTools:    nil,
		maxIterations: p.extMaxIter,
		hasResult:     func() bool { capMu.Lock(); defer capMu.Unlock(); return accepted != nil },
		onUsage:       rec,
	}
	if err := runSubmitAgent(ctx, spec); err != nil {
		return SessionFindings{}, err
	}
	return *accepted, nil
}

func (p *Pipeline) Audit(ctx context.Context, req AuditRequest) (AuditVerdicts, error) {
	return p.auditWithUsage(ctx, req, nil)
}

func (p *Pipeline) auditWithUsage(ctx context.Context, req AuditRequest, rec func(CallUsage)) (AuditVerdicts, error) {
	if p.models.Auditor == nil {
		return AuditVerdicts{}, fmt.Errorf("%w: auditor", ErrModelUnavailable)
	}
	if len(req.Findings.Propositions) == 0 {
		return AuditVerdicts{Links: []IdentityLink{}}, nil
	}
	review, err := PrepareAuditorReview(p.store, p.resolve, req.Findings.Propositions)
	if err != nil {
		return AuditVerdicts{}, err
	}
	propViews := make([]CandidateProposition, 0, len(req.Findings.Propositions))
	for _, p := range req.Findings.Propositions {
		propViews = append(propViews, CandidateProposition{ID: p.ID, Name: p.Name, Statement: p.Statement, Aliases: nonNilStrings(p.Aliases)})
	}
	payload := struct {
		Propositions []CandidateProposition `json:"propositions"`
		Matches      []AuditorMatch         `json:"matches"`
		Candidates   []CandidateRecord      `json:"candidates"`
	}{
		Propositions: propViews,
		Matches:      review.Initial.Matches,
		Candidates:   review.Initial.Candidates,
	}
	userPromptBytes, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return AuditVerdicts{}, err
	}

	var capMu sync.Mutex
	var accepted *AuditVerdicts
	submitTool := &funcTool{
		info: auditToolInfo(),
		run: func(ctx context.Context, args string) (string, error) {
			capMu.Lock()
			defer capMu.Unlock()
			if accepted != nil {
				return `{"ok":true,"note":"already submitted"}`, nil
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal([]byte(args), &raw); err != nil || raw == nil {
				return errorToolJSON("arguments must be a JSON object"), nil
			}
			lRaw, ok := raw["links"]
			if !ok || stringsTrimNull(lRaw) {
				return errorToolJSON(`missing required field "links"`), nil
			}
			var lw []linkWire
			if err := json.Unmarshal(lRaw, &lw); err != nil {
				return errorToolJSON("links must be an array of objects"), nil
			}
			links := make([]IdentityLink, 0, len(lw))
			for _, l := range lw {
				if l.ID == nil || l.LinkTo == nil {
					return errorToolJSON("each link requires id and linkTo strings"), nil
				}
				links = append(links, IdentityLink{ID: *l.ID, LinkTo: *l.LinkTo})
			}
			v := AuditVerdicts{Links: links}
			accepted = &v
			return `{"ok":true}`, nil
		},
	}

	spec := submitAgentSpec{
		agentName:     "graph-auditor",
		instruction:   p.prompts.Auditor,
		userPrompt:    string(userPromptBytes),
		model:         p.models.Auditor,
		submitTool:    submitTool,
		extraTools:    review.Tools,
		maxIterations: p.audMaxIter,
		hasResult:     func() bool { capMu.Lock(); defer capMu.Unlock(); return accepted != nil },
		onUsage:       rec,
	}
	if err := runSubmitAgent(ctx, spec); err != nil {
		return AuditVerdicts{}, err
	}
	return *accepted, nil
}
