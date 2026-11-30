package agentruntime

import (
	"encoding/json"
	"io"
	"testing"
	"time"
)

// pipePair returns a connected (client, server) pair of rpcConns over two
// in-memory pipes.
func pipePair(onServerReq rpcRequestHandler, onServerNotify rpcNotificationHandler) (*rpcConn, *rpcConn) {
	cR, cW := io.Pipe()
	sR, sW := io.Pipe()
	client := newRPCConn(cR, sW, nil, nil, nil)
	server := newRPCConn(sR, cW, onServerReq, onServerNotify, nil)
	return client, server
}

func TestCallResponseRoundTrip(t *testing.T) {
	client, server := pipePair(func(method string, params json.RawMessage) (any, *RPCError) {
		if method == "echo" {
			return map[string]any{"ok": true}, nil
		}
		return nil, &RPCError{Code: -32601, Message: "no method"}
	}, nil)
	defer client.Close(nil)
	defer server.Close(nil)

	res, err := client.call("echo", map[string]any{"x": 1})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	var got struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal(res, &got) != nil || !got.OK {
		t.Fatalf("bad result: %s", res)
	}
}

func TestCallErrorPropagates(t *testing.T) {
	client, server := pipePair(func(method string, params json.RawMessage) (any, *RPCError) {
		return nil, &RPCError{Code: -32001, Message: "boom"}
	}, nil)
	defer client.Close(nil)
	defer server.Close(nil)

	_, err := client.call("fail", nil)
	rpcErr, ok := err.(*RPCError)
	if !ok {
		t.Fatalf("err type %T, want *RPCError", err)
	}
	if rpcErr.Code != -32001 || rpcErr.Message != "boom" {
		t.Fatalf("bad rpc error: %+v", rpcErr)
	}
}

func TestNotificationObserved(t *testing.T) {
	got := make(chan string, 1)
	client, server := pipePair(nil, func(method string, params json.RawMessage) {
		got <- method
	})
	defer client.Close(nil)
	defer server.Close(nil)

	if err := client.notify("session/update", map[string]any{"a": 1}); err != nil {
		t.Fatalf("notify: %v", err)
	}
	select {
	case m := <-got:
		if m != "session/update" {
			t.Fatalf("method = %q", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notification not observed")
	}
}

func TestIncomingRequestAnswered(t *testing.T) {
	// server receives a request from client and answers it.
	client, server := pipePair(func(method string, params json.RawMessage) (any, *RPCError) {
		return map[string]any{"echo": method}, nil
	}, nil)
	defer client.Close(nil)
	defer server.Close(nil)

	res, err := client.call("anything", nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	var got struct {
		Echo string `json:"echo"`
	}
	if json.Unmarshal(res, &got) != nil || got.Echo != "anything" {
		t.Fatalf("bad result: %s", res)
	}
}

func TestTrimSpace(t *testing.T) {
	cases := map[string]string{
		"  hello  ":   "hello",
		"\n\r\t x \n": "x",
		"nonempty":    "nonempty",
		"   ":         "",
	}
	for in, want := range cases {
		if got := string(trimSpace([]byte(in))); got != want {
			t.Fatalf("trimSpace(%q) = %q, want %q", in, got, want)
		}
	}
}
