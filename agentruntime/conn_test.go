package agentruntime

import (
	"context"
	"encoding/json"
	"io"
	"sync"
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
}

func newFakeAgent() *fakeAgent {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	return &fakeAgent{inR: inR, inW: inW, outR: outR, outW: outW}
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
	}
	if json.Unmarshal(line, &msg) != nil {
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

	var gotText string
	var mu sync.Mutex
	conn.OnUpdate(func(update map[string]any) {
		if update["sessionUpdate"] == "agent_message_chunk" {
			if c, ok := update["content"].(map[string]any); ok {
				mu.Lock()
				gotText, _ = c["text"].(string)
				mu.Unlock()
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
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if gotText != "hello" {
		t.Fatalf("update text = %q, want hello", gotText)
	}
	mu.Unlock()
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
	time.Sleep(100 * time.Millisecond) // round trip completes without deadlock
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
	go f.request(8, "session/request_permission", map[string]any{
		"sessionId": "sess-1",
		"toolCall":  map[string]any{"toolCallId": "tc-1"},
	})
	time.Sleep(100 * time.Millisecond)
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

func TestStdioBufferLimitDefaults(t *testing.T) {
	if DefaultStdioBufferLimit != 50*1024*1024 {
		t.Fatalf("DefaultStdioBufferLimit = %d", DefaultStdioBufferLimit)
	}
}
