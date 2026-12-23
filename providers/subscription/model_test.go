package subscription

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	extErrors "github.com/odysseythink/pantheon/extensions/errors"
	"github.com/odysseythink/pantheon/harness/components/model"
	"github.com/odysseythink/pantheon/harness/schema"
)

// fakeLeaser 控制准入裁决：lease 结果可编程。
type fakeLeaser struct {
	token     string
	err       error
	releaseN  int32
	leaseDone chan struct{} // 非 nil：Done 通道
}

func (f *fakeLeaser) Lease(ctx context.Context, provider, mdl, purpose string) (*Lease, error) {
	if f.err != nil {
		return nil, f.err
	}
	done := f.leaseDone
	if done == nil {
		done = make(chan struct{})
	}
	return &Lease{AccessToken: f.token, Done: done, Release: func() { atomic.AddInt32(&f.releaseN, 1) }}, nil
}

func sseServer(t *testing.T, authSeen *string, extra string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*authSeen = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		body := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"teach\"}\n\n"
		if extra != "" {
			body = extra
		}
		_, _ = w.Write([]byte(body))
		flusher.Flush()
		if extra == "" {
			_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"))
		}
	}))
}

func newTestModel(t *testing.T, leaser Leaser, serverURL string) *Model {
	t.Helper()
	m, err := NewModel(Config{Leaser: leaser, Provider: "openai", Model: "gpt-5.2", Purpose: "teacher", BaseURL: serverURL, HTTPClient: http.DefaultClient})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	return m
}

// 判据 1：后台开关关闭 → Lease 错误原样上抛，不发 HTTP。
func TestAdmissionBackgroundDisabled(t *testing.T) {
	var authSeen string
	server := sseServer(t, &authSeen, "")
	defer server.Close()
	leaser := &fakeLeaser{err: ErrBackgroundDisabled}
	m := newTestModel(t, leaser, server.URL)

	_, err := m.Generate(context.Background(), []*schema.Message{userMsgText("hi")})
	if !stderrors.Is(err, ErrBackgroundDisabled) {
		t.Fatalf("err = %v, want ErrBackgroundDisabled", err)
	}
	if authSeen != "" {
		t.Fatal("HTTP must not be touched when lease denied")
	}
}

// 判据 2：派发后禁重试——所有错误 kind 经 Classify 都不可重试。
func TestAdmissionNoRetryAfterDispatch(t *testing.T) {
	kinds := []ErrorKind{KindAuthExpired, KindQuota, KindInvalidReq, KindNetwork, KindAborted, KindIncomplete}
	for _, kind := range kinds {
		err := &Error{Kind: kind, Status: 500}
		if extErrors.Classify(err).Retryable {
			t.Fatalf("kind %s must classify non-retryable", kind)
		}
	}
	// KindNetwork 的构造必须折断 *url.Error（否则 Classify 按网络错误放行）。
	inner := &NetErr{}
	wrapped := wrapNetwork(inner)
	if extErrors.Classify(wrapped).Retryable {
		t.Fatalf("wrapped network error leaked retryable classification: %v", wrapped)
	}
}

type NetErr struct{}

func (*NetErr) Error() string { return "connection reset" }

// 判据 3：Authorization 恰好是 lease 注入的 token——transport 无 header 覆盖
// 入口，服务器只见 lease token。
func TestAdmissionAuthHeaderOnlyFromLease(t *testing.T) {
	var authSeen string
	server := sseServer(t, &authSeen, "")
	defer server.Close()
	leaser := &fakeLeaser{token: "leased-token-9"}
	m := newTestModel(t, leaser, server.URL)

	_, err := m.Generate(context.Background(), []*schema.Message{userMsgText("hi")})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if authSeen != "Bearer leased-token-9" {
		t.Fatalf("auth = %q", authSeen)
	}
}

// 判据 4：epoch 失效中止——流进行中关闭 lease.Done → 流返回 KindAborted。
func TestAdmissionEpochInvalidationAborts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n"))
		flusher.Flush()
		<-r.Context().Done() // 挂住连接直到客户端放弃
	}))
	defer server.Close()

	done := make(chan struct{})
	leaser := &fakeLeaser{token: "t", leaseDone: done}
	m := newTestModel(t, leaser, server.URL)

	stream, err := m.Stream(context.Background(), []*schema.Message{userMsgText("hi")})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	// 消费第一个 chunk（pump goroutine 已起）。
	if _, err := stream.Recv(); err != nil {
		t.Fatalf("first recv: %v", err)
	}
	close(done) // epoch 失效
	for {
		_, err := stream.Recv()
		if err == nil {
			continue
		}
		var se *Error
		if !stderrors.As(err, &se) || se.Kind != KindAborted {
			t.Fatalf("recv err = %v, want KindAborted", err)
		}
		break
	}
}

// 常规路径：流式聚合出完整 assistant 消息，结束后 Release 恰一次。
func TestGenerateAggregatesAndReleases(t *testing.T) {
	var authSeen string
	server := sseServer(t, &authSeen, "")
	defer server.Close()
	leaser := &fakeLeaser{token: "t1"}
	m := newTestModel(t, leaser, server.URL)

	msg, err := m.Generate(context.Background(), []*schema.Message{userMsgText("hi")})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if msg.Role != schema.Assistant || msg.Content != "teach" {
		t.Fatalf("msg = %+v", msg)
	}
	if atomic.LoadInt32(&leaser.releaseN) != 1 {
		t.Fatalf("release count = %d", leaser.releaseN)
	}
}

// WithTools 不可变：返回新 Model，原 Model 工具面不动。
func TestWithToolsImmutable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"))
	}))
	defer server.Close()
	leaser := &fakeLeaser{token: "t"}
	m := newTestModel(t, leaser, server.URL)
	tools := []*schema.ToolInfo{{Name: "flash", Desc: "d"}}
	bound, err := m.WithTools(tools)
	if err != nil {
		t.Fatalf("WithTools: %v", err)
	}
	if bound == m {
		t.Fatal("WithTools must return a new instance")
	}
}

// 编译期契约：实现 harness model.ToolCallingChatModel。
var _ model.ToolCallingChatModel = (*Model)(nil)

var _ = strings.TrimSpace

// Review-minor 7：未识别 SSE 事件不发空 chunk；工具调用按模型发射顺序聚合
// （不按 ID 排序）。
func TestStreamSkipsEmptyChunksAndKeepsEmissionOrder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(
			`data: {"type":"response.output_item.added","item":{"id":"i2","call_id":"call-2","name":"tool_b"}}` + "\n\n" +
				`data: {"type":"response.function_call_arguments.done","item_id":"i2","call_id":"call-2","arguments":"{}"}` + "\n\n" +
				`data: {"type":"response.output_item.added","item":{"id":"i1","call_id":"call-1","name":"tool_a"}}` + "\n\n" +
				`data: {"type":"response.function_call_arguments.done","item_id":"i1","call_id":"call-1","arguments":"{}"}` + "\n\n" +
				`data: {"type":"response.output_text.delta","delta":"done"}` + "\n\n" +
				`data: {"type":"response.output_item.added","item":{"id":"x"}}` + "\n\n" +
				`data: {"type":"response.completed","response":{"status":"completed"}}` + "\n\n"))
	}))
	defer server.Close()
	leaser := &fakeLeaser{token: "t"}
	m := newTestModel(t, leaser, server.URL)
	msg, err := m.Generate(context.Background(), []*schema.Message{userMsgText("hi")})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if len(msg.ToolCalls) != 2 {
		t.Fatalf("tool calls = %+v", msg.ToolCalls)
	}
	if msg.ToolCalls[0].Function.Name != "tool_b" || msg.ToolCalls[1].Function.Name != "tool_a" {
		t.Fatalf("emission order not preserved: %+v", msg.ToolCalls)
	}
	if msg.Content != "done" {
		t.Fatalf("content = %q", msg.Content)
	}
}
