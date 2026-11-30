package agentruntime

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

// pipePair returns a connected (client, server) pair of rpcConns over two
// in-memory pipes.
func pipePair(onServerReq rpcRequestHandler, onServerNotify rpcNotificationHandler) (*rpcConn, *rpcConn) {
	cR, cW := io.Pipe()
	sR, sW := io.Pipe()
	client := newRPCConn(cR, sW, nil, nil, nil, 0)
	server := newRPCConn(sR, cW, onServerReq, onServerNotify, nil, 0)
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

// TestOversizeFrameClosesConn pins the per-frame size cap: a peer that emits
// a single ndjson frame larger than maxFrameBytes (e.g. an unbounded tool
// result) must not be buffered forever — the connection dies with an explicit
// frame-too-large error.
func TestOversizeFrameClosesConn(t *testing.T) {
	cR, cW := io.Pipe()
	sR, sW := io.Pipe()
	client := newRPCConn(cR, sW, nil, nil, nil, 64)
	server := newRPCConn(sR, cW, nil, nil, nil, 0)
	defer server.Close(nil)

	// One frame larger than the 64-byte cap, terminated by a newline: the read
	// loop must disconnect instead of dispatching the oversize frame. (A
	// newline-free stream only closes on EOF — see readLoop's comment.)
	go func() { _, _ = cW.Write(append(make([]byte, 4096), '\n')) }()

	select {
	case <-client.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("connection did not close on oversize frame")
	}
	err := client.Err()
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("Err = %v, want a frame-too-large error", err)
	}
}

// TestSlowRequestHandlerDoesNotBlockReadLoop pins the fix for the read loop
// stalling while a permission decision blocks: inbound frames must keep
// flowing while an earlier request is still undecided.
func TestSlowRequestHandlerDoesNotBlockReadLoop(t *testing.T) {
	release := make(chan struct{})
	sawNotify := make(chan struct{})
	client, server := pipePair(
		func(method string, params json.RawMessage) (any, *RPCError) {
			<-release // simulate a permission decision waiting on the user
			return map[string]any{"ok": true}, nil
		},
		func(method string, params json.RawMessage) { close(sawNotify) },
	)
	defer client.Close(nil)
	defer server.Close(nil)

	// First request occupies the (slow) handler.
	go func() { _, _ = client.call("session/request_permission", nil) }()
	// A notification arriving while the handler blocks must still be observed.
	if err := client.notify("session/update", map[string]any{"a": 1}); err != nil {
		t.Fatalf("notify: %v", err)
	}
	select {
	case <-sawNotify:
	case <-time.After(2 * time.Second):
		t.Fatal("read loop stalled behind the blocking request handler")
	}
	close(release)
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
