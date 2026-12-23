package subscription

import (
	"context"
	"io"
	"net/http"
	"sort"

	"github.com/odysseythink/pantheon/harness/components/model"
	"github.com/odysseythink/pantheon/harness/schema"
)

// Config 构造订阅 ChatModel。
type Config struct {
	Leaser     Leaser
	Provider   string // 例如 "openai"（订阅 provider 的 catalog 标识）
	Model      string // Responses 侧模型 id
	Purpose    string // 准入登记用途（teacher_agent / graph_extraction 等）
	BaseURL    string // 空 → ResponsesClient 默认
	HTTPClient *http.Client
}

// Model 实现 harness model.ToolCallingChatModel：每次调用先从 Leaser 租
// 凭据，注入 Authorization 后经 stateless Responses 客户端派发。订阅请求
// 一经派发禁止重试——本模型返回的所有错误（含网络失败）都按不可重试分类
// （ErrorKind 全集见 errors.go；判据测试 model_test.go）。
type Model struct {
	leaser   Leaser
	provider string
	model    string
	purpose  string
	client   *ResponsesClient
	tools    []*schema.ToolInfo
}

// NewModel 构造订阅 ChatModel。
func NewModel(cfg Config) (*Model, error) {
	if cfg.Leaser == nil {
		return nil, errConfig("leaser is required")
	}
	if cfg.Model == "" {
		return nil, errConfig("model is required")
	}
	return &Model{
		leaser:   cfg.Leaser,
		provider: cfg.Provider,
		model:    cfg.Model,
		purpose:  cfg.Purpose,
		client:   NewResponsesClient(cfg.BaseURL, cfg.HTTPClient),
	}, nil
}

type configError struct{ msg string }

func (e *configError) Error() string { return "subscription: " + e.msg }

func errConfig(msg string) error { return &configError{msg: msg} }

// Generate 非流式：Stream 聚合（一期统一走流式，减一个 payload 分支）。
func (m *Model) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	stream, err := m.Stream(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	aggregated := &schema.Message{Role: schema.Assistant}
	var toolArgs = map[string]*schema.ToolCall{} // itemID → call
	for {
		chunk, err := stream.Recv()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		aggregated.Content += chunk.Content
		for i := range chunk.ToolCalls {
			call := chunk.ToolCalls[i]
			existing, ok := toolArgs[call.ID]
			if !ok {
				cp := call
				toolArgs[call.ID] = &cp
				continue
			}
			if call.Function.Arguments != "" {
				existing.Function.Arguments = call.Function.Arguments
			}
			if call.Function.Name != "" {
				existing.Function.Name = call.Function.Name
			}
		}
	}
	ids := make([]string, 0, len(toolArgs))
	for id := range toolArgs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		aggregated.ToolCalls = append(aggregated.ToolCalls, *toolArgs[id])
	}
	return aggregated, nil
}

// Stream 流式：租凭据 → 构造 payload → SSE 派发，事件经 schema.Pipe 转
// 为 harness 消息流。租约失效（lease.Done 关闭）中止在途流（KindAborted）。
func (m *Model) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	lease, err := m.leaser.Lease(ctx, m.provider, m.model, m.purpose)
	if err != nil {
		return nil, err // 准入拒绝：原样上抛（含 ErrBackgroundDisabled），不发 HTTP
	}
	payload, err := BuildPayload(m.model, input, m.tools, true)
	if err != nil {
		lease.Release()
		return nil, err
	}
	reader, err := m.client.Stream(ctx, lease.AccessToken, payload)
	if err != nil {
		lease.Release()
		return nil, err
	}
	sr, sw := schema.Pipe[*schema.Message](4)
	go pump(ctx, reader, lease, sw, m.pendingToolCalls())
	return sr, nil
}

// pendingToolCalls 建立每次调用的工具调用聚合工作区。
func (m *Model) pendingToolCalls() map[string]*schema.ToolCall {
	return map[string]*schema.ToolCall{}
}

// pump 把 Responses SSE 事件转成 harness 消息 chunk；lease 失效或 ctx 取消
// 中止流。结束必 Release。
func pump(ctx context.Context, reader *StreamReader, lease *Lease, sw *schema.StreamWriter[*schema.Message], calls map[string]*schema.ToolCall) {
	defer lease.Release()
	defer reader.Close()
	aborted := &Error{Kind: KindAborted}
	sendErr := func(err error) {
		sw.Send(nil, err)
		sw.Close()
	}
	type readResult struct {
		event StreamEvent
		err   error
	}
	next := func() chan readResult {
		ch := make(chan readResult, 1)
		go func() {
			event, err := reader.Next()
			ch <- readResult{event, err}
		}()
		return ch
	}
	current := next()
	for {
		select {
		case <-lease.Done:
			sendErr(aborted)
			return
		case <-ctx.Done():
			sendErr(&Error{Kind: KindAborted, Err: ctx.Err()})
			return
		case result := <-current:
			if result.err != nil {
				sendErr(result.err)
				return
			}
			if result.event.Err != nil {
				sendErr(result.event.Err)
				return
			}
			event := result.event
			chunk := &schema.Message{Role: schema.Assistant}
			if event.TextDelta != "" {
				chunk.Content = event.TextDelta
			}
			if event.ToolUpdate != nil {
				call := upsertCall(calls, event.ToolUpdate)
				chunk.ToolCalls = []schema.ToolCall{*call}
			}
			if event.Completed {
				sw.Send(&schema.Message{Role: schema.Assistant}, nil)
				sw.Close()
				return
			}
			sw.Send(chunk, nil)
			current = next()
		}
	}
}

// upsertCall 按 ItemID 聚合工具调用增量（name 来自 item.added；arguments
// 累积 delta、done 覆盖为全量）。
func upsertCall(calls map[string]*schema.ToolCall, update *ToolCallUpdate) *schema.ToolCall {
	call, ok := calls[update.ItemID]
	if !ok {
		call = &schema.ToolCall{ID: update.CallID, Type: "function", Function: schema.FunctionCall{Name: update.Name}}
		calls[update.ItemID] = call
	}
	if update.CallID != "" {
		call.ID = update.CallID
	}
	if update.Name != "" {
		call.Function.Name = update.Name
	}
	if update.Arguments != "" {
		call.Function.Arguments += update.Arguments
	}
	return call
}

// WithTools 不可变：返回共享 Leaser/配置、携带新工具面的新 Model。
func (m *Model) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	clone := *m
	clone.tools = make([]*schema.ToolInfo, len(tools))
	copy(clone.tools, tools)
	return &clone, nil
}
