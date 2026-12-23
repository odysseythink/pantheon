package graph

import "errors"

const (
	CurrentFormatVersion = 1
	MinClusterSize       = 3
	CandidatePageSize    = 5
)

var (
	ErrUnsupportedFormat = errors.New("graph: unsupported format version")
	ErrNotFound          = errors.New("graph: not found")
)

type ProvenancePoint struct {
	ChatID    string `json:"chatId"`
	MessageID string `json:"messageId"`
}

type GraphNode struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Statement  string            `json:"statement"`
	Aliases    []string          `json:"aliases"`
	CreatedAt  string            `json:"createdAt"`
	Provenance []ProvenancePoint `json:"provenance"`
}

type GraphChain struct {
	ID         string            `json:"id"`
	Premises   []string          `json:"premises"`
	Conclusion string            `json:"conclusion"`
	Provenance []ProvenancePoint `json:"provenance"`
	CreatedAt  string            `json:"createdAt"`
}

type SessionCheckpoint struct {
	ChatID   string `json:"chatId"`
	FoldedAt string `json:"foldedAt"`
}

type CoverageEntry struct {
	ChatID   string `json:"chatId"`
	FP       string `json:"fp"`
	Tokens   int    `json:"tokens"`
	FoldedAt string `json:"foldedAt"`
}

type NotesSource struct {
	ID         string `json:"id"`
	FilePath   string `json:"filePath"`
	ImportedAt string `json:"importedAt"`
	ContentFP  string `json:"contentFp,omitempty"`
}

type Position struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type GraphEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type ImpLink struct {
	ID         string   `json:"id"`
	Premises   []string `json:"premises"`
	Conclusion string   `json:"conclusion"`
}

type Cluster struct {
	ID      string   `json:"id"`
	Label   *string  `json:"label"`
	Members []string `json:"members"`
}

type GraphSnapshot struct {
	Nodes        []GraphNode         `json:"nodes"`
	Propositions []GraphNode         `json:"propositions"`
	Edges        []GraphEdge         `json:"edges"`
	LogicalEdges []GraphEdge         `json:"logicalEdges"`
	ImpLinks     []ImpLink           `json:"impLinks"`
	Chains       []GraphChain        `json:"chains"`
	Sessions     map[string]string   `json:"sessions"`
	FileSources  map[string]string   `json:"fileSources"`
	NodeSessions map[string][]string `json:"nodeSessions"`
	Clusters     []Cluster           `json:"clusters"`
	Positions    map[string]Position `json:"positions,omitempty"`
}

type ExtractedProposition struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Statement string   `json:"statement"`
	Aliases   []string `json:"aliases"`
	MessageID string   `json:"messageId,omitempty"`
}

type ExtractedChain struct {
	Premises   []string `json:"premises"`
	Conclusion string   `json:"conclusion"`
}

type SessionFindings struct {
	Propositions []ExtractedProposition `json:"propositions"`
	Chains       []ExtractedChain       `json:"chains"`
}

type IdentityLink struct {
	ID     string `json:"id"`
	LinkTo string `json:"linkTo"`
}

type AuditVerdicts struct {
	Links []IdentityLink `json:"links"`
}

type EmissionStats struct {
	Nodes         int `json:"nodes"`
	Chains        int `json:"chains"`
	DroppedChains int `json:"droppedChains,omitempty"`
}

type MergeSource struct {
	FoldedAt string
	// Coverage != nil (including a non-nil empty slice) appends these coverage
	// rows and skips the session checkpoint; Coverage == nil appends a
	// SessionCheckpoint{ChatID: sourceID, FoldedAt: FoldedAt} instead.
	Coverage []CoverageEntry
}

type DerivedGraph struct {
	Nodes  []GraphNode
	Chains []GraphChain
}

type DerivedView struct {
	Nodes        []GraphNode `json:"nodes"`
	Edges        []GraphEdge `json:"edges"`
	LogicalEdges []GraphEdge `json:"logicalEdges"`
	ImpLinks     []ImpLink   `json:"impLinks"`
}

type DeleteMode string

const (
	DeleteModePreserveGraph DeleteMode = "preserve-graph"
	DeleteModeDeleteNodes   DeleteMode = "delete-nodes"
)

type LedgerRewrite struct {
	Nodes       *[]GraphNode
	Chains      *[]GraphChain
	Coverage    *[]CoverageEntry
	Checkpoints *[]SessionCheckpoint
}

type DeletionStats struct {
	NodesRemoved       int `json:"nodesRemoved"`
	ChainsRemoved      int `json:"chainsRemoved"`
	CoverageRemoved    int `json:"coverageRemoved"`
	CheckpointsRemoved int `json:"checkpointsRemoved"`
}

type NodeDeletionStats struct {
	ChainsRemoved int `json:"chainsRemoved"`
}
