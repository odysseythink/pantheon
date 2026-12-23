package pluginhost

// host.go — 一个插件入口宿主进程（extension-host-process --stdio）的
// Go 侧封装：NDJSON 握手、activate/invoke/cancel、超时与崩溃隔离。
// 自 odyBox backend/internal/odygame/plugin_host.go 下沉（Mentorion 设计
// §2），wire 协议与限额逐字保留。
//
// 协议与 Node daemon fork 的 IPC 相同（shared/extension-host-protocol.ts）：
// 宿主先发 {"type":"ready","protocol":4}；请求 activate/invoke/cancel/
// deactivate/stats/shutdown；宿主回 result/error/progress/activated/log，
// 并可能反向请求 game/sessions/browser/models（nil 钩子一律回错）。
// 结果上限 8MB（宿主侧自检）；progress 每 100ms 至多一条（宿主侧节流）。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ExtensionHostProtocol 必须与 EXTENSION_HOST_PROTOCOL_VERSION 一致。
const ExtensionHostProtocol = 4

// 宿主的默认限额，对齐 Node 的 DEFAULTS（extension-hosts.ts）。
const (
	HostIdleMs             = 5 * 60_000
	HostCallTimeoutMs      = 60_000
	HostActivationTimeout  = 15 * time.Second
	HostCancelGrace        = 2 * time.Second
	HostCrashLimit         = 3
	HostCrashWindow        = 5 * time.Minute
	HostMaxHeapMb          = 1024
	HostShutdownKillAfter  = 3 * time.Second
	HostMaxPendingPerScope = 256
)

var hostIdleDuration = time.Duration(HostIdleMs) * time.Millisecond

// Descriptor 对齐 Node 的 ExtensionHostPlugin（wire 形状一致）。
type Descriptor struct {
	ID            string         `json:"id"`
	Version       string         `json:"version"`
	Root          string         `json:"root"`
	Entry         string         `json:"entry"`
	DataFolder    string         `json:"dataFolder"`
	Tools         []string       `json:"tools"`
	Commands      []string       `json:"commands"`
	ProjectTypes  []string       `json:"projectTypes"`
	Game          bool           `json:"game"`
	Models        bool           `json:"models,omitempty"`
	Panels        bool           `json:"panels,omitempty"`
	Sessions      bool           `json:"sessions,omitempty"`
	Hooks         []string       `json:"hooks"`
	Configuration map[string]any `json:"configuration"`
}

type hostWireMessage struct {
	Type      string          `json:"type"`
	ID        uint64          `json:"id"`
	Protocol  int             `json:"protocol"`
	Value     json.RawMessage `json:"value"`
	Message   string          `json:"message"`
	Cancelled bool            `json:"cancelled"`
	URL       string          `json:"url"`
	Plugin    string          `json:"plugin"`
	Level     string          `json:"level"`
	Text      string          `json:"text"`
	Tools     []string        `json:"tools"`
	Commands  []string        `json:"commands"`
	MS        float64         `json:"ms"`
	Stats     json.RawMessage `json:"stats"`
	Request   json.RawMessage `json:"request"`
}

type hostPending struct {
	deliver    chan hostWireMessage
	onProgress func(message, url string)
}

// HostConfig 是 StartHost 的装配参数；四个反向钩子是协议事实（wire kind
// 固定为 browser/models/sessions/game），nil 一律回错。
type HostConfig struct {
	NodePath   string // 运行时（纯 Node 语义：Electron 需 ELECTRON_RUN_AS_NODE=1，由宿主侧设置）
	Entry      string
	Project    string
	OnLog      func(plugin, level, text string)
	OnBrowser  func(ctx context.Context, folder, plugin string, request json.RawMessage) error
	OnModels   func(ctx context.Context, folder, plugin string, request json.RawMessage) (any, error)
	OnSessions func(ctx context.Context, folder, plugin string, request json.RawMessage) (any, error)
	OnGame     func(ctx context.Context, folder, plugin string, request json.RawMessage) (any, error)
	OnIdle     func()
}

// Host 管一个宿主进程与其在途调用。并发安全。
type Host struct {
	mu      sync.Mutex
	pending map[uint64]*hostPending
	nextID  atomic.Uint64
	writeMu sync.Mutex
	stdin   io.WriteCloser

	ready   chan error
	exited  chan struct{}
	exitErr string

	stderrMu sync.Mutex
	stderr   strings.Builder

	onLog func(plugin, level, text string)
	// onBrowser 服一条宿主的反向 browser 请求（开面板或页面）；nil 一律回错。
	// ctx 在宿主侧带 30s 上限，browser-cancel 消息会取消它。
	onBrowser func(ctx context.Context, folder, plugin string, request json.RawMessage) error
	// onModels 服一条宿主的反向 models 请求（context.models / host.models）；
	// nil 一律回错。答案随 reply 的 value 字段回去。
	onModels func(ctx context.Context, folder, plugin string, request json.RawMessage) (any, error)
	// onSessions 服一条宿主的反向 sessions 请求（context.sessions）；nil 一律
	// 回错。答案随 reply 的 value 字段回去。
	onSessions func(ctx context.Context, folder, plugin string, request json.RawMessage) (any, error)
	// onGame 服一条宿主的反向 game 请求（context.game：插件驱动项目游戏试玩）；
	// nil 一律回错。答案随 reply 的 value 字段回去。
	onGame func(ctx context.Context, folder, plugin string, request json.RawMessage) (any, error)

	// project 是这个宿主的作用域目录（app 宿主为空串），反向请求带上它。
	project string

	// 在途反向请求：64 个并发上限（Node 两端都有同数）与按 id 的取消。
	reverseMu      sync.Mutex
	reverseOpen    int
	reverseCancels map[uint64]context.CancelFunc

	cmd     *exec.Cmd
	idleMu  sync.Mutex
	idle    *time.Timer
	onIdle  func()
	stopped bool
}

// StartHost 起宿主进程并等 ready（WaitReady）；project 非空时以 --project 传给宿主。
func StartHost(cfg HostConfig) (*Host, error) {
	args := []string{fmt.Sprintf("--max-old-space-size=%d", HostMaxHeapMb)}
	args = append(args, cfg.Entry, "--stdio")
	if cfg.Project != "" {
		args = append(args, "--project", cfg.Project)
	}
	cmd := exec.Command(cfg.NodePath, args...)
	// 运行时可能是 Electron（ODYGAME_NODE 指过去），一律按纯 Node 跑。
	cmd.Env = append(hostProcessEnvironment(), "ELECTRON_RUN_AS_NODE=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	host := &Host{
		stdin:          stdin,
		pending:        map[uint64]*hostPending{},
		ready:          make(chan error, 1),
		exited:         make(chan struct{}),
		onLog:          cfg.OnLog,
		onBrowser:      cfg.OnBrowser,
		onModels:       cfg.OnModels,
		onSessions:     cfg.OnSessions,
		onGame:         cfg.OnGame,
		onIdle:         cfg.OnIdle,
		reverseCancels: map[uint64]context.CancelFunc{},
		project:        cfg.Project,
		cmd:            cmd,
	}
	go host.readLoop(stdout)
	go host.stderrLoop(stderr)
	go host.waitLoop()
	// Windows：宿主随本进程的作业对象一起死，防孤儿。
	attachHostToJobObject(cmd)
	return host, nil
}

func hostProcessEnvironment() []string {
	return os.Environ()
}

// WaitReady 等 ready（或进程先死/超时）。
func (h *Host) WaitReady(timeout time.Duration) error {
	select {
	case err := <-h.ready:
		return err
	case <-h.exited:
		return errors.New("the extension host exited before it was ready: " + h.recentStderr())
	case <-time.After(timeout):
		return errors.New("the extension host did not start")
	}
}

func (h *Host) recentStderr() string {
	h.stderrMu.Lock()
	defer h.stderrMu.Unlock()
	text := h.stderr.String()
	if len(text) > 2000 {
		text = text[len(text)-2000:]
	}
	return text
}

func (h *Host) readLoop(stdout io.Reader) {
	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if message, parseErr := decodeHostLine(line); parseErr == nil {
				h.dispatch(message)
			}
			// 一行坏消息只丢它自己，与 Node 的 isHostMessage 同义。
		}
		if err != nil {
			return
		}
	}
}

func decodeHostLine(line []byte) (hostWireMessage, error) {
	trimmed := strings.TrimSpace(string(line))
	if trimmed == "" {
		return hostWireMessage{}, errors.New("empty line")
	}
	var message hostWireMessage
	if err := json.Unmarshal([]byte(trimmed), &message); err != nil {
		return hostWireMessage{}, err
	}
	return message, nil
}

func (h *Host) stderrLoop(stderr io.Reader) {
	data, _ := io.ReadAll(stderr)
	h.stderrMu.Lock()
	h.stderr.Write(data)
	h.stderrMu.Unlock()
}

func (h *Host) waitLoop() {
	err := h.cmd.Wait()
	h.stderrMu.Lock()
	tail := h.stderr.String()
	h.stderrMu.Unlock()
	if len(tail) > 2000 {
		tail = tail[len(tail)-2000:]
	}
	h.mu.Lock()
	h.exitErr = fmt.Sprintf("exit status %v", err)
	if tail != "" {
		h.exitErr += ": " + strings.TrimSpace(tail)
	}
	pending := h.pending
	h.pending = map[uint64]*hostPending{}
	h.mu.Unlock()
	for _, call := range pending {
		call.deliver <- hostWireMessage{Type: "host-exited", Message: h.exitErr}
	}
	close(h.exited)
}

// dispatch 分发一条宿主消息。
func (h *Host) dispatch(message hostWireMessage) {
	switch message.Type {
	case "ready":
		if message.Protocol != ExtensionHostProtocol {
			select {
			case h.ready <- fmt.Errorf("the extension host speaks protocol %d, this app needs %d", message.Protocol, ExtensionHostProtocol):
			default:
			}
			return
		}
		select {
		case h.ready <- nil:
		default:
		}
		return
	case "log":
		if h.onLog != nil {
			level := message.Level
			if level != "info" && level != "warn" && level != "error" {
				level = "info"
			}
			h.onLog(message.Plugin, level, message.Text)
		}
		return
	case "progress":
		h.mu.Lock()
		call := h.pending[message.ID]
		h.mu.Unlock()
		if call != nil && call.onProgress != nil {
			call.onProgress(message.Message, message.URL)
		}
		return
	case "browser":
		h.handleBrowser(message)
		return
	case "browser-cancel":
		h.cancelReverse(message.ID)
		return
	case "game":
		h.handleGame(message)
		return
	case "sessions":
		h.handleSessions(message)
		return
	case "models":
		h.handleModels(message)
		return
	case "game-cancel", "sessions-cancel", "models-cancel":
		h.cancelReverse(message.ID)
		return
	case "result", "error", "activated", "stats":
		h.mu.Lock()
		call := h.pending[message.ID]
		if call != nil {
			delete(h.pending, message.ID)
		}
		h.mu.Unlock()
		if call != nil {
			call.deliver <- message
		}
		return
	default:
		return
	}
}

// replyError 给宿主的反向请求回一条错误。
func (h *Host) replyError(replyType string, id uint64, text string) {
	_ = h.sendLine(map[string]any{"type": replyType, "id": id, "error": text})
}

// handleReverse 是所有反向服务的公共壳：64 并发上限、按 id 的取消、
// 指定上限的 ctx；服务成功回 {"type":replyType,"id","value"}，失败带 error。
func (h *Host) handleReverse(replyType string, message hostWireMessage, timeout time.Duration, run func(ctx context.Context) (any, error)) {
	h.reverseMu.Lock()
	if h.reverseOpen >= 64 {
		h.reverseMu.Unlock()
		h.replyError(replyType, message.ID, "Too many "+replyType[:len(replyType)-len("-reply")]+" requests")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	h.reverseOpen++
	h.reverseCancels[message.ID] = cancel
	h.reverseMu.Unlock()
	go func() {
		defer func() {
			h.reverseMu.Lock()
			h.reverseOpen--
			delete(h.reverseCancels, message.ID)
			h.reverseMu.Unlock()
			cancel()
		}()
		value, err := run(ctx)
		if err != nil {
			h.replyError(replyType, message.ID, err.Error())
			return
		}
		reply := map[string]any{"type": replyType, "id": message.ID}
		if value != nil {
			if valueJSON, marshalErr := json.Marshal(value); marshalErr == nil {
				reply["value"] = json.RawMessage(valueJSON)
			}
		}
		_ = h.sendLine(reply)
	}()
}

// handleBrowser 服一条反向 browser 请求：30s 上限（Node 的
// AbortSignal.timeout(30_000)）。
func (h *Host) handleBrowser(message hostWireMessage) {
	h.handleReverse("browser-reply", message, 30*time.Second, func(ctx context.Context) (any, error) {
		if h.onBrowser != nil {
			return nil, h.onBrowser(ctx, h.project, message.Plugin, message.Request)
		}
		return nil, browserUnavailableMessage(message.Request)
	})
}

// handleModels 服一条反向 models 请求：服务自身有 120s 预算，壳给 130s
// 余量。答案超过 8MB（HOST_RESULT_MAX_BYTES）按 Node 的文案拒。
func (h *Host) handleModels(message hostWireMessage) {
	h.handleReverse("models-reply", message, 130*time.Second, func(ctx context.Context) (any, error) {
		if h.onModels == nil {
			return nil, errors.New("Model access is unavailable here")
		}
		value, err := h.onModels(ctx, h.project, message.Plugin, message.Request)
		if err != nil {
			return nil, err
		}
		return hostReplyValue(value)
	})
}

// hostReplyValue 把服务的答案收进 reply 的 value：超过 HostResultMaxBytes
// （shared/extension-host-protocol.ts，8MB）按 Node 的文案拒。
func hostReplyValue(value any) (any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(encoded) > HostResultMaxBytes {
		return nil, errors.New("The result is too large to send back")
	}
	return json.RawMessage(encoded), nil
}

// HostResultMaxBytes：结果上限（shared/extension-host-protocol.ts）。
const HostResultMaxBytes = 8 * 1024 * 1024

// handleSessions 服一条反向 sessions 请求：app 宿主的 projects/create/read/
// send 等都能走长（events 的 waitMs 上限 25s），壳给 130s 余量。8MB 结果上限。
func (h *Host) handleSessions(message hostWireMessage) {
	h.handleReverse("sessions-reply", message, 130*time.Second, func(ctx context.Context) (any, error) {
		if h.onSessions == nil {
			return nil, errors.New("Session access is unavailable here")
		}
		value, err := h.onSessions(ctx, h.project, message.Plugin, message.Request)
		if err != nil {
			// 取消统一说人话（Node abort 的 reason），不让 context canceled 漏出去。
			if ctx.Err() != nil {
				return nil, errors.New("Session request cancelled")
			}
			return nil, err
		}
		return hostReplyValue(value)
	})
}

// HostGameCallTimeout 是反向 game 请求的壳超时：试玩打开要装游戏，给足余量；
// 正常的取消走宿主侧的 game-cancel（cancelReverse 已接）。
const HostGameCallTimeout = 5 * time.Minute

// handleGame 服一条反向 game 请求（插件的 context.game：把项目游戏当试玩驱动）。
// 对齐 Node extension-hosts.ts #serveGame：服务不在就回错，取消走 game-cancel。
func (h *Host) handleGame(message hostWireMessage) {
	h.handleReverse("game-reply", message, HostGameCallTimeout, func(ctx context.Context) (any, error) {
		if h.onGame == nil {
			return nil, errors.New("Game access is unavailable here")
		}
		value, err := h.onGame(ctx, h.project, message.Plugin, message.Request)
		if err != nil {
			if ctx.Err() != nil {
				return nil, errors.New("Game request cancelled")
			}
			return nil, err
		}
		return hostReplyValue(value)
	})
}

func (h *Host) cancelReverse(id uint64) {
	h.reverseMu.Lock()
	cancel := h.reverseCancels[id]
	h.reverseMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// browserUnavailableMessage 是没有 browser 服务时的回错文案（Node
// extension-hosts.ts：面板与页面各一句话）。
func browserUnavailableMessage(request json.RawMessage) error {
	var probe struct {
		Operation string `json:"operation"`
	}
	_ = json.Unmarshal(request, &probe)
	if probe.Operation == "panel" {
		return errors.New("Panels can't be opened here")
	}
	return errors.New("Browser access is unavailable here")
}

func (h *Host) sendLine(payload map[string]any) error {
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := h.stdin.Write(append(data, '\n')); err != nil {
		return err
	}
	return nil
}

// Request 发一条带 id 的请求并等它的结果消息；超时先 cancel，再等一小段
// 宽限，然后放弃（与 Node 的 cancelGraceMs 同义）。
func (h *Host) Request(payload map[string]any, timeout time.Duration, onProgress func(message, url string)) (hostWireMessage, error) {
	id := h.nextID.Add(1)
	payload["id"] = id
	call := &hostPending{deliver: make(chan hostWireMessage, 1), onProgress: onProgress}
	h.mu.Lock()
	if h.stopped {
		h.mu.Unlock()
		return hostWireMessage{}, errors.New("the extension host is stopped")
	}
	if len(h.pending) >= HostMaxPendingPerScope {
		h.mu.Unlock()
		return hostWireMessage{}, errors.New("too many pending extension host calls")
	}
	h.pending[id] = call
	h.mu.Unlock()
	if err := h.sendLine(payload); err != nil {
		h.mu.Lock()
		delete(h.pending, id)
		h.mu.Unlock()
		return hostWireMessage{}, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case message := <-call.deliver:
		if message.Type == "host-exited" {
			return hostWireMessage{}, errors.New("the extension host exited: " + message.Message)
		}
		return message, nil
	case <-h.exited:
		// waitLoop 已把 host-exited 塞进 deliver，等它即可；兜底返回。
		select {
		case message := <-call.deliver:
			return message, nil
		default:
			return hostWireMessage{}, errors.New("the extension host exited")
		}
	case <-timer.C:
		_ = h.sendLine(map[string]any{"type": "cancel", "id": id})
		grace := time.NewTimer(HostCancelGrace)
		defer grace.Stop()
		select {
		case message := <-call.deliver:
			if message.Type == "error" && message.Cancelled {
				return hostWireMessage{}, hostTimeoutError(timeout)
			}
			return message, nil
		case <-grace.C:
			h.mu.Lock()
			delete(h.pending, id)
			h.mu.Unlock()
			return hostWireMessage{}, hostTimeoutError(timeout)
		}
	}
}

func hostTimeoutError(timeout time.Duration) error {
	return fmt.Errorf("the extension host call timed out after %.0f seconds", timeout.Seconds())
}

// Activate 装载一个插件的入口；已在跑同一版本时直接成功。
func (h *Host) Activate(descriptor Descriptor, timeout time.Duration) error {
	payload := map[string]any{"type": "activate", "plugin": descriptor}
	message, err := h.Request(payload, timeout, nil)
	if err != nil {
		return err
	}
	if message.Type == "error" {
		return errors.New(message.Message)
	}
	if message.Type != "activated" {
		return fmt.Errorf("unexpected extension host reply %q", message.Type)
	}
	return nil
}

// Deactivate 卸载一个插件。
func (h *Host) Deactivate(pluginID string, timeout time.Duration) error {
	message, err := h.Request(map[string]any{"type": "deactivate", "plugin": pluginID}, timeout, nil)
	if err != nil {
		return err
	}
	if message.Type == "error" {
		return errors.New(message.Message)
	}
	return nil
}

// Invoke 调一个工具/命令/钩子；kind 是 Node 的 HostCallKind。
func (h *Host) Invoke(pluginID, kind, name string, input any, configuration map[string]any, timeout time.Duration, onProgress func(message, url string)) (json.RawMessage, error) {
	payload := map[string]any{
		"type":          "invoke",
		"plugin":        pluginID,
		"kind":          kind,
		"name":          name,
		"input":         input,
		"configuration": configuration,
	}
	message, err := h.Request(payload, timeout, onProgress)
	if err != nil {
		return nil, err
	}
	if message.Type == "error" {
		if message.Cancelled {
			return nil, errors.New("plugin call cancelled")
		}
		return nil, errors.New(message.Message)
	}
	if message.Type != "result" {
		return nil, fmt.Errorf("unexpected extension host reply %q", message.Type)
	}
	return message.Value, nil
}

// Stats 问宿主的内存与已装插件。
func (h *Host) Stats(timeout time.Duration) (json.RawMessage, error) {
	message, err := h.Request(map[string]any{"type": "stats"}, timeout, nil)
	if err != nil {
		return nil, err
	}
	if message.Type != "stats" {
		return nil, fmt.Errorf("unexpected extension host reply %q", message.Type)
	}
	return message.Stats, nil
}

// Stop 让宿主自己退（shutdown 会先 deactivate 全部插件）；拖太久就杀。
func (h *Host) Stop() {
	h.mu.Lock()
	if h.stopped {
		h.mu.Unlock()
		return
	}
	h.stopped = true
	h.mu.Unlock()
	_ = h.sendLine(map[string]any{"type": "shutdown"})
	select {
	case <-h.exited:
	case <-time.After(HostShutdownKillAfter):
		if h.cmd.Process != nil {
			_ = h.cmd.Process.Kill()
		}
	}
}

// Touch 重置空闲计时；宿主空闲 HostIdleMs 后由 onIdle 关闭。
func (h *Host) Touch(onIdle func()) {
	h.idleMu.Lock()
	defer h.idleMu.Unlock()
	h.onIdle = onIdle
	if h.idle != nil {
		h.idle.Reset(hostIdleDuration)
		return
	}
	h.idle = time.AfterFunc(hostIdleDuration, func() {
		h.idleMu.Lock()
		callback := h.onIdle
		h.idle = nil
		h.idleMu.Unlock()
		if callback != nil {
			callback()
		}
	})
}

// CancelInflight 取消一个插件的所有在途调用（Node deactivate 的语义）。
func (h *Host) CancelInflight(pluginID string) {
	h.mu.Lock()
	ids := []uint64{}
	for id := range h.pending {
		ids = append(ids, id)
	}
	h.mu.Unlock()
	for _, id := range ids {
		_ = h.sendLine(map[string]any{"type": "cancel", "id": id})
	}
}
