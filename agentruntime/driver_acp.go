package agentruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

// acpDriver is the reference Driver implementation. It adapts the callback-
// based AgentConn to the Session interface: session/update and permission
// requests become RuntimeEvent on the Events() channel, and Respond answers a
// pending permission. The kernel keeps AgentConn's primitive shape so odyBox
// (which uses those primitives directly) does not regress.
type acpDriver struct{}

// NewACPDriver returns the ACP Driver.
func NewACPDriver() Driver { return acpDriver{} }

// Spawn launches the agent and returns a Session that streams RuntimeEvent.
func (acpDriver) Spawn(ctx context.Context, opts SpawnOptions) (Session, error) {
	cfg := RunnerConfig{
		Command:          opts.Command,
		Args:             opts.Args,
		Env:              opts.Env,
		ToolParseMode:    string(ParseCallTitle),
		StdioBufferLimit: int64(opts.StdioBufferLimit),
		ClientInfo:       opts.ClientInfo,
	}
	if cfg.StdioBufferLimit <= 0 {
		cfg.StdioBufferLimit = DefaultStdioBufferLimit
	}
	conn, err := SpawnAgent(cfg, opts.Cwd)
	if err != nil {
		return nil, fmt.Errorf("acp driver spawn: %w", err)
	}
	if _, err := conn.NewSession(opts.Cwd); err != nil {
		conn.Close()
		return nil, fmt.Errorf("acp driver session/new: %w", err)
	}
	return newACPSession(conn), nil
}

// acpSession bridges AgentConn callbacks onto the Session event stream.
//
// Event-channel ownership: s.events has a single producer side — onUpdate,
// onPermission, and Prompt all run on the AgentConn read loop (or its
// per-request handler goroutines), and emit blocks when the buffer is full
// rather than dropping events. The channel is closed by exactly one place:
// the watcher goroutine started in newACPSession, after conn.Done() fires.
// Since conn.Done() only fires once the read loop has exited, no producer is
// still running at close time — there is no send-on-closed race.
type acpSession struct {
	conn   *AgentConn
	events chan RuntimeEvent
	done   chan struct{}
	once   sync.Once

	permMu  sync.Mutex
	permSeq int64
	perms   map[string]chan permOutcome // requestID → the consumer's decision
}

type permOutcome struct {
	result any
	err    *RPCError
}

func newACPSession(conn *AgentConn) *acpSession {
	s := &acpSession{
		conn:   conn,
		events: make(chan RuntimeEvent, 64),
		done:   make(chan struct{}),
		perms:  map[string]chan permOutcome{},
	}
	conn.OnUpdate(s.onUpdate)
	conn.OnPermission(s.onPermission)
	// Producer-owned close: wait for the conn to die (read loop exited), then
	// release pending permission waiters and close the event stream.
	go func() {
		<-conn.Done()
		s.once.Do(func() { close(s.done) })
		s.failPendingPerms()
		close(s.events)
	}()
	return s
}

// failPendingPerms releases every goroutine blocked in onPermission so they
// answer the agent with an error instead of leaking past the session's end.
func (s *acpSession) failPendingPerms() {
	s.permMu.Lock()
	defer s.permMu.Unlock()
	for id, ch := range s.perms {
		delete(s.perms, id)
		ch <- permOutcome{err: &RPCError{Code: -32000, Message: "session closed"}}
	}
}

// emit blocks until the event is queued or the session is done: events are
// never silently dropped, and a stalled consumer applies backpressure instead
// of losing tool_call bursts.
func (s *acpSession) emit(ev RuntimeEvent) {
	select {
	case s.events <- ev:
	case <-s.done:
	}
}

// onUpdate translates one session/update map into a RuntimeEvent.
func (s *acpSession) onUpdate(update map[string]any) {
	kind, _ := update["sessionUpdate"].(string)
	str := func(key string) string {
		v, _ := update[key].(string)
		return v
	}
	switch kind {
	case "agent_message_chunk", "agent_thought_chunk":
		// agent_thought_chunk: the old odyBox runtime ignored thought chunks;
		// this driver intentionally maps them to EventText under the new
		// RuntimeEvent semantics — telling thoughts from messages is the
		// consumer's business.
		if content, ok := update["content"].(map[string]any); ok {
			if text, _ := content["text"].(string); text != "" {
				s.emit(RuntimeEvent{Kind: EventText, Text: text})
			}
		}
	case "tool_call", "tool_call_update":
		evKind := EventToolCall
		status := str("status")
		if status == "completed" || status == "failed" {
			evKind = EventToolResult
		}
		s.emit(RuntimeEvent{Kind: evKind, Tool: &ToolCallInfo{
			ToolCallID: str("toolCallId"),
			Title:      str("title"),
			Kind:       str("kind"),
			Status:     status,
			RawInput:   rawJSON(update["rawInput"]),
			RawOutput:  rawJSON(update["rawOutput"]),
		}})
	case "usage_update":
		used, _ := update["used"].(float64)
		s.emit(RuntimeEvent{Kind: EventUsage, Usage: &UsageInfo{TotalTokens: int(used)}})
	}
}

func rawJSON(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// onPermission is the AgentConn callback; it surfaces a permission_request
// event and blocks until Respond supplies the answer (or the session dies).
// It runs on its own goroutine off the RPC read loop, so a pending decision
// never stalls inbound session/update frames.
func (s *acpSession) onPermission(sessionID string, params map[string]any) (any, *RPCError) {
	s.permMu.Lock()
	s.permSeq++
	id := fmt.Sprintf("perm-%d", s.permSeq)
	ch := make(chan permOutcome, 1)
	s.perms[id] = ch
	s.permMu.Unlock()

	perm := &PermissionReq{RequestID: id}
	if tc, ok := params["toolCall"].(map[string]any); ok {
		str := func(key string) string {
			v, _ := tc[key].(string)
			return v
		}
		perm.ToolCall = &ToolCallInfo{
			ToolCallID: str("toolCallId"),
			Title:      str("title"),
			Kind:       str("kind"),
			RawInput:   rawJSON(tc["rawInput"]),
		}
	}
	perm.Options = rawJSON(params["options"])
	s.emit(RuntimeEvent{Kind: EventPermissionRequest, Perm: perm})

	select {
	case <-s.conn.Done():
		return nil, &RPCError{Code: -32000, Message: "session closed"}
	case out := <-ch:
		return out.result, out.err
	}
}

// Prompt sends a text-only user turn.
func (s *acpSession) Prompt(ctx context.Context, content []ContentBlock) error {
	var text string
	for _, b := range content {
		if b.Type == "text" {
			text += b.Text
		}
	}
	stopReason, err := s.conn.Prompt(s.conn.SessionID(), text)
	if err != nil {
		return err
	}
	s.emit(RuntimeEvent{Kind: EventTurnEnd, Text: stopReason})
	return nil
}

// Respond answers a pending permission. result is the full ACP outcome object
// the peer expects (e.g. {"outcome": {"outcome": "selected", "optionId": "..."}}).
func (s *acpSession) Respond(ctx context.Context, requestID string, result json.RawMessage) error {
	s.permMu.Lock()
	ch, ok := s.perms[requestID]
	if ok {
		delete(s.perms, requestID)
	}
	s.permMu.Unlock()
	if !ok {
		return fmt.Errorf("acp: no pending permission %q", requestID)
	}
	var out any
	if len(result) > 0 {
		if err := json.Unmarshal(result, &out); err != nil {
			return err
		}
	}
	ch <- permOutcome{result: out}
	return nil
}

// Cancel interrupts the current turn.
func (s *acpSession) Cancel(ctx context.Context) error {
	s.conn.Cancel(s.conn.SessionID())
	return nil
}

// Events streams RuntimeEvent.
func (s *acpSession) Events() <-chan RuntimeEvent { return s.events }

// Close ends the session and reaps the process tree.
func (s *acpSession) Close() error { return s.conn.Close() }

var _ Session = (*acpSession)(nil)
