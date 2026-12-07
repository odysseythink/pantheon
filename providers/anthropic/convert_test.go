package anthropic

import (
	"testing"

	"github.com/odysseythink/pantheon/core"
)

func TestToAnthropicTools_WithProviderOptions(t *testing.T) {
	tools := []core.ToolDefinition{{
		Name:        "test",
		Description: "test tool",
		Parameters:  nil,
		ProviderOptions: core.ProviderOptions{
			"anthropic": &ProviderCacheControlOptions{
				CacheControl: CacheControl{Type: "ephemeral"},
			},
		},
	}}
	out := ToAnthropicTools(tools)
	if len(out) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(out))
	}
	toolMap, ok := out[0].(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", out[0])
	}
	cc, ok := toolMap["cache_control"]
	if !ok {
		t.Fatalf("expected cache_control in tool")
	}
	ccMap, ok := cc.(map[string]any)
	if !ok {
		t.Fatalf("expected cache_control to be map, got %T", cc)
	}
	if ccMap["type"] != "ephemeral" {
		t.Errorf("cache_control.type = %v, want ephemeral", ccMap["type"])
	}
}

func TestToAnthropicMessagesDropsReasoning(t *testing.T) {
	msgs, err := ToAnthropicMessages([]core.Message{{
		Role: core.MESSAGE_ROLE_ASSISTANT,
		Content: []core.ContentParter{
			core.ReasoningPart{Text: "想一下"},
			core.TextPart{Text: "稍等"},
		},
	}})
	if err != nil {
		t.Fatalf("ToAnthropicMessages: %v", err)
	}
	if len(msgs) != 1 || len(msgs[0].Content) != 1 || msgs[0].Content[0].Text != "稍等" {
		t.Fatalf("reasoning must be dropped, got %+v", msgs)
	}
}

// TestToolResultCarriesImage 锁住 tool_result 的图片：面板/浏览器截图以
// image 块随工具结果一起下发（Anthropic 原生允许），而不是被压成一行文本。
func TestToolResultCarriesImage(t *testing.T) {
	msgs, err := ToAnthropicMessages([]core.Message{{
		Role: core.MESSAGE_ROLE_TOOL,
		Content: []core.ContentParter{core.ToolResultPart{
			ToolCallID: "call-1",
			Name:       "panel_screenshot",
			Content: []core.ContentParter{
				core.TextPart{Text: `{"panel":"main","width":320}`},
				core.ImagePart{Data: []byte("png-bytes"), MIMEType: "image/png"},
			},
		}},
	}})
	if err != nil {
		t.Fatalf("ToAnthropicMessages: %v", err)
	}
	if len(msgs) != 1 || len(msgs[0].Content) != 1 {
		t.Fatalf("messages = %+v", msgs)
	}
	result := msgs[0].Content[0]
	if result.Type != "tool_result" {
		t.Fatalf("content type = %q, want tool_result", result.Type)
	}
	blocks, ok := result.Content.([]Content)
	if !ok {
		t.Fatalf("tool_result content = %T, want []Content", result.Content)
	}
	if len(blocks) != 2 || blocks[0].Type != "text" || blocks[1].Type != "image" {
		t.Fatalf("blocks = %+v, want text then image", blocks)
	}
	if blocks[1].Source == nil || blocks[1].Source.MediaType != "image/png" || blocks[1].Source.Data == "" {
		t.Fatalf("image block = %+v, want base64 png source", blocks[1])
	}
}

// 只有 URL 的图片发不出去（Anthropic 不收外链）：降级成一行说明，
// 不能静默丢空。
func TestToolResultImageURLOnlyDegrades(t *testing.T) {
	blocks := toolResultContent([]core.ContentParter{
		core.ImagePart{URL: "https://example.com/a.png", MIMEType: "image/png"},
	})
	if len(blocks) != 1 || blocks[0].Type != "text" || blocks[0].Text == "" {
		t.Fatalf("blocks = %+v, want one explanatory text block", blocks)
	}
}
