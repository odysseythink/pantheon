package pluginhost

// 宿主协议机制测试：假宿主用 Go re-exec 实现（TestMain 分流），不依赖 Node。
// shim 脚本忽略 StartHost 传的全部参数，转发到本测试二进制的 helper 分支。

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv("PLUGINHOST_HELPER_MODE"); mode != "" {
		runHelper(mode, os.Getenv("PLUGINHOST_HELPER_PROTOCOL"))
		return
	}
	// re-exec shim 需要本测试二进制路径。
	os.Setenv("PLUGINHOST_TEST_BINARY", os.Args[0])
	os.Exit(m.Run())
}

// runHelper 是假宿主：NDJSON on stdin，按 mode 应答。
func runHelper(mode, protocol string) {
	reader := bufio.NewReader(os.Stdin)
	stdout := bufio.NewWriter(os.Stdout)
	protocolNum := 4
	if protocol != "" {
		fmt.Sscanf(protocol, "%d", &protocolNum)
	}
	send := func(payload map[string]any) {
		data, _ := json.Marshal(payload)
		stdout.Write(append(data, '\n'))
		stdout.Flush()
	}
	send(map[string]any{"type": "ready", "protocol": protocolNum})
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var message struct {
			Type  string          `json:"type"`
			ID    uint64          `json:"id"`
			Input json.RawMessage `json:"input"`
			Kind  string          `json:"kind"`
		}
		_ = json.Unmarshal([]byte(line), &message)
		switch mode {
		case "ok":
			switch message.Type {
			case "activate":
				send(map[string]any{"type": "activated", "id": message.ID})
			case "invoke":
				send(map[string]any{"type": "result", "id": message.ID, "value": map[string]any{"echo": string(message.Input), "kind": message.Kind}})
			case "stats":
				send(map[string]any{"type": "stats", "id": message.ID, "stats": map[string]any{"rss": 1}})
			case "deactivate":
				send(map[string]any{"type": "result", "id": message.ID})
			case "shutdown":
				os.Exit(0)
			}
		case "hang":
			// 只应答 activate；invoke 永不应答（供超时/取消测试）。
			if message.Type == "activate" {
				send(map[string]any{"type": "activated", "id": message.ID})
			}
			if message.Type == "cancel" {
				send(map[string]any{"type": "error", "id": message.ID, "cancelled": true})
			}
		case "crash":
			os.Exit(7)
		case "huge":
			if message.Type == "activate" {
				send(map[string]any{"type": "activated", "id": message.ID})
			}
			if message.Type == "invoke" {
				big := make([]byte, 120_000)
				for i := range big {
					big[i] = 'x'
				}
				send(map[string]any{"type": "result", "id": message.ID, "value": string(big)})
			}
		case "progress":
			if message.Type == "activate" {
				send(map[string]any{"type": "activated", "id": message.ID})
			}
			if message.Type == "invoke" {
				send(map[string]any{"type": "progress", "id": message.ID, "message": "working", "url": "https://example.com/x"})
				send(map[string]any{"type": "result", "id": message.ID, "value": "done"})
			}
		case "models":
			if message.Type == "activate" {
				send(map[string]any{"type": "activated", "id": message.ID})
			}
			if message.Type == "invoke" {
				send(map[string]any{"type": "result", "id": message.ID, "value": "ok"})
			}
			// 发出反向 models 请求，宿主的 reply 原样落盘供断言。
			send(map[string]any{"type": "models", "id": uint64(9001), "plugin": "acme/flash", "request": map[string]any{"op": "list"}})
			// 读 reply（带 5s 超时兜底）。
			type readResult struct {
				line string
				err  error
			}
			ch := make(chan readResult, 1)
			go func() {
				reply, rerr := reader.ReadString('\n')
				ch <- readResult{reply, rerr}
			}()
			select {
			case r := <-ch:
				if r.err == nil {
					_ = os.WriteFile(os.Getenv("PLUGINHOST_REPLY_FILE"), []byte(r.line), 0o644)
				}
			case <-time.After(5 * time.Second):
			}
			os.Exit(0)
		}
	}
}

// newTestHost 起一个 shim 包住的假宿主（nodePath=sh 脚本，entry 任意）。
func newTestHost(t *testing.T, mode string, mutate func(*HostConfig)) *Host {
	t.Helper()
	if runtime.GOOS == "windows" {
		// Deferred-minor 3：re-exec shim 是 /bin/sh 脚本，Windows 无 sh。
		t.Skip("re-exec shim requires a POSIX shell")
	}
	if os.Getenv("PLUGINHOST_TEST_BINARY") == "" {
		t.Skip("re-exec helper unavailable (PLUGINHOST_TEST_BINARY unset)")
	}
	shim := filepath.Join(t.TempDir(), "host-shim.sh")
	// 参数全部忽略：helper 由环境变量驱动。
	script := "#!/bin/sh\nexec \"$PLUGINHOST_TEST_BINARY\" -test.run=TestMain\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLUGINHOST_HELPER_MODE", mode)
	cfg := HostConfig{
		NodePath: shim,
		Entry:    "./extension-host-process.js",
		Project:  "",
	}
	if mutate != nil {
		mutate(&cfg)
	}
	host, err := StartHost(cfg)
	if err != nil {
		t.Fatalf("StartHost: %v", err)
	}
	t.Cleanup(host.Stop)
	if err := host.WaitReady(HostActivationTimeout); err != nil {
		t.Fatalf("ready: %v", err)
	}
	return host
}

func testDescriptor() Descriptor {
	return Descriptor{ID: "acme/flash", Version: "1.2.3", Root: ".", Entry: "./main.js", Tools: []string{"deal"}}
}

func TestHostReadyAndInvokeRoundTrip(t *testing.T) {
	host := newTestHost(t, "ok", nil)
	if err := host.Activate(testDescriptor(), HostActivationTimeout); err != nil {
		t.Fatalf("activate: %v", err)
	}
	value, err := host.Invoke("acme/flash", "tool", "deal", map[string]any{"deck": "a"}, nil, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(value, &decoded); err != nil {
		t.Fatalf("value = %s", value)
	}
	if decoded["kind"] != "tool" {
		t.Fatalf("decoded = %v", decoded)
	}
	stats, err := host.Stats(5 * time.Second)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats == nil {
		t.Fatal("stats must not be nil")
	}
	if err := host.Deactivate("acme/flash", 5*time.Second); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
}

func TestHostInvokeTimeout(t *testing.T) {
	host := newTestHost(t, "hang", nil)
	_, err := host.Invoke("acme/flash", "tool", "deal", nil, nil, 300*time.Millisecond, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out after 0 seconds") {
		t.Fatalf("err = %v, want timeout text", err)
	}
}

func TestHostInvokeCancelInflight(t *testing.T) {
	host := newTestHost(t, "hang", nil)
	var wg sync.WaitGroup
	errCh := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := host.Invoke("acme/flash", "tool", "deal", nil, nil, 30*time.Second, nil)
		errCh <- err
	}()
	time.Sleep(300 * time.Millisecond)
	host.CancelInflight("acme/flash")
	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "cancelled") {
			t.Fatalf("err = %v, want cancelled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("invoke did not return after cancel")
	}
}

func TestHostProgressForwarded(t *testing.T) {
	host := newTestHost(t, "progress", nil)
	_ = host.Activate(testDescriptor(), HostActivationTimeout)
	var progress []string
	value, err := host.Invoke("acme/flash", "tool", "deal", nil, nil, 5*time.Second, func(message, url string) {
		progress = append(progress, message)
	})
	if err != nil || string(value) != "\"done\"" {
		t.Fatalf("value = %s err = %v", value, err)
	}
	if len(progress) != 1 || progress[0] != "working" {
		t.Fatalf("progress = %v", progress)
	}
}

func TestHostExitedPropagates(t *testing.T) {
	host := newTestHost(t, "crash", nil)
	_, err := host.Invoke("acme/flash", "tool", "deal", nil, nil, 10*time.Second, nil)
	if err == nil || !strings.Contains(err.Error(), "the extension host exited") {
		t.Fatalf("err = %v, want host-exited propagation", err)
	}
}

func TestHostProtocolMismatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("re-exec shim requires a POSIX shell")
	}
	if os.Getenv("PLUGINHOST_TEST_BINARY") == "" {
		t.Skip("re-exec helper unavailable")
	}
	shim := filepath.Join(t.TempDir(), "host-shim.sh")
	script := "#!/bin/sh\nexec \"$PLUGINHOST_TEST_BINARY\" -test.run=TestMain\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLUGINHOST_HELPER_MODE", "ok")
	t.Setenv("PLUGINHOST_HELPER_PROTOCOL", "5")
	host, err := StartHost(HostConfig{NodePath: shim, Entry: "./x.js"})
	if err != nil {
		t.Fatalf("StartHost: %v", err)
	}
	t.Cleanup(host.Stop)
	err = host.WaitReady(HostActivationTimeout)
	if err == nil || !strings.Contains(err.Error(), "speaks protocol 5") {
		t.Fatalf("err = %v, want protocol mismatch", err)
	}
}

func TestHostReverseModelsReply(t *testing.T) {
	replyFile := filepath.Join(t.TempDir(), "reply.json")
	host := newTestHost(t, "models", func(cfg *HostConfig) {
		cfg.OnModels = func(ctx context.Context, folder, plugin string, request json.RawMessage) (any, error) {
			return map[string]any{"served": plugin}, nil
		}
		t.Setenv("PLUGINHOST_REPLY_FILE", replyFile)
	})
	_ = host.Activate(testDescriptor(), HostActivationTimeout)
	// helper 发出反向 models 请求后把宿主 reply 落盘再退出；等它。
	deadline := time.Now().Add(10 * time.Second)
	for {
		if data, err := os.ReadFile(replyFile); err == nil {
			var reply map[string]any
			if jsonErr := json.Unmarshal(data, &reply); jsonErr == nil {
				if reply["type"] == "models-reply" {
					value, _ := json.Marshal(reply["value"])
					if !strings.Contains(string(value), "served") || !strings.Contains(string(value), "acme/flash") {
						t.Fatalf("reply value = %s", value)
					}
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no models-reply observed")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestHostReverseNilHandlerErrors(t *testing.T) {
	// nil 钩子：browser 面板/页面各一句话（协议文案事实）。
	request := []byte(`{"operation":"panel"}`)
	err := browserUnavailableMessage(request)
	if err == nil || err.Error() != "Panels can't be opened here" {
		t.Fatalf("err = %v", err)
	}
	err = browserUnavailableMessage([]byte(`{"operation":"open"}`))
	if err == nil || err.Error() != "Browser access is unavailable here" {
		t.Fatalf("err = %v", err)
	}
}

func TestHostStopIsIdempotent(t *testing.T) {
	host := newTestHost(t, "ok", nil)
	host.Stop()
	host.Stop() // 不 panic、不挂起。
}
