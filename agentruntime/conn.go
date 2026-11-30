package agentruntime

// Client for external ACP agents (spec §9): spawn the CLI process, speak ACP
// JSON-RPC over stdio, normalize session updates into neutral events, and
// answer permission requests through a pluggable decision callback.
//
// Deliberately a thin v1: one session per conversation, reconnect on demand,
// no event replay across process restarts.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

// clientName is the default clientInfo name reported at initialize; a runner
// overrides it via RunnerConfig.ClientInfo.
const clientName = "odybox-acp"

// agentProcess is a running agent child process (or a test double).
type agentProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	// stderrTail keeps the last bytes the agent printed to stderr so a failed
	// handshake can say why instead of just "file already closed".
	stderrTail *limitedBuffer
}

// limitedBuffer keeps only the trailing bytes written to it.
type limitedBuffer struct {
	mu      sync.Mutex
	limit   int
	buf     []byte
	dropped bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.limit {
		b.buf = b.buf[len(b.buf)-b.limit:]
		b.dropped = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := strings.TrimSpace(string(b.buf))
	if s == "" {
		return ""
	}
	if b.dropped {
		return "…" + s
	}
	return s
}

// DefaultSpawn starts the agent process and initializes the connection.
func DefaultSpawn(cfg RunnerConfig, cwd string) (*AgentConn, error) {
	cmd := exec.Command(cfg.Command, cfg.Args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	env := os.Environ()
	for k, v := range cfg.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	cmd.SysProcAttr = sysProcAttrHideWindow()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrTail := &limitedBuffer{limit: 8192}
	cmd.Stderr = stderrTail
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("spawn %s: %w", cfg.Command, err)
	}

	proc := &agentProcess{cmd: cmd, stdin: stdin, stdout: stdout, stderrTail: stderrTail}
	// StdioBufferLimit is the per-frame ndjson cap on the read loop, wired in
	// at construction (newRPCConn defaults it when unset).
	conn := newAgentConn(stdout, stdin, cfg.StdioBufferLimit)
	conn.proc = proc
	conn.cfg = cfg

	if err := conn.Initialize(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("initialize failed (agent stderr: %q): %w", stderrTail.String(), err)
	}
	return conn, nil
}

// Initialize performs the ACP initialize handshake. Exported so tests and the
// two-step spawn path (NewAgentConn then Initialize) can drive it directly.
func (c *AgentConn) Initialize() error {
	initParams := map[string]any{
		"protocolVersion":    ProtocolVersion,
		"clientInfo":         map[string]any{"name": clientNameFor(c.cfg), "version": "0.1.0"},
		"clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": false, "writeTextFile": false}},
	}
	_, err := c.rpc.call("initialize", initParams)
	return err
}

// clientNameFor resolves the clientInfo name: the runner's override, else the
// kernel default.
func clientNameFor(cfg RunnerConfig) string {
	if cfg.ClientInfo != "" {
		return cfg.ClientInfo
	}
	return clientName
}

// SpawnAgent is the production agent factory. Exported so tests in other
// packages can substitute a fake (assign and restore).
var SpawnAgent = DefaultSpawn

// kill terminates the agent and its whole process tree. Killing the direct
// child alone leaves the interpreter it launched (node/python) alive and still
// holding the pipes, so the kill has to take the descendants too: taskkill /T
// on Windows (which has no process groups), SIGKILL to the child's process
// group elsewhere (the child is a group leader, see sysProcAttrHideWindow).
func (p *agentProcess) kill() {
	if p.cmd == nil || p.cmd.Process == nil {
		return
	}
	if runtime.GOOS == "windows" {
		kill := exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(p.cmd.Process.Pid))
		kill.SysProcAttr = sysProcAttrHideWindow()
		_ = kill.Run()
	} else {
		killProcessGroup(p.cmd.Process.Pid)
	}
}

// ── connection ──────────────────────────────────────────────────────────────

// AgentConn is one ACP session over one agent process.
type AgentConn struct {
	rpc  *rpcConn
	proc *agentProcess
	cfg  RunnerConfig

	sessionID atomic.Value // string
	closed    atomic.Bool

	// Permission decision callback: receives the raw request params and
	// returns the response result (e.g. {"outcome": {"outcome": "cancelled"}}).
	onPermission func(sessionID string, params map[string]any) (any, *RPCError)
	onUpdate     func(update map[string]any)
	onClose      func()
}

// NewAgentConn wires a connection over an already-running agent's stdio with
// the default per-frame size limit.
func NewAgentConn(stdout io.Reader, stdin io.WriteCloser) *AgentConn {
	return newAgentConn(stdout, stdin, 0)
}

// newAgentConn is NewAgentConn with an explicit per-frame size limit
// (maxFrameBytes <= 0 selects DefaultStdioBufferLimit).
func newAgentConn(stdout io.Reader, stdin io.WriteCloser, maxFrameBytes int64) *AgentConn {
	c := &AgentConn{}
	c.rpc = newRPCConn(stdout, stdin, c.handleRequest, c.handleNotification, func() {
		if c.onClose != nil {
			c.onClose()
		}
	}, maxFrameBytes)
	return c
}

// OnPermission registers the permission decision callback.
func (c *AgentConn) OnPermission(fn func(sessionID string, params map[string]any) (any, *RPCError)) {
	c.onPermission = fn
}

// OnUpdate registers the session/update notification observer.
func (c *AgentConn) OnUpdate(fn func(update map[string]any)) { c.onUpdate = fn }

// OnClose registers a disconnect callback.
func (c *AgentConn) OnClose(fn func()) { c.onClose = fn }

// Done closes when the connection dies (agent exit or Close).
func (c *AgentConn) Done() <-chan struct{} { return c.rpc.closed }

// Err is the connection's terminal error, if any.
func (c *AgentConn) Err() error { return c.rpc.Err() }

// SessionID returns the negotiated ACP session id.
func (c *AgentConn) SessionID() string {
	if v := c.sessionID.Load(); v != nil {
		return v.(string)
	}
	return ""
}

// NewSession runs session/new with the conversation working directory.
func (c *AgentConn) NewSession(cwd string) (string, error) {
	res, err := c.rpc.call("session/new", map[string]any{
		"cwd":        cwd,
		"mcpServers": []any{},
	})
	if err != nil {
		return "", err
	}
	var out struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(res, &out); err != nil || out.SessionID == "" {
		return "", fmt.Errorf("session/new: missing sessionId in %s", res)
	}
	c.sessionID.Store(out.SessionID)
	return out.SessionID, nil
}

// Prompt runs one user turn and waits for stopReason.
func (c *AgentConn) Prompt(sessionID, text string) (string, error) {
	res, err := c.rpc.call("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []map[string]any{{"type": "text", "text": text}},
	})
	if err != nil {
		return "", err
	}
	var out struct {
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(res, &out)
	return out.StopReason, nil
}

// Cancel sends session/cancel (notification).
func (c *AgentConn) Cancel(sessionID string) {
	_ = c.rpc.notify("session/cancel", map[string]any{"sessionId": sessionID})
}

// Close terminates the connection and the agent process tree. The RPC layer
// is closed by its read loop (the close-path owner) when the agent's stdout
// hits EOF after the process tree dies; Close only signals the shutdown.
func (c *AgentConn) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	if c.proc != nil {
		_ = c.proc.stdin.Close()
		c.proc.kill()
	}
	return nil
}

// ── inbound handling ────────────────────────────────────────────────────────

func (c *AgentConn) handleNotification(method string, params json.RawMessage) {
	if method != "session/update" || c.onUpdate == nil {
		return
	}
	var p struct {
		SessionID string         `json:"sessionId"`
		Update    map[string]any `json:"update"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		log.Printf("[acp] malformed session/update dropped: %v (params=%s)", err, clipLogBytes(params))
		return
	}
	if p.Update == nil {
		log.Printf("[acp] session/update without update payload (params=%s)", clipLogBytes(params))
		return
	}
	// Surface a shape anomaly that would otherwise render as an empty event.
	if kind, _ := p.Update["sessionUpdate"].(string); kind == "" {
		log.Printf("[acp] session/update missing sessionUpdate kind; keys=%v", mapKeys(p.Update))
	}
	c.onUpdate(p.Update)
}

func (c *AgentConn) handleRequest(method string, params json.RawMessage) (any, *RPCError) {
	if method != "session/request_permission" {
		return nil, &RPCError{Code: -32601, Message: "unsupported client method: " + method}
	}
	var p struct {
		SessionID string         `json:"sessionId"`
		Raw       map[string]any `json:"-"`
	}
	_ = json.Unmarshal(params, &p)
	var raw map[string]any
	_ = json.Unmarshal(params, &raw)
	if c.onPermission != nil {
		return c.onPermission(p.SessionID, raw)
	}
	// No decision maker attached: cancel — never silently allow.
	return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
}

// clipLogBytes keeps log lines bounded when dumping raw protocol frames.
func clipLogBytes(b json.RawMessage) string {
	const max = 512
	if len(b) <= max {
		return string(b)
	}
	return string(b[:max]) + "…"
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// Ensure errors import is used (kept for parity with the source file's
// error-handling surface).
var _ = errors.New
