package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/odysseythink/pantheon/core"
)

func TestApplyRequestOptions(t *testing.T) {
	effort := func(e Effort) *Effort { return &e }
	flag := func(b bool) *bool { return &b }

	tests := []struct {
		name    string
		opts    ProviderOptions
		byValue bool
		want    map[string]any
	}{
		{
			name: "thinking enabled keeps the budget",
			opts: ProviderOptions{Thinking: &ThinkingConfig{Type: "enabled", BudgetTokens: 4096}},
			want: map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": 4096}},
		},
		{
			name: "thinking disabled leaves the field out — the API has no off value to send",
			opts: ProviderOptions{Thinking: &ThinkingConfig{Type: "disabled"}},
			want: map[string]any{},
		},
		{
			name: "effort reaches output_config.effort",
			opts: ProviderOptions{Effort: effort(EffortLow)},
			want: map[string]any{"output_config": map[string]any{"effort": "low"}},
		},
		{
			name: "effort and a thinking budget are independent knobs",
			opts: ProviderOptions{Thinking: &ThinkingConfig{Type: "enabled", BudgetTokens: 2048}, Effort: effort(EffortHigh)},
			want: map[string]any{
				"thinking":      map[string]any{"type": "enabled", "budget_tokens": 2048},
				"output_config": map[string]any{"effort": "high"},
			},
		},
		{
			name:    "options stored by value are honoured too",
			opts:    ProviderOptions{Effort: effort(EffortMax)},
			byValue: true,
			want:    map[string]any{"output_config": map[string]any{"effort": "max"}},
		},
		{
			name: "serial tool use stays a tool_choice concern",
			opts: ProviderOptions{DisableParallelToolUse: flag(true)},
			want: map[string]any{"tool_choice": map[string]any{"type": "any"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := MessagesRequest{Model: "claude-x", MaxTokens: 1024}
			po := core.ProviderOptions{}
			if tc.byValue {
				po.Set(Name, tc.opts)
			} else {
				po.Set(Name, &tc.opts)
			}
			applyRequestOptions(&req, po)

			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			for key := range body {
				if key != "model" && key != "max_tokens" && key != "messages" {
					if _, expected := tc.want[key]; !expected {
						t.Errorf("unexpected %q in body: %s", key, raw)
					}
				}
			}
			for key, want := range tc.want {
				got, ok := body[key]
				if !ok {
					t.Fatalf("missing %q in body: %s", key, raw)
				}
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(want)
				if string(gotJSON) != string(wantJSON) {
					t.Errorf("%s = %s, want %s", key, gotJSON, wantJSON)
				}
			}
		})
	}
}

type foreignOptions struct{}

func (foreignOptions) ProviderName() string { return "foreign" }

func TestApplyRequestOptionsIgnoresForeignEntries(t *testing.T) {
	req := MessagesRequest{Model: "claude-x", MaxTokens: 1024}
	po := core.ProviderOptions{}
	po.Set("openaicompat", foreignOptions{})
	po.Set(Name, foreignOptions{})
	applyRequestOptions(&req, po)
	if req.Thinking != nil || req.OutputConfig != nil || req.ToolChoice != nil {
		t.Fatalf("foreign or malformed options must not touch the body")
	}
	applyRequestOptions(&req, nil)
	applyRequestOptions(nil, po)
}
