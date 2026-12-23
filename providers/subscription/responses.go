package subscription

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/odysseythink/pantheon/harness/schema"
	"github.com/odysseythink/pantheon/providers/netproxy"
)

// DefaultBaseURL 与 pi-ai openai-responses transport 一致
// （learnharness chatgpt-stream.ts:107：baseUrl https://api.openai.com/v1）；
// 端点路径 /responses。Authorization = ChatGPT 订阅 access token。
const (
	DefaultBaseURL = "https://api.openai.com/v1"
	responsesPath  = "/responses"
	// ImageByteBudget：base64 图片字节总预算（learnharness
	// CHATGPT_IMAGE_BYTE_BUDGET = 30 * 1024 * 1024）。
	ImageByteBudget  = 30 * 1024 * 1024
	omittedImageNote = "[Image omitted to stay within request size limit.]"
	toolNamespace    = "odybox"
)

// Usage 是 response.completed 携带的 token 用量。
type Usage struct {
	InputTokens  int
	OutputTokens int
}

// inputItem 是 stateless Responses input 的一个条目（role + content）。
type inputItem struct {
	Type    string `json:"type,omitempty"`
	Role    string `json:"role,omitempty"`
	Content any    `json:"content,omitempty"`
	// function_call / function_call_output 条目
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Output    string `json:"output,omitempty"`
}

// BuildPayload 组装 stateless Responses payload：system 消息折叠为
// instructions（developer role 语义——ChatGPT 后端要求 stateless input 里不
// 带 system）、其余消息进 input、tools 进 namespace 格式、store=false。
// 图片预算在此裁剪（learnharness trimChatGPTImagesToBudget 在 history 变换期
// 主动裁，不等 413）。原始 messages 不被改动。
func BuildPayload(model string, messages []*schema.Message, tools []*schema.ToolInfo, stream bool) (map[string]any, error) {
	messages = TrimImagesToBudget(messages, ImageByteBudget)
	payload := map[string]any{
		"model":  model,
		"store":  false,
		"stream": stream,
	}
	var instructions []string
	input := make([]inputItem, 0, len(messages))
	for _, msg := range messages {
		switch msg.Role {
		case schema.System:
			instructions = append(instructions, msg.Content)
			continue
		case schema.Assistant:
			for i := range msg.ToolCalls {
				call := msg.ToolCalls[i]
				input = append(input, inputItem{Type: "function_call", CallID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
			}
			if msg.Content != "" {
				input = append(input, inputItem{Role: "assistant", Content: []map[string]any{{"type": "output_text", "text": msg.Content}}})
			}
			continue
		case schema.Tool:
			input = append(input, inputItem{Type: "function_call_output", CallID: msg.ToolCallID, Output: msg.Content})
			continue
		}
		// user（含多模态）
		parts := messageParts(msg)
		if len(parts) > 0 {
			content := make([]map[string]any, 0, len(parts))
			for _, part := range parts {
				switch part.Type {
				case schema.ChatMessagePartTypeText:
					content = append(content, map[string]any{"type": "input_text", "text": part.Text})
				case schema.ChatMessagePartTypeImageURL:
					content = append(content, map[string]any{"type": "input_image", "image_url": imageURLString(part.ImageURL)})
				default:
					// 音视频等订阅模型一期不承载：静默跳过（承载面见 Task 7 装配）。
				}
			}
			input = append(input, inputItem{Role: "user", Content: content})
			continue
		}
		input = append(input, inputItem{Role: "user", Content: []map[string]any{{"type": "input_text", "text": msg.Content}}})
	}
	payload["input"] = input
	if len(instructions) > 0 {
		payload["instructions"] = strings.Join(instructions, "\n\n")
	}
	if len(tools) > 0 {
		inner := make([]map[string]any, 0, len(tools))
		for _, tool := range tools {
			function := map[string]any{"type": "function", "name": tool.Name, "description": tool.Desc}
			if tool.ParamsOneOf != nil {
				js, err := tool.ParamsOneOf.ToJSONSchema()
				if err == nil && js != nil {
					function["parameters"] = js
				}
			}
			inner = append(inner, function)
		}
		payload["tools"] = []map[string]any{{
			"type":        "namespace",
			"name":        toolNamespace,
			"description": "OdyBox local tools",
			"tools":       inner,
		}}
	}
	return payload, nil
}

// TrimImagesToBudget 把 base64 图片（data URI）限制在 newest-first 的连续
// 后缀里：一旦某图放不进剩余预算，它及其更旧的图片全部替换为占位文本；
// 不改动传入的历史（learnharness trimChatGPTImagesToBudget 语义）。
func TrimImagesToBudget(messages []*schema.Message, maxBytes int) []*schema.Message {
	// 收集 (消息下标, part 下标, 字节数) 倒序遍历。
	type slot struct{ mi, pi, bytes int }
	var slots []slot
	for mi, msg := range messages {
		for pi, part := range messageParts(msg) {
			if part.Type != schema.ChatMessagePartTypeImageURL || part.ImageURL == nil {
				continue
			}
			data := imageURLString(part.ImageURL)
			if !strings.HasPrefix(data, "data:") {
				continue
			}
			// 只计 base64 数据段（learnharness 计 block.data，不含 data: 前缀）。
			payloadStart := strings.Index(data, ";base64,")
			if payloadStart < 0 {
				continue
			}
			slots = append(slots, slot{mi: mi, pi: pi, bytes: len(data) - payloadStart - len(";base64,")})
		}
	}
	if len(slots) == 0 {
		return messages
	}
	used, exceeded := 0, false
	omit := map[[2]int]bool{}
	for i := len(slots) - 1; i >= 0; i-- { // newest first
		s := slots[i]
		if !exceeded && used+s.bytes <= maxBytes {
			used += s.bytes
			continue
		}
		exceeded = true
		omit[[2]int{s.mi, s.pi}] = true
	}
	if !exceeded {
		return messages
	}
	out := make([]*schema.Message, len(messages))
	copy(out, messages)
	for mi, msg := range out {
		// 重建走同一 messageParts 视图（UserInputMultiContent 两条路径都被
		// 预算约束），替换结果统一写回 clone 的 MultiContent 并清掉
		// UserInputMultiContent——BuildPayload 同样经 messageParts 读，形状
		// 一致；原消息不改。
		parts := messageParts(msg)
		if len(parts) == 0 {
			continue
		}
		changed := false
		replaced := make([]schema.ChatMessagePart, len(parts))
		copy(replaced, parts)
		for pi, part := range replaced {
			if part.Type == schema.ChatMessagePartTypeImageURL && omit[[2]int{mi, pi}] {
				replaced[pi] = schema.ChatMessagePart{Type: schema.ChatMessagePartTypeText, Text: omittedImageNote}
				changed = true
			}
		}
		if changed {
			clone := *msg
			clone.UserInputMultiContent = nil
			clone.MultiContent = replaced
			out[mi] = &clone
		}
	}
	return out
}

// messageParts 把消息的两种多模态载体统一为 ChatMessagePart（裁剪与
// payload 构建只面对一种形状）。
func messageParts(m *schema.Message) []schema.ChatMessagePart {
	if len(m.UserInputMultiContent) == 0 {
		return m.MultiContent
	}
	parts := make([]schema.ChatMessagePart, 0, len(m.UserInputMultiContent))
	for _, p := range m.UserInputMultiContent {
		part := schema.ChatMessagePart{Type: p.Type, Text: p.Text}
		if p.Image != nil {
			image := &schema.ChatMessageImageURL{}
			if p.Image.URL != nil {
				image.URL = *p.Image.URL
			} else if p.Image.Base64Data != nil {
				image.URL = "data:" + p.Image.MIMEType + ";base64," + *p.Image.Base64Data
			}
			part.ImageURL = image
		}
		parts = append(parts, part)
	}
	return parts
}

func imageURLString(u *schema.ChatMessageImageURL) string {
	if u == nil {
		return ""
	}
	if u.URL != "" {
		return u.URL
	}
	return u.URI
}

// StreamEvent 是 SSE 流的一个已解析事件。文本增量、工具调用增量、终态三选一。
type StreamEvent struct {
	TextDelta  string
	ToolUpdate *ToolCallUpdate
	Completed  bool
	Usage      Usage
	Err        *Error
}

// ToolCallUpdate 聚合同一 Responses output item 的工具调用增量。
type ToolCallUpdate struct {
	ItemID    string
	CallID    string
	Name      string
	Arguments string // 累积后的完整 arguments（arguments.done 时）
}

// ResponsesClient 是 stateless Responses API 的流式客户端。单派发
// （一次调用恰一个 HTTP 请求，无内部重试——订阅请求一经派发禁止重试）。
type ResponsesClient struct {
	BaseURL string
	HTTP    *http.Client
}

// NewResponsesClient 构造客户端；httpClient nil → netproxy（公网出口统一
// 走代理工厂）。
func NewResponsesClient(baseURL string, httpClient *http.Client) *ResponsesClient {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if httpClient == nil {
		httpClient = netproxy.NewClient(0)
	}
	return &ResponsesClient{BaseURL: baseURL, HTTP: httpClient}
}

// Stream 发起一次流式请求并返回事件读取器。accessToken 是 Authorization
// Bearer 的唯一来源——调用方无法经本 API 注入或覆盖任何 header。
func (c *ResponsesClient) Stream(ctx context.Context, accessToken string, payload map[string]any) (*StreamReader, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+responsesPath, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Authorization", "Bearer "+accessToken)
	response, err := c.HTTP.Do(request)
	if err != nil {
		// 不判 ctx 错误为网络：ctx 取消归 KindAborted（调用方中止语义）。
		if ctx.Err() != nil {
			return nil, &Error{Kind: KindAborted, Err: ctx.Err()}
		}
		return nil, wrapNetwork(err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		response.Body.Close()
		return nil, classifyHTTPError(response.StatusCode, string(raw))
	}
	scanner := bufio.NewScanner(io.LimitReader(response.Body, 1<<30))
	// 单条 SSE data 行可远超 64KB（function_call_arguments.done 携带全量
	// arguments）——上限提到 8MB，超限仍按错误终止而不是误吞。
	scanner.Buffer(make([]byte, 0, 64*1024), 8<<20)
	return &StreamReader{scanner: scanner, body: response.Body, ctx: ctx}, nil
}

// classifyHTTPError 把 token/model 端点的非 2xx 映射为 ErrorKind
// （分类对照 learnharness chatGPTStreamError 的正则序）。
func classifyHTTPError(status int, body string) *Error {
	lower := strings.ToLower(body)
	code := errorCode(body)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden ||
		strings.Contains(lower, "invalid_grant") || strings.Contains(lower, "expired") ||
		strings.Contains(lower, "invalid_user"):
		return &Error{Kind: KindAuthExpired, Status: status, Code: code, Body: body}
	case status == http.StatusTooManyRequests || strings.Contains(lower, "quota") ||
		strings.Contains(lower, "usage_limit"):
		return &Error{Kind: KindQuota, Status: status, Code: code, Body: body}
	case status == http.StatusRequestEntityTooLarge || strings.Contains(lower, "payload too large") ||
		strings.Contains(lower, "request_too_large"):
		return &Error{Kind: KindInvalidReq, Status: status, Code: code, Body: body}
	default:
		return &Error{Kind: KindInvalidReq, Status: status, Code: code, Body: body}
	}
}

func errorCode(body string) string {
	var parsed struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err == nil && parsed.Error.Code != "" {
		return parsed.Error.Code
	}
	return ""
}

// StreamReader 逐事件读 SSE。Next 在流结束时返回 Completed 事件；异常终止
// （未到 response.completed）返回带 Err 的事件。
type StreamReader struct {
	scanner *bufio.Scanner
	body    io.Closer
	ctx     context.Context

	data      []string // 当前事件积攒的 data 行
	completed bool
	text      strings.Builder
	failed    *Error
}

// Next 返回下一事件；Completed 后再读返回 io.EOF 经 Err=io.EOF? —— 约定：
// Completed 后继续 Next 返回一个 Err=KindAborted? 不：返回 io.EOF 以便
// 调用方自然结束循环。见实现。
func (r *StreamReader) Next() (StreamEvent, error) {
	for r.scanner.Scan() {
		if r.ctx.Err() != nil {
			return StreamEvent{Err: &Error{Kind: KindAborted, Err: r.ctx.Err()}}, nil
		}
		line := r.scanner.Text()
		switch {
		case strings.HasPrefix(line, "data:"):
			r.data = append(r.data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			continue
		case line == "":
			if len(r.data) == 0 {
				continue
			}
			payload := strings.Join(r.data, "\n")
			r.data = r.data[:0]
			event, done, err := r.handlePayload(payload)
			if err != nil {
				return StreamEvent{}, err
			}
			_ = done
			return event, nil // 每个事件都交给调用方；终态由调用方按 Completed/Err 判断
		}
	}
	if err := r.scanner.Err(); err != nil {
		if r.ctx.Err() != nil {
			return StreamEvent{Err: &Error{Kind: KindAborted, Err: r.ctx.Err()}}, nil
		}
		return StreamEvent{}, fmt.Errorf("read stream: %w", err)
	}
	// 流自然结束但没等到 response.completed → incomplete 终态。
	if !r.completed {
		if r.failed != nil {
			return StreamEvent{Err: r.failed}, nil
		}
		return StreamEvent{Err: &Error{Kind: KindIncomplete, Body: r.text.String()}}, nil
	}
	return StreamEvent{}, io.EOF
}

// Close 释放底层连接。
func (r *StreamReader) Close() error { return r.body.Close() }

// handlePayload 解析一个 SSE data JSON。返回 (事件, 是否终止读取循环, 错误)。
func (r *StreamReader) handlePayload(payload string) (StreamEvent, bool, error) {
	var event struct {
		Type  string `json:"type"`
		Delta string `json:"delta"`
		Item  struct {
			ID     string `json:"id"`
			CallID string `json:"call_id"`
			Name   string `json:"name"`
		} `json:"item"`
		ItemID    string `json:"item_id"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Response  struct {
			Status string `json:"status"`
			Error  *struct {
				Code string `json:"code"`
			} `json:"error"`
			Usage struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		} `json:"response"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		return StreamEvent{}, false, fmt.Errorf("bad SSE payload: %w", err)
	}
	switch event.Type {
	case "response.output_text.delta":
		r.text.WriteString(event.Delta)
		return StreamEvent{TextDelta: event.Delta}, false, nil
	case "response.output_item.added":
		if event.Item.Name != "" {
			return StreamEvent{ToolUpdate: &ToolCallUpdate{ItemID: event.Item.ID, CallID: event.Item.CallID, Name: event.Item.Name}}, false, nil
		}
	case "response.function_call_arguments.delta":
		return StreamEvent{ToolUpdate: &ToolCallUpdate{ItemID: event.ItemID, CallID: event.CallID, Name: event.Name, Arguments: event.Delta}}, false, nil
	case "response.function_call_arguments.done":
		return StreamEvent{ToolUpdate: &ToolCallUpdate{ItemID: event.ItemID, CallID: event.CallID, Arguments: event.Arguments}}, false, nil
	case "response.completed":
		if event.Response.Error != nil && event.Response.Error.Code != "" {
			r.failed = classifyStreamFailure(event.Response.Error.Code)
			return StreamEvent{Err: r.failed}, true, nil
		}
		r.completed = true
		return StreamEvent{Completed: true, Usage: Usage(event.Response.Usage)}, true, nil
	case "response.failed", "response.incomplete", "error":
		code := event.Code
		if event.Response.Error != nil {
			code = event.Response.Error.Code
		}
		if code == "" {
			code = event.Message
		}
		r.failed = classifyStreamFailure(code)
		return StreamEvent{Err: r.failed}, true, nil
	}
	return StreamEvent{}, false, nil
}

// classifyStreamFailure 按 provider 错误码分类流内失败（对照
// chatGPTStreamError 正则）。
func classifyStreamFailure(code string) *Error {
	lower := strings.ToLower(code)
	switch {
	case strings.Contains(lower, "quota") || strings.Contains(lower, "usage_limit") || strings.Contains(lower, "429"):
		return &Error{Kind: KindQuota, Code: code}
	case strings.Contains(lower, "expired") || strings.Contains(lower, "invalid_grant") ||
		strings.Contains(lower, "invalid_user") || strings.Contains(lower, "401"):
		return &Error{Kind: KindAuthExpired, Code: code}
	case strings.Contains(lower, "cancel") || strings.Contains(lower, "abort") ||
		strings.Contains(lower, "closed") || strings.Contains(lower, "disconnect"):
		return &Error{Kind: KindAborted, Code: code}
	default:
		return &Error{Kind: KindInvalidReq, Code: code}
	}
}
