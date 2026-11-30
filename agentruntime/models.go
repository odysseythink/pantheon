// Package agentruntime is the product-neutral kernel for hosting external
// CLI coding agents: the ACP v1 client (JSON-RPC 2.0 over stdio), platform
// process management, and the driver/session/event abstraction that native
// (non-ACP) drivers also implement. It is a leaf package — it imports nothing
// from pantheon's core/harness/tool/providers and nothing from any product.
package agentruntime

import "fmt"

// ProtocolVersion is the ACP wire protocol version we speak.
const ProtocolVersion = 1

// DefaultStdioBufferLimit mirrors models.DEFAULT_STDIO_BUFFER_LIMIT_BYTES.
// It is the maximum size of one newline-delimited JSON frame the read loop
// accepts from the agent (e.g. a single oversized tool result); a completed
// frame larger than this is dropped and the connection dies with a protocol
// error instead of buffering the peer without bound.
const DefaultStdioBufferLimit = 50 * 1024 * 1024

// ToolParseMode controls how tool events are rendered (kept for parity).
type ToolParseMode string

const (
	ParseCallTitle    ToolParseMode = "call_title"
	ParseUpdateDetail ToolParseMode = "update_detail"
	ParseCallDetail   ToolParseMode = "call_detail"
)

func validParseMode(m string) bool {
	switch ToolParseMode(m) {
	case ParseCallTitle, ParseUpdateDetail, ParseCallDetail:
		return true
	}
	return false
}

// RunnerConfig mirrors models.ACPRunnerConfig — the protocol shape of one
// runner. The runner *directory* (which runners exist, which are hidden) is
// product policy and stays with each product.
type RunnerConfig struct {
	Enabled          bool              `json:"enabled"`
	Command          string            `json:"command"`
	Args             []string          `json:"args"`
	Env              map[string]string `json:"env"`
	Trusted          bool              `json:"trusted"`
	ToolParseMode    string            `json:"tool_parse_mode"`
	StdioBufferLimit int64             `json:"stdio_buffer_limit_bytes"`
	// ClientInfo is the name reported to the agent at initialize. Empty uses
	// the kernel default ("odybox-acp"); a product driver sets its own.
	ClientInfo string `json:"client_info,omitempty"`
}

// Validate checks tool_parse_mode.
func (c RunnerConfig) Validate(name string) error {
	if !validParseMode(c.ToolParseMode) {
		return fmt.Errorf("runner %q: tool_parse_mode must be one of [call_title update_detail call_detail]", name)
	}
	return nil
}

// Config mirrors models.ACPConfig: a named set of runner configs.
type Config struct {
	Runners map[string]RunnerConfig `json:"runners"`
}
