package google

import (
	"testing"

	"github.com/odysseythink/pantheon/core"
)

func TestToGeminiTools_WithProviderOptions(t *testing.T) {
	// Google does not have standard per-tool options, but the function should not panic.
	tools := []core.ToolDefinition{{
		Name:            "test",
		Description:     "test tool",
		Parameters:      nil,
		ProviderOptions: core.ProviderOptions{},
	}}
	out := toGeminiTools(tools)
	if len(out) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(out))
	}
}

func TestToGeminiContentsDropsReasoning(t *testing.T) {
	parts, err := toGeminiParts([]core.ContentParter{
		core.ReasoningPart{Text: "想一下"},
		core.TextPart{Text: "稍等"},
	})
	if err != nil {
		t.Fatalf("toGeminiParts: %v", err)
	}
	if len(parts) != 1 || parts[0].Text != "稍等" {
		t.Fatalf("reasoning must be dropped, got %+v", parts)
	}
}
