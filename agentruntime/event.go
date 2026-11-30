package agentruntime

import "encoding/json"

// EventKind identifies the kind of a RuntimeEvent. String-typed with exported
// constants so consumers can switch on stable values.
type EventKind string

const (
	EventText              EventKind = "text"
	EventToolCall          EventKind = "tool_call"
	EventToolResult        EventKind = "tool_result"
	EventPermissionRequest EventKind = "permission_request"
	EventUsage             EventKind = "usage"
	EventTurnEnd           EventKind = "turn_end"
	EventError             EventKind = "error"
	EventRaw               EventKind = "raw"
)

// RuntimeEvent is the product-neutral event envelope every driver emits. The
// core set (Text/Tool/Perm/Usage/turn_end/error) covers ACP today; Raw is the
// escape hatch — a driver that meets an event the core set cannot hold passes
// the wire-format event through verbatim, and that driver's TurnSink adapter
// maps it. The kernel never interprets Raw. RuntimeEvent promises only "can be
// losslessly mapped to the shared frozen TurnSink event", not cross-driver
// semantic uniformity; the seven-variant core is ACP's current mapping, not the
// abstraction's ceiling.
type RuntimeEvent struct {
	Kind  EventKind      // see EventKind constants
	Text  string         // Kind=text
	Tool  *ToolCallInfo  // Kind=tool_call/tool_result
	Perm  *PermissionReq // Kind=permission_request (carries RequestID for Respond)
	Usage *UsageInfo     // Kind=usage
	Err   error          // Kind=error
	Raw   *RawEvent      // Kind=raw: escape hatch, Source + Payload
}

// ContentBlock is one unit of Prompt content, aligned with the ACP content
// block shape.
type ContentBlock struct {
	Type string          `json:"type"`           // "text" | "image" | "resource" (ACP content types)
	Text string          `json:"text,omitempty"` // Type=text
	Data json.RawMessage `json:"data,omitempty"` // Type=image/resource raw payload
}

// ToolCallInfo carries tool call / tool result information.
type ToolCallInfo struct {
	ToolCallID string          `json:"toolCallId,omitempty"`
	Title      string          `json:"title,omitempty"`
	Kind       string          `json:"kind,omitempty"`   // ACP tool kind (verbatim)
	Status     string          `json:"status,omitempty"` // pending|running|completed|failed (verbatim ACP)
	RawInput   json.RawMessage `json:"rawInput,omitempty"`
	RawOutput  json.RawMessage `json:"rawOutput,omitempty"`
}

// PermissionReq is a permission request the kernel passes through without
// adjudicating. The consumer answers via Session.Respond with RequestID.
type PermissionReq struct {
	RequestID string          `json:"-"`                  // Respond correlation key (set by the kernel, not from the wire)
	ToolCall  *ToolCallInfo   `json:"toolCall,omitempty"` // the tool call requesting permission
	Options   json.RawMessage `json:"options,omitempty"`  // the option set the peer offered (raw params, verbatim)
}

// UsageInfo carries token usage (aligned with the ACP usage_update shape).
type UsageInfo struct {
	InputTokens  int `json:"inputTokens,omitempty"`
	OutputTokens int `json:"outputTokens,omitempty"`
	TotalTokens  int `json:"totalTokens,omitempty"`
}

// RawEvent is the escape hatch payload.
type RawEvent struct {
	Source  string          `json:"source"`  // the emitting driver name (e.g. "claude")
	Payload json.RawMessage `json:"payload"` // the verbatim wire-format event
}
