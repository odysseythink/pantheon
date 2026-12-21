package modelcatalog

import "strings"

// reasoning_meta.go — 厂商 /models 条目里思考元数据的归一化解析。
//
// 真实形状来自 Kimi（智谱等 follow 同款协议）：每个模型条目可以带
//
//	reasoning: {type: "only"|"both"|"none", effort: {valid: [...], default: "..."}}
//	think_efforts: {support: true, valid_efforts: [...], default_effort: "..."}
//
// 前者是 coding-plan 网关现行形状，后者是开放平台旧形状（仅 support=true
// 时有效）。两者都解析，`reasoning` 优先。解析只存声明值：default 不在
// valid 里就丢弃，不造中位兜底——中位兜底是消费方语义。
//
// ParseReasoningMeta 返回 reasoning（是否可推理）、alwaysThinking（思考
// 不可关，type=only）和归一化的 ReasoningConfig（Efforts/DefaultEffort）。
func ParseReasoningMeta(entry map[string]any) (reasoning bool, cfg ReasoningConfig, alwaysThinking bool) {
	if raw, ok := entry["reasoning"].(map[string]any); ok {
		switch raw["type"] {
		case "only":
			reasoning, alwaysThinking = true, true
		case "both":
			reasoning = true
		case "none":
			return false, cfg, false
		}
		effort, ok := raw["effort"].(map[string]any)
		if ok {
			cfg.Efforts = parseStringSlice(effort["valid"])
			if d, ok := effort["default"].(string); ok && inList(cfg.Efforts, d) {
				cfg.DefaultEffort = strings.TrimSpace(d)
			}
		}
		// 与 kimi 桌面端对齐：only/both 都算可推理（both 不带 effort 列表
		// 时只剩开关语义，由 ToggleOnly/消费方表达）；none 明确不可推理。
		return reasoning, cfg, alwaysThinking
	}
	// 旧形状 think_efforts：support=false 或缺省都视为不支持档位。
	if raw, ok := entry["think_efforts"].(map[string]any); ok {
		if support, _ := raw["support"].(bool); !support {
			return false, cfg, false
		}
		cfg.Efforts = parseStringSlice(raw["valid_efforts"])
		if d, ok := raw["default_effort"].(string); ok && inList(cfg.Efforts, d) {
			cfg.DefaultEffort = strings.TrimSpace(d)
		}
		if len(cfg.Efforts) > 0 {
			return true, cfg, false
		}
		return false, cfg, false
	}
	return false, cfg, false
}

func parseStringSlice(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, v := range arr {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func inList(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
