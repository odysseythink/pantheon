package modelcatalog

import "testing"

// 夹具形状对齐 kimi coding-plan /models 实测（kimi-code 桌面端
// parseModelReasoning 同款语义）。
func TestParseReasoningMeta(t *testing.T) {
	cases := []struct {
		name          string
		entry         map[string]any
		wantReasoning bool
		wantAlways    bool
		wantEfforts   []string
		wantDefault   string
	}{
		{
			name: "coding plan 现行形状：only + valid + default",
			entry: map[string]any{
				"reasoning": map[string]any{
					"type":   "only",
					"effort": map[string]any{"valid": []any{"low", "high", "max"}, "default": "max"},
				},
			},
			wantReasoning: true, wantAlways: true,
			wantEfforts: []string{"low", "high", "max"}, wantDefault: "max",
		},
		{
			name: "both + effort 列表，无 default",
			entry: map[string]any{
				"reasoning": map[string]any{
					"type":   "both",
					"effort": map[string]any{"valid": []any{"low", "medium", "high"}},
				},
			},
			wantReasoning: true,
			wantEfforts:   []string{"low", "medium", "high"},
		},
		{
			name: "default 不在 valid 里 → 丢弃 default，保留 efforts",
			entry: map[string]any{
				"reasoning": map[string]any{
					"type":   "both",
					"effort": map[string]any{"valid": []any{"low", "high"}, "default": "ultra"},
				},
			},
			wantReasoning: true,
			wantEfforts:   []string{"low", "high"},
		},
		{
			name: "none → 不可推理",
			entry: map[string]any{
				"reasoning": map[string]any{"type": "none"},
			},
		},
		{
			name: "旧形状 think_efforts",
			entry: map[string]any{
				"think_efforts": map[string]any{
					"support":        true,
					"valid_efforts":  []any{"low", "high"},
					"default_effort": "high",
				},
			},
			wantReasoning: true,
			wantEfforts:   []string{"low", "high"}, wantDefault: "high",
		},
		{
			name: "旧形状 support=false → 不支持",
			entry: map[string]any{
				"think_efforts": map[string]any{"support": false, "valid_efforts": []any{"low"}},
			},
		},
		{
			name:  "无 reasoning 字段 → 不支持",
			entry: map[string]any{"id": "k2"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reasoning, cfg, always := ParseReasoningMeta(c.entry)
			if reasoning != c.wantReasoning {
				t.Fatalf("reasoning = %v, want %v", reasoning, c.wantReasoning)
			}
			if always != c.wantAlways {
				t.Fatalf("alwaysThinking = %v, want %v", always, c.wantAlways)
			}
			if len(cfg.Efforts) != len(c.wantEfforts) {
				t.Fatalf("efforts = %v, want %v", cfg.Efforts, c.wantEfforts)
			}
			for i, v := range c.wantEfforts {
				if cfg.Efforts[i] != v {
					t.Fatalf("efforts = %v, want %v", cfg.Efforts, c.wantEfforts)
				}
			}
			if cfg.DefaultEffort != c.wantDefault {
				t.Fatalf("default = %q, want %q", cfg.DefaultEffort, c.wantDefault)
			}
		})
	}
}
