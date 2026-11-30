package agentruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAgent is an in-memory agent: it reads JSON-RPC frames the client writes,
// and speaks scripted responses/notifications back.
type fakeAgent struct {
	inR  *io.PipeReader
	inW  *io.PipeWriter
	outR *io.PipeReader
	outW *io.PipeWriter

	mu      sync.Mutex
	handler func(method string, params json.RawMessage, respond func(result any))

	// respCh captures response frames the client writes back to the agent
	// (answers to agent→client requests like session/request_permission), so
	// tests can assert the protocol closure instead of sleeping.
	respCh chan fakeResponse
}

// fakeResponse is one client→agent response frame.
type fakeResponse struct {
	id     int64
	result json.RawMessage
	rpcErr *RPCError
}

func newFakeAgent() *fakeAgent {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	return &fakeAgent{inR: inR, inW: inW, outR: outR, outW: outW, respCh: make(chan fakeResponse, 16)}
}

func (f *fakeAgent) serve() {
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := f.inR.Read(tmp)
		buf = append(buf, tmp[:n]...)
		for {
			i := indexByte(buf, '\n')
			if i < 0 {
				break
			}
			line := buf[:i]
			buf = buf[i+1:]
			f.handle(line)
		}
		if err != nil {
			return
		}
	}
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

func (f *fakeAgent) handle(line []byte) {
	var msg struct {
		ID     *int64          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if json.Unmarshal(line, &msg) != nil {
		return
	}
	if msg.ID != nil && msg.Method == "" {
		// A response from the client to one of our requests.
		select {
		case f.respCh <- fakeResponse{id: *msg.ID, result: msg.Result, rpcErr: msg.Error}:
		default:
		}
		return
	}
	f.mu.Lock()
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		h(msg.Method, msg.Params, func(result any) {
			if msg.ID == nil {
				return
			}
			resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *msg.ID, "result": result})
			f.outW.Write(append(resp, '\n'))
		})
	}
}

func (f *fakeAgent) notify(method string, params any) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	f.outW.Write(append(b, '\n'))
}

func (f *fakeAgent) request(id int64, method string, params any) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	f.outW.Write(append(b, '\n'))
}

// nextResponse waits for the client's response frame to request id.
func (f *fakeAgent) nextResponse(t *testing.T, id int64) fakeResponse {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case r := <-f.respCh:
			if r.id == id {
				return r
			}
		case <-deadline:
			t.Fatalf("no response frame for request id %d", id)
		}
	}
}

// eventually polls cond until it reports success or the timeout elapses.
// Replaces fixed sleeps that made these tests flaky under load.
func eventually(t *testing.T, timeout time.Duration, cond func() bool, msg string, fmtArgs ...any) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("eventually timed out: %s", fmt.Sprintf(msg, fmtArgs...))
}

// withFakeAgent injects a fake agent; SpawnAgent returns a connected AgentConn
// (initialize already done, matching defaultSpawn's contract).
func withFakeAgent(t *testing.T, handler func(method string, params json.RawMessage, respond func(any))) *fakeAgent {
	t.Helper()
	f := newFakeAgent()
	f.handler = handler
	orig := SpawnAgent
	SpawnAgent = func(cfg RunnerConfig, cwd string) (*AgentConn, error) {
		go f.serve()
		conn := NewAgentConn(f.outR, f.inW)
		conn.cfg = cfg
		if _, err := conn.rpc.call("initialize", map[string]any{"protocolVersion": ProtocolVersion}); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}
	t.Cleanup(func() { SpawnAgent = orig })
	return f
}

func handshakeHandler(method string, params json.RawMessage, respond func(any)) {
	switch method {
	case "initialize":
		respond(map[string]any{"protocolVersion": 1})
	case "session/new":
		respond(map[string]any{"sessionId": "sess-1"})
	}
}

func TestHandshakeAndPrompt(t *testing.T) {
	var f *fakeAgent
	f = withFakeAgent(t, func(method string, params json.RawMessage, respond func(any)) {
		handshakeHandler(method, params, respond)
		if method == "session/prompt" {
			f.notify("session/update", map[string]any{
				"sessionId": "sess-1",
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "hello"},
				},
			})
			respond(map[string]any{"stopReason": "end_turn"})
		}
	})
	conn, err := SpawnAgent(RunnerConfig{Command: "fake"}, "")
	if err != nil {
		t.Fatalf("SpawnAgent: %v", err)
	}
	defer conn.Close()
	if _, err := conn.NewSession("/tmp"); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if conn.SessionID() != "sess-1" {
		t.Fatalf("SessionID = %q", conn.SessionID())
	}

	var gotText atomic.Value // string
	conn.OnUpdate(func(update map[string]any) {
		if update["sessionUpdate"] == "agent_message_chunk" {
			if c, ok := update["content"].(map[string]any); ok {
				if txt, _ := c["text"].(string); txt != "" {
					gotText.Store(txt)
				}
			}
		}
	})

	stopReason, err := conn.Prompt(conn.SessionID(), "hi")
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if stopReason != "end_turn" {
		t.Fatalf("stopReason = %q", stopReason)
	}
	eventually(t, 2*time.Second, func() bool {
		v := gotText.Load()
		return v != nil && v.(string) == "hello"
	}, "update text not observed")
}

func TestPermissionCallbackRoundTrip(t *testing.T) {
	f := withFakeAgent(t, handshakeHandler)
	conn, err := SpawnAgent(RunnerConfig{Command: "fake"}, "")
	if err != nil {
		t.Fatalf("SpawnAgent: %v", err)
	}
	defer conn.Close()
	if _, err := conn.NewSession("/tmp"); err != nil {
		t.Fatalf("NewSession: %v", err)
	}

	conn.OnPermission(func(sessionID string, params map[string]any) (any, *RPCError) {
		tc, _ := params["toolCall"].(map[string]any)
		if tc["toolCallId"] != "tc-1" {
			t.Errorf("toolCallId = %v", tc["toolCallId"])
		}
		return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow"}}, nil
	})

	go f.request(7, "session/request_permission", map[string]any{
		"sessionId": "sess-1",
		"toolCall":  map[string]any{"toolCallId": "tc-1", "title": "run"},
		"options":   []map[string]any{{"optionId": "allow", "name": "Allow"}},
	})

	// Protocol closure: the agent receives the decision as the response frame.
	resp := f.nextResponse(t, 7)
	if resp.rpcErr != nil {
		t.Fatalf("permission response error: %+v", resp.rpcErr)
	}
	var outcome struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(resp.result, &outcome); err != nil {
		t.Fatalf("unmarshal permission result: %v (%s)", err, resp.result)
	}
	if outcome.Outcome.Outcome != "selected" || outcome.Outcome.OptionID != "allow" {
		t.Fatalf("permission outcome = %+v, want selected/allow", outcome.Outcome)
	}
}

func TestNoPermissionHandlerCancels(t *testing.T) {
	f := withFakeAgent(t, handshakeHandler)
	conn, err := SpawnAgent(RunnerConfig{Command: "fake"}, "")
	if err != nil {
		t.Fatalf("SpawnAgent: %v", err)
	}
	defer conn.Close()
	if _, err := conn.NewSession("/tmp"); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	// No OnPermission registered: the kernel must answer with a cancelled
	// outcome — never silently allow, never hang the agent.
	go f.request(8, "session/request_permission", map[string]any{
		"sessionId": "sess-1",
		"toolCall":  map[string]any{"toolCallId": "tc-1"},
	})

	resp := f.nextResponse(t, 8)
	if resp.rpcErr != nil {
		t.Fatalf("permission response error: %+v", resp.rpcErr)
	}
	var outcome struct {
		Outcome struct {
			Outcome string `json:"outcome"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(resp.result, &outcome); err != nil {
		t.Fatalf("unmarshal permission result: %v (%s)", err, resp.result)
	}
	if outcome.Outcome.Outcome != "cancelled" {
		t.Fatalf("outcome = %q, want cancelled", outcome.Outcome.Outcome)
	}
}

func TestDriverSessionStreamsEvents(t *testing.T) {
	var f *fakeAgent
	f = withFakeAgent(t, func(method string, params json.RawMessage, respond func(any)) {
		handshakeHandler(method, params, respond)
		if method == "session/prompt" {
			f.notify("session/update", map[string]any{
				"sessionId": "sess-1",
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "hi"},
				},
			})
			respond(map[string]any{"stopReason": "end_turn"})
		}
	})
	d := NewACPDriver()
	sess, err := d.Spawn(context.Background(), SpawnOptions{Command: "fake", ClientInfo: "odygame-agentruntime"})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer sess.Close()

	if err := sess.Prompt(context.Background(), []ContentBlock{{Type: "text", Text: "yo"}}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	var kinds []EventKind
	timeout := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatalf("events closed early: %v", kinds)
			}
			kinds = append(kinds, ev.Kind)
			if ev.Kind == EventTurnEnd {
				return
			}
		case <-timeout:
			t.Fatalf("timeout; got %v", kinds)
		}
	}
}

// TestDriverSessionUpdateMappingTable is the spec §6 mapping-table test: each
// session/update variant maps to the expected RuntimeEvent kind and payload.
func TestDriverSessionUpdateMappingTable(t *testing.T) {
	var f *fakeAgent
	f = withFakeAgent(t, handshakeHandler)
	conn, err := SpawnAgent(RunnerConfig{Command: "fake"}, "")
	if err != nil {
		t.Fatalf("SpawnAgent: %v", err)
	}
	defer conn.Close()
	if _, err := conn.NewSession("/tmp"); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	sess := newACPSession(conn)

	updates := []map[string]any{
		{
			"sessionUpdate": "tool_call",
			"toolCallId":    "tc-9",
			"title":         "bash ls",
			"kind":          "execute",
			"status":        "pending",
			"rawInput":      map[string]any{"cmd": "ls"},
		},
		{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "tc-9",
			"status":        "running",
		},
		{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "tc-9",
			"status":        "completed",
			"rawOutput":     map[string]any{"stdout": "ok"},
		},
		{
			"sessionUpdate": "usage_update",
			"used":          float64(1234),
		},
	}
	for _, u := range updates {
		f.notify("session/update", map[string]any{
			"sessionId": "sess-1",
			"update":    u,
		})
	}

	// Expect: tool_call → EventToolCall; running update → EventToolCall;
	// completed update → EventToolResult; usage_update → EventUsage.
	want := []EventKind{EventToolCall, EventToolCall, EventToolResult, EventUsage}
	var got []RuntimeEvent
	timeout := time.After(2 * time.Second)
	for len(got) < len(want) {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatalf("events closed early; got %d events", len(got))
			}
			got = append(got, ev)
		case <-timeout:
			t.Fatalf("timeout; got %d events, want %d", len(got), len(want))
		}
	}
	for i, ev := range got {
		if ev.Kind != want[i] {
			t.Errorf("event[%d].Kind = %q, want %q", i, ev.Kind, want[i])
		}
	}
	if got[0].Tool == nil || got[0].Tool.ToolCallID != "tc-9" || got[0].Tool.Title != "bash ls" {
		t.Errorf("tool_call payload wrong: %+v", got[0].Tool)
	}
	if got[2].Tool == nil || got[2].Tool.Status != "completed" {
		t.Errorf("tool_call_update completed payload wrong: %+v", got[2].Tool)
	}
	if got[3].Usage == nil || got[3].Usage.TotalTokens != 1234 {
		t.Errorf("usage payload wrong: %+v", got[3].Usage)
	}
}

// TestDriverPermissionSessionClosure is the permission path end-to-end at the
// Session level: EventPermissionRequest surfaces, Respond answers it, and the
// agent receives the decision as the response frame.
func TestDriverPermissionSessionClosure(t *testing.T) {
	var f *fakeAgent
	f = withFakeAgent(t, handshakeHandler)
	conn, err := SpawnAgent(RunnerConfig{Command: "fake"}, "")
	if err != nil {
		t.Fatalf("SpawnAgent: %v", err)
	}
	defer conn.Close()
	if _, err := conn.NewSession("/tmp"); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	sess := newACPSession(conn)

	go f.request(11, "session/request_permission", map[string]any{
		"sessionId": "sess-1",
		"toolCall":  map[string]any{"toolCallId": "tc-1", "title": "run"},
		"options":   []map[string]any{{"optionId": "allow", "name": "Allow"}},
	})

	// Consume the permission_request event and answer it via Respond.
	var reqID string
	timeout := time.After(2 * time.Second)
	for reqID == "" {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatal("events closed early")
			}
			if ev.Kind == EventPermissionRequest && ev.Perm != nil {
				reqID = ev.Perm.RequestID
			}
		case <-timeout:
			t.Fatal("no permission_request event")
		}
	}
	if err := sess.Respond(context.Background(), reqID, json.RawMessage(`{"outcome":{"outcome":"selected","optionId":"allow"}}`)); err != nil {
		t.Fatalf("Respond: %v", err)
	}

	// The blocked onPermission must now return the decision and the agent must
	// receive it as the response frame.
	resp := f.nextResponse(t, 11)
	if resp.rpcErr != nil {
		t.Fatalf("permission response error: %+v", resp.rpcErr)
	}
	var outcome struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(resp.result, &outcome); err != nil {
		t.Fatalf("unmarshal permission result: %v (%s)", err, resp.result)
	}
	if outcome.Outcome.Outcome != "selected" || outcome.Outcome.OptionID != "allow" {
		t.Fatalf("permission outcome = %+v, want selected/allow", outcome.Outcome)
	}
}

func TestStdioBufferLimitDefaults(t *testing.T) {
	if DefaultStdioBufferLimit != 50*1024*1024 {
		t.Fatalf("DefaultStdioBufferLimit = %d", DefaultStdioBufferLimit)
	}
}
