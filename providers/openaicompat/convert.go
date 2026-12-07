package openaicompat

import (
	"fmt"

	"github.com/odysseythink/mlog"
	"github.com/odysseythink/pantheon/core"
	"github.com/odysseythink/pantheon/types"
)

// ToOpenAIMessages converts core.Message slice to OpenAI wire format.
func ToOpenAIMessages(msgs []core.Message, systemPrompt string) ([]Message, error) {
	var out []Message
	if systemPrompt != "" {
		out = append(out, Message{Role: "system", Content: systemPrompt})
	}
	// OpenAI 的 tool 消息只能带文本：工具结果里的图片（面板、浏览器截图）
	// 在一段连续的 tool 消息之后补一条 user 消息交付，模型才看得见画面。
	// 只有真的带图片时才多这一条，纯文本会话的形状不变。
	var pendingImages []ContentParter
	flushImages := func() {
		if len(pendingImages) == 0 {
			return
		}
		parts := append([]ContentParter{{Type: "text", Text: "Images returned by the tools above."}}, pendingImages...)
		pendingImages = nil
		out = append(out, Message{Role: "user", Content: parts})
	}
	for i, m := range msgs {
		// RoleTool 消息中包含多个 ToolResultPart 时，拆分成多条 tool 消息
		if m.Role == core.MESSAGE_ROLE_TOOL {
			for _, part := range m.Content {
				if tr, ok := part.(core.ToolResultPart); ok {
					out = append(out, Message{
						Role:       "tool",
						ToolCallID: tr.ToolCallID,
						Content:    contentToString(tr.Content),
					})
					pendingImages = append(pendingImages, toolResultImages(tr.Content)...)
				}
			}
			continue
		}
		flushImages()
		om, err := toOpenAIMessage(m)
		if err != nil {
			if core.VerboseHTTP() {
				mlog.Debugf("[ToOpenAIMessages] msg[%d] role=%s ERROR: %v", i, m.Role, err)
			}
			return nil, err
		}
		// 只输出结构信息，不输出 content：
		// content 里是业务文档正文（提示词全文、base64 图片），
		// 无条件打印到标准输出会造成业务数据泄露。
		if core.VerboseHTTP() {
			mlog.Debugf("[ToOpenAIMessages] msg[%d] role=%s tool_call_id=%s content_type=%T",
				i, om.Role, om.ToolCallID, om.Content)
		}
		out = append(out, om)
	}
	flushImages()
	return out, nil
}

// toolResultImages 取工具结果里的图片，转成 user 消息能用的 image_url 分片。
// 只有 URL 的图片保持原样（OpenAI 可以拉外链）；既无字节又无地址的丢掉。
func toolResultImages(parts []core.ContentParter) []ContentParter {
	var out []ContentParter
	for _, part := range parts {
		image, ok := part.(core.ImagePart)
		if !ok {
			continue
		}
		url, ok := image.ResolveURL()
		if !ok {
			continue
		}
		out = append(out, ContentParter{
			Type: "image_url",
			ImageURL: &struct {
				URL    string `json:"url"`
				Detail string `json:"detail,omitempty"`
			}{URL: url, Detail: image.Detail},
		})
	}
	return out
}

func toOpenAIMessage(m core.Message) (Message, error) {
	switch m.Role {
	case core.MESSAGE_ROLE_SYSTEM:
		return Message{Role: "system", Content: contentToString(m.Content)}, nil
	case core.MESSAGE_ROLE_USER:
		content, err := contentToOpenAI(m.Content)
		if err != nil {
			return Message{}, err
		}
		return Message{Role: "user", Content: content}, nil
	case core.MESSAGE_ROLE_ASSISTANT:
		msg := Message{Role: "assistant"}
		var textParts []string
		for _, part := range m.Content {
			switch p := part.(type) {
			case core.TextPart:
				textParts = append(textParts, p.Text)
			case core.ToolCallPart:
				msg.ToolCalls = append(msg.ToolCalls, types.ToolCall{
					ID:   p.ID,
					Type: "function",
					Function: struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					}{
						Name:      p.Name,
						Arguments: p.Arguments,
					},
				})
			case core.ReasoningPart:
				// Reasoning (chain-of-thought) must not be replayed to
				// OpenAI-compatible APIs; drop it silently.
			default:
				return Message{}, fmt.Errorf("openai: unsupported content part in assistant message: %T", part)
			}
		}
		if len(textParts) > 0 {
			msg.Content = joinTexts(textParts)
		}
		return msg, nil
	case core.MESSAGE_ROLE_TOOL:
		if len(m.Content) > 0 {
			return Message{
				Role:       "tool",
				ToolCallID: toolResultCallID(m.Content),
				Content:    contentToString(m.Content),
			}, nil
		}
	}
	return Message{Role: string(m.Role), Content: contentToString(m.Content)}, nil
}

func contentToString(parts []core.ContentParter) string {
	var texts []string
	for _, part := range parts {
		switch p := part.(type) {
		case core.TextPart:
			texts = append(texts, p.Text)
		case core.ToolResultPart:
			if s := contentToString(p.Content); s != "" {
				texts = append(texts, s)
			}
		case core.ToolResultErrorPart:
			texts = append(texts, p.Error)
		}
	}
	return joinTexts(texts)
}

func contentToOpenAI(parts []core.ContentParter) (any, error) {
	if len(parts) == 1 {
		switch p := parts[0].(type) {
		case core.TextPart:
			return p.Text, nil
		case core.ToolResultPart:
			return contentToString(p.Content), nil
		case core.ToolResultErrorPart:
			return p.Error, nil
		}
	}
	var out []ContentParter
	for _, part := range parts {
		switch p := part.(type) {
		case core.TextPart:
			out = append(out, ContentParter{Type: "text", Text: p.Text})
		case core.ToolResultErrorPart:
			out = append(out, ContentParter{Type: "text", Text: p.Error})
		case core.ImagePart:
			url, ok := p.ResolveURL()
			if !ok {
				return nil, fmt.Errorf("openai: image part has neither url nor data")
			}
			out = append(out, ContentParter{
				Type: "image_url",
				ImageURL: &struct {
					URL    string `json:"url"`
					Detail string `json:"detail,omitempty"`
				}{
					URL:    url,
					Detail: p.Detail,
				},
			})
		case core.ToolResultPart:
			out = append(out, ContentParter{Type: "text", Text: contentToString(p.Content)})
		default:
			return nil, fmt.Errorf("openai: unsupported content part in user message: %T", part)
		}
	}
	return out, nil
}

func toolResultCallID(parts []core.ContentParter) string {
	for _, part := range parts {
		if p, ok := part.(core.ToolResultPart); ok {
			return p.ToolCallID
		}
	}
	return ""
}

func joinTexts(texts []string) string {
	result := ""
	for i, t := range texts {
		if i > 0 {
			result += "\n"
		}
		result += t
	}
	return result
}

// ToOpenAITools converts core tool definitions to OpenAI format.
// If a tool has ProviderTool set, it is passed through as-is (provider-native).
func ToOpenAITools(tools []core.ToolDefinition) []any {
	var out []any
	for _, t := range tools {
		if pdt, ok := core.IsProviderDefinedTool(t.ProviderTool); ok {
			switch pdt.ID {
			case "openai.web_search_preview":
				out = append(out, map[string]any{"type": "web_search_preview"})
			default:
				out = append(out, t.ProviderTool) // unknown ID: fallback to opaque
			}
			continue
		}
		if t.ProviderTool != nil {
			out = append(out, t.ProviderTool)
			continue
		}
		// Merge per-tool ProviderOptions (placeholder for future use)
		if t.ProviderOptions != nil {
			if opts, ok := t.ProviderOptions.Get("openai"); ok {
				_ = opts
			}
			if opts, ok := t.ProviderOptions.Get("openaicompat"); ok {
				switch v := opts.(type) {
				case *ProviderOptions:
					_ = v
				case ProviderOptions:
					_ = v
				}
			}
		}
		out = append(out, Tool{
			Type: "function",
			Function: Function{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.Parameters,
			},
		})
	}
	return out
}

// ToCoreResponse converts OpenAI ChatCompletionResponse to core.Response.
func ToCoreResponse(resp *ChatCompletionResponse, model string) (*core.Response, error) {
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("no choices in response")
	}
	choice := resp.Choices[0]
	msg := core.Message{Role: core.MESSAGE_ROLE_ASSISTANT}

	if text, ok := choice.Message.Content.(string); ok && text != "" {
		msg.Content = append(msg.Content, core.TextPart{Text: text})
	}
	if reasoning := choice.Message.GetReasoningContent(); reasoning != "" {
		msg.Content = append(msg.Content, core.ReasoningPart{Text: reasoning})
		if text, ok := choice.Message.Content.(string); !ok || text == "" {
			msg.Content = append(msg.Content, core.TextPart{Text: reasoning})
		}
	}
	for _, tc := range choice.Message.ToolCalls {
		msg.Content = append(msg.Content, core.ToolCallPart{
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		})
	}

	var fr string
	if choice.FinishReason != nil {
		fr = *choice.FinishReason
	}

	var usage core.Usage
	if resp.Usage != nil {
		usage = core.Usage{
			PromptTokens:     resp.Usage.PromptTokens,
			CompletionTokens: resp.Usage.CompletionTokens,
			TotalTokens:      resp.Usage.TotalTokens,
		}
	}

	return &core.Response{
		Message:      msg,
		FinishReason: fr,
		Usage:        usage,
		Model:        model,
	}, nil
}
