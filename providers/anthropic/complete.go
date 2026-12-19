package anthropic

import (
	"context"

	"github.com/odysseythink/pantheon/core"
)

// Messages sends a non-streaming messages request to the Anthropic API.
func (c *Client) Messages(ctx context.Context, model string, req *core.Request) (*core.Response, error) {
	messages, err := ToAnthropicMessages(req.Messages)
	if err != nil {
		return nil, err
	}
	anthropicReq := MessagesRequest{
		Model:     model,
		Messages:  messages,
		MaxTokens: 4096,
		Stream:    false,
	}
	if req.MaxTokens != nil {
		anthropicReq.MaxTokens = *req.MaxTokens
	}
	anthropicReq.Temperature = req.Temperature
	anthropicReq.TopP = req.TopP
	anthropicReq.StopSequences = req.StopSequences
	if len(req.Tools) > 0 {
		anthropicReq.Tools = ToAnthropicTools(req.Tools)
		anthropicReq.ToolChoice = ToAnthropicToolChoice(req.ToolChoice)
	}
	if req.SystemPrompt != "" {
		anthropicReq.System = req.SystemPrompt
	}

	applyRequestOptions(&anthropicReq, req.ProviderOptions)

	resp, err := core.HttpClientCall[MessagesResponse](
		ctx,
		"POST",
		c.BaseURL+"/v1/messages",
		nil,
		anthropicReq,
		map[string]string{
			"Content-Type":      "application/json",
			"x-api-key":         c.APIKey,
			"anthropic-version": "2023-06-01",
		},
	)
	if err != nil {
		return nil, err
	}
	return ToCoreResponse(&resp, model)
}

// applyRequestOptions maps request-level provider options onto the Messages body.
// The streaming and the non-streaming path both call it: an option that only
// reaches one call shape silently changes behaviour with the call shape.
//
// Thinking honors the configured type. `disabled` is expressed by leaving
// `thinking` out — the Messages API has no "off" value to send, and the
// effort-governed models reject `type: "disabled"` outright.
func applyRequestOptions(anthropicReq *MessagesRequest, po core.ProviderOptions) {
	if anthropicReq == nil || po == nil {
		return
	}
	opts, ok := po.Get(Name)
	if !ok {
		return
	}
	var ao *ProviderOptions
	switch v := opts.(type) {
	case *ProviderOptions:
		ao = v
	case ProviderOptions:
		ao = &v
	default:
		return
	}
	if ao.Thinking != nil && ao.Thinking.Type == "enabled" {
		anthropicReq.Thinking = &ThinkingConfig{
			Type:         "enabled",
			BudgetTokens: ao.Thinking.BudgetTokens,
		}
	}
	if ao.Thinking != nil && ao.Thinking.Type == "disabled" {
		anthropicReq.Thinking = nil
	}
	if ao.Effort != nil && *ao.Effort != "" {
		anthropicReq.OutputConfig = &OutputConfig{Effort: *ao.Effort}
	}
	if ao.DisableParallelToolUse != nil && *ao.DisableParallelToolUse {
		anthropicReq.ToolChoice = &ToolChoice{Type: "any"} // force serial tool use
	}
}

// ToAnthropicToolChoice converts a core.ToolChoice to Anthropic format.
func ToAnthropicToolChoice(tc core.ToolChoice) *ToolChoice {
	switch tc.Mode {
	case core.ToolChoiceModeAuto:
		return &ToolChoice{Type: "auto"}
	case core.ToolChoiceModeNone:
		return &ToolChoice{Type: "auto"}
	case core.ToolChoiceModeRequired:
		if tc.Name != "" {
			return &ToolChoice{Type: "tool", Name: tc.Name}
		}
		return &ToolChoice{Type: "any"}
	}
	return &ToolChoice{Type: "auto"}
}
