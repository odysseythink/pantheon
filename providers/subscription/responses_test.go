package subscription

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	extErrors "github.com/odysseythink/pantheon/extensions/errors"
	"github.com/odysseythink/pantheon/harness/schema"
)

func sysMsg(t *testing.T, text string) *schema.Message {
	t.Helper()
	return &schema.Message{Role: schema.System, Content: text}
}

func userMsgText(text string) *schema.Message {
	return &schema.Message{Role: schema.User, Content: text}
}

// TestBuildPayloadShape：system → instructions、store=false、stream=true、
// tools 进 Responses namespace 格式（learnharness chatGPTPayload 特化）。
func TestBuildPayloadShape(t *testing.T) {
	tools := []*schema.ToolInfo{
		{Name: "flash", Desc: "make a card", ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
			"deck": {Type: schema.String},
		})},
	}
	payload, err := BuildPayload("gpt-5.2", []*schema.Message{
		sysMsg(t, "be a teacher"),
		userMsgText("hi"),
	}, tools, true)
	if err != nil {
		t.Fatalf("BuildPayload: %v", err)
	}
	if payload["model"] != "gpt-5.2" || payload["store"] != false || payload["stream"] != true {
		t.Fatalf("payload = %+v", payload)
	}
	if payload["instructions"] != "be a teacher" {
		t.Fatalf("instructions = %+v", payload["instructions"])
	}
	input, ok := payload["input"].([]inputItem)
	if !ok || len(input) != 1 || input[0].Role != "user" {
		t.Fatalf("input = %+v", payload["input"])
	}
	namespaced, ok := payload["tools"].([]map[string]any)
	if !ok || len(namespaced) != 1 || namespaced[0]["type"] != "namespace" {
		t.Fatalf("tools = %+v", payload["tools"])
	}
	inner := namespaced[0]["tools"].([]map[string]any)
	if inner[0]["name"] != "flash" || inner[0]["type"] != "function" {
		t.Fatalf("inner tool = %+v", inner[0])
	}
}

// TestTrimImagesToBudget：base64 图片总量超 30MB 预算时，最旧的先被替换成
// 占位文本，最新优先保留（learnharness trimChatGPTImagesToBudget 语义）。
func TestTrimImagesToBudget(t *testing.T) {
	big := makeBigImage("A", 2*1024*1024)   // 2MB
	huge := makeBigImage("B", 29*1024*1024) // 29MB
	small := makeBigImage("C", 1*1024*1024) // 1MB
	// 总量 32MB > 30MB：最旧（big）被裁，huge+small 保留。
	messages := []*schema.Message{
		userWithImage(big),
		userWithImage(huge),
		userWithImage(small),
	}
	trimmed := TrimImagesToBudget(messages, ImageByteBudget)
	if len(trimmed) != 3 {
		t.Fatalf("len = %d", len(trimmed))
	}
	if got := firstPartText(trimmed[0]); !strings.Contains(got, "Image omitted") {
		t.Fatalf("oldest image not trimmed: %q", got)
	}
	if firstPartImage(trimmed[1]) == "" || firstPartImage(trimmed[2]) == "" {
		t.Fatal("newest images must survive")
	}
	// 原始历史不被改动（saved history intact）。
	if firstPartImage(messages[0]) == "" {
		t.Fatal("input history was mutated")
	}
}

// TestResponsesStreamAndErrors：httptest SSE 服务器——正常流聚合、413/401/
// 429 分类、Authorization 恰好为注入 token、只派发一次。
func TestResponsesStreamAndErrors(t *testing.T) {
	authSeen := ""
	dispatches := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatches++
		authSeen = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/responses" {
			t.Errorf("path = %s", r.URL.Path)
			return
		}
		switch r.Header.Get("X-Test-Case") {
		case "413":
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"error":{"code":"request_too_large"}}`))
			return
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"invalid_grant"}}`))
			return
		case "429":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"quota_exceeded"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(strings.Join([]string{
			`event: response.output_text.delta`,
			`data: {"type":"response.output_text.delta","delta":"hello "}`,
			``,
			`event: response.output_text.delta`,
			`data: {"type":"response.output_text.delta","delta":"world"}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":3,"output_tokens":5}}}`,
			``,
		}, "\n") + "\n"))
	}))

	client := NewResponsesClient(server.URL+"/v1", testClient())

	// 正常流。
	reader, err := client.Stream(errorCase(""), "lease-token", map[string]any{"model": "m", "input": []any{}})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	var text strings.Builder
	var usage Usage
	for {
		ev, err := reader.Next()
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if ev.TextDelta != "" {
			text.WriteString(ev.TextDelta)
		}
		if ev.Completed {
			usage = ev.Usage
			break
		}
		if ev.Err != nil {
			t.Fatalf("stream error: %+v", ev.Err)
		}
	}
	if text.String() != "hello world" {
		t.Fatalf("text = %q", text.String())
	}
	if usage.OutputTokens != 5 {
		t.Fatalf("usage = %+v", usage)
	}

	// Authorization 恰好是注入 token（准入判据 3 的 transport 半边）。
	if authSeen != "Bearer lease-token" {
		t.Fatalf("auth = %q", authSeen)
	}

	// 错误分类。
	cases := map[string]ErrorKind{
		"413": KindInvalidReq,
		"401": KindAuthExpired,
		"429": KindQuota,
	}
	for tc, want := range cases {
		// HTTP 级错误直接从 Stream 返回（headers 已收到的失败不必造 reader）。
		_, err := client.Stream(errorCase(tc), "t", map[string]any{})
		var se *Error
		if !errors.As(err, &se) || se.Kind != want {
			t.Fatalf("case %s err = %v, want kind %s", tc, err, want)
		}
	}
	if dispatches != 4 {
		t.Fatalf("dispatches = %d", dispatches)
	}
}

// TestNetworkErrorKind：连接失败显式包装为 KindNetwork（*url.Error 不逃逸成
// 可重试分类，Task 7 判据 2 的地基）。
func TestNetworkErrorKind(t *testing.T) {
	client := NewResponsesClient("http://127.0.0.1:1/nope", http.DefaultClient)
	_, err := client.Stream(context.Background(), "t", map[string]any{})
	var se *Error
	if !errors.As(err, &se) || se.Kind != KindNetwork {
		t.Fatalf("err = %v, want KindNetwork", err)
	}
	// *url.Error 不逃逸：Classify 判不可重试（Task 7 判据 2 的地基）。
	if extErrors.Classify(err).Retryable {
		t.Fatal("network error must classify non-retryable")
	}
}

// TestStreamAbort：ctx 取消 → KindAborted。
func TestStreamAbort(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n"))
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	client := NewResponsesClient(server.URL, http.DefaultClient)
	ctx, cancel := context.WithCancel(context.Background())
	reader, err := client.Stream(ctx, "t", map[string]any{})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if _, err := reader.Next(); err != nil {
		t.Fatalf("first Next: %v", err)
	}
	cancel()
	for {
		ev, err := reader.Next()
		if err != nil || ev.Err != nil {
			if ev.Err == nil || ev.Err.Kind != KindAborted {
				t.Fatalf("ev=%+v err=%v, want KindAborted", ev, err)
			}
			break
		}
	}
}

// --- helpers ---

// errorCase / testClient：经 RoundTripper 注入测试头——客户端 API 本身不带
// 任何 header 覆盖入口（准入判据 3）。
type caseKey struct{}

func errorCase(name string) context.Context {
	return context.WithValue(context.Background(), caseKey{}, name)
}

func testClient() *http.Client {
	return &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if name, _ := r.Context().Value(caseKey{}).(string); name != "" {
			r.Header.Set("X-Test-Case", name)
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func makeBigImage(tag string, bytes int) string {
	// base64 body of `bytes` chars (data URI payload, utf8 bytes ≈ base64 chars).
	return strings.Repeat(tag, bytes)
}

func userWithImage(data string) *schema.Message {
	return &schema.Message{
		Role: schema.User,
		MultiContent: []schema.ChatMessagePart{
			{Type: schema.ChatMessagePartTypeImageURL, ImageURL: &schema.ChatMessageImageURL{URL: "data:image/png;base64," + data}},
		},
	}
}

func firstPartText(m *schema.Message) string {
	if m == nil || len(m.MultiContent) == 0 {
		return ""
	}
	return m.MultiContent[0].Text
}

func firstPartImage(m *schema.Message) string {
	if m == nil || len(m.MultiContent) == 0 {
		return ""
	}
	if m.MultiContent[0].Type == schema.ChatMessagePartTypeImageURL && m.MultiContent[0].ImageURL != nil {
		return m.MultiContent[0].ImageURL.URL
	}
	return ""
}

// Fix-review 1：UserInputMultiContent 路径的图片同样受预算约束（评审
// Important-1：原实现重建循环只看 MultiContent，现代 schema 路径静默失守）。
func TestTrimImagesUserInputMultiContentPath(t *testing.T) {
	huge := strings.Repeat("B", 29*1024*1024)
	big := strings.Repeat("A", 2*1024*1024)
	messages := []*schema.Message{
		{Role: schema.User, UserInputMultiContent: []schema.MessageInputPart{
			{Type: schema.ChatMessagePartTypeImageURL, Image: &schema.MessageInputImage{MessagePartCommon: schema.MessagePartCommon{URL: strPtr("data:image/png;base64," + big)}}},
		}},
		{Role: schema.User, UserInputMultiContent: []schema.MessageInputPart{
			{Type: schema.ChatMessagePartTypeImageURL, Image: &schema.MessageInputImage{MessagePartCommon: schema.MessagePartCommon{URL: strPtr("data:image/png;base64," + huge)}}},
		}},
	}
	trimmed := TrimImagesToBudget(messages, ImageByteBudget)
	if got := trimmed[0].MultiContent; len(got) != 1 || got[0].Type != schema.ChatMessagePartTypeText || !strings.Contains(got[0].Text, "Image omitted") {
		t.Fatalf("oldest (UserInputMultiContent) not trimmed: %+v", got)
	}
	if len(trimmed[1].MultiContent) != 0 || trimmed[1].UserInputMultiContent == nil {
		t.Fatalf("newest must survive via original field: %+v / %+v", trimmed[1].MultiContent, trimmed[1].UserInputMultiContent)
	}
	if messages[0].UserInputMultiContent[0].Image == nil {
		t.Fatal("input history was mutated")
	}
}

func strPtr(s string) *string { return &s }

// Fix-review 3：单条 SSE data 行超过 64KB（大 arguments 的 done 事件）不得
// 死于 bufio.ErrTooLong。
func TestStreamLargeSSELine(t *testing.T) {
	big := strings.Repeat("x", 128*1024)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"type":"response.function_call_arguments.done","item_id":"i1","call_id":"c1","arguments":"` + big + `"}` + "\n\n"))
	}))
	defer server.Close()
	client := NewResponsesClient(server.URL, http.DefaultClient)
	reader, err := client.Stream(context.Background(), "t", map[string]any{})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	ev, err := reader.Next()
	if err != nil || ev.ToolUpdate == nil || len(ev.ToolUpdate.Arguments) < 128*1024 {
		t.Fatalf("ev=%+v err=%v, want large tool update", ev, err)
	}
}
