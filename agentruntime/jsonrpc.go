package agentruntime

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// RPCError is a JSON-RPC error object. Exported so native drivers in other
// packages can construct protocol error replies.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

// rpcRequestHandler processes an incoming server→client request and returns
// the result (or an error) to send back.
type rpcRequestHandler func(method string, params json.RawMessage) (any, *RPCError)

// rpcNotificationHandler observes incoming notifications.
type rpcNotificationHandler func(method string, params json.RawMessage)

// rpcConn is a JSON-RPC 2.0 connection over newline-delimited JSON frames —
// the ACP stdio transport (acp/connection.py).
type rpcConn struct {
	w   io.Writer
	wmu sync.Mutex

	nextID   atomic.Int64
	pending  map[int64]chan rpcResponse
	pendingM sync.Mutex

	onRequest rpcRequestHandler
	onNotify  rpcNotificationHandler

	onClose func()

	once     sync.Once
	closed   chan struct{}
	closeErr atomic.Pointer[error]
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Err    *RPCError       `json:"error,omitempty"`
}

// newRPCConn wires a connection over rw and starts the read loop.
func newRPCConn(r io.Reader, w io.Writer, onRequest rpcRequestHandler, onNotify rpcNotificationHandler, onClose func()) *rpcConn {
	c := &rpcConn{
		w:         w,
		pending:   map[int64]chan rpcResponse{},
		onRequest: onRequest,
		onNotify:  onNotify,
		onClose:   onClose,
		closed:    make(chan struct{}),
	}
	go c.readLoop(r)
	return c
}

// Close marks the connection closed and fails pending calls.
func (c *rpcConn) Close(cause error) {
	c.once.Do(func() {
		if cause != nil {
			c.closeErr.CompareAndSwap(nil, &cause)
		}
		close(c.closed)
		c.pendingM.Lock()
		for id, ch := range c.pending {
			select {
			case ch <- rpcResponse{Err: &RPCError{Code: -32000, Message: "connection closed"}}:
			default:
			}
			delete(c.pending, id)
			_ = id
		}
		c.pendingM.Unlock()
		if c.onClose != nil {
			c.onClose()
		}
	})
}

// Done reports when the connection has been closed.
func (c *rpcConn) Done() <-chan struct{} { return c.closed }

// Err returns the close cause, if any.
func (c *rpcConn) Err() error {
	if p := c.closeErr.Load(); p != nil {
		return *p
	}
	return nil
}

func (c *rpcConn) readLoop(r io.Reader) {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			c.handleLine(line)
		}
		if err != nil {
			c.Close(err)
			return
		}
	}
}

func (c *rpcConn) handleLine(line []byte) {
	trimmed := trimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var msg struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      *int64          `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
		Result  json.RawMessage `json:"result"`
		Error   *RPCError       `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		return // non-JSON frame — ignore (mirrors Python tolerance)
	}
	switch {
	case msg.ID != nil && msg.Method != "":
		// Incoming request from the agent (e.g. session/request_permission).
		if c.onRequest == nil {
			_ = c.write(map[string]any{"jsonrpc": "2.0", "id": *msg.ID,
				"error": map[string]any{"code": -32601, "message": "method not found: " + msg.Method}})
			return
		}
		result, rerr := c.onRequest(msg.Method, msg.Params)
		resp := map[string]any{"jsonrpc": "2.0", "id": *msg.ID}
		if rerr != nil {
			resp["error"] = map[string]any{"code": rerr.Code, "message": rerr.Message}
		} else {
			resp["result"] = result
		}
		_ = c.write(resp)
	case msg.ID != nil:
		// Response to one of our requests.
		c.pendingM.Lock()
		ch, ok := c.pending[*msg.ID]
		if ok {
			delete(c.pending, *msg.ID)
		}
		c.pendingM.Unlock()
		if ok {
			ch <- rpcResponse{Result: msg.Result, Err: msg.Error}
		}
	case msg.Method != "":
		if c.onNotify != nil {
			c.onNotify(msg.Method, msg.Params)
		}
	}
}

// write serializes and sends one frame.
func (c *rpcConn) write(msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(data)
	return err
}

// call sends a request and awaits the response.
func (c *rpcConn) call(method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	c.pendingM.Lock()
	c.pending[id] = ch
	c.pendingM.Unlock()

	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	if err := c.write(req); err != nil {
		c.pendingM.Lock()
		delete(c.pending, id)
		c.pendingM.Unlock()
		return nil, err
	}
	select {
	case <-c.closed:
		return nil, fmt.Errorf("acp connection closed: %w", c.Err())
	case resp := <-ch:
		if resp.Err != nil {
			return nil, resp.Err
		}
		return resp.Result, nil
	}
}

// notify sends a notification (no response expected).
func (c *rpcConn) notify(method string, params any) error {
	req := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		req["params"] = params
	}
	return c.write(req)
}

func trimSpace(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}
