package pluginhost

// agenttools.go — agent 侧插件工具（`publisher__name__tool`）到 harness
// tool.InvokableTool 的适配半边。命名与清单半边在 manifest.go；执行走
// project 作用域宿主调用（kind "tool"，对齐 Node plugin-services.ts
// entryTools / agentToolName）。
//
// odygame 侧的 core.ToolDefinition 桥（plugin_agent_tools.go）属 backend，
// 不入本包；此处直接产出 harness 工具面。
//
// 有意缓做的事，接线时别丢（与 odygame 同）：
//   - 输入/输出的 JSON-Schema 校验：等引入校验库后补上（Node 在 daemon 侧
//     用 TypeBox Errors 校验，坏输入 400、坏输出 502）。
//   - 结果的脱敏（Node #redacting）与 structuredContent 全量通道。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/eino-contrib/jsonschema"

	"github.com/odysseythink/pantheon/harness/components/tool"
	"github.com/odysseythink/pantheon/harness/schema"
)

// ToolDeclaration 是清单 contributes.tools 一条的 Go 视图。
type ToolDeclaration struct {
	Name           string `json:"name"`
	Description    string `json:"description"`
	Input          string `json:"input"`
	Panel          string `json:"panel"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
}

// ToolDeclarations 取清单的 native 工具声明；panel 非空的剔除——panel 工具
// 由页面侧跑，不进 agent 的本地工具集（对齐源码 pluginAgentToolDefinitions）。
func ToolDeclarations(m *Manifest) []ToolDeclaration {
	var out []ToolDeclaration
	for _, item := range m.List("tools") {
		obj, ok := item.(map[string]any)
		if !ok || stringOf(obj["name"]) == "" || stringOf(obj["panel"]) != "" {
			continue // 无 name 宽松跳过（对齐源码 pluginAgentToolDefinition）
		}
		out = append(out, ToolDeclaration{
			Name:           stringOf(obj["name"]),
			Description:    stringOf(obj["description"]),
			Input:          stringOf(obj["input"]),
			Panel:          "",
			TimeoutSeconds: intValue(obj["timeoutSeconds"]),
		})
	}
	return out
}

// timeout 是清单声明的工具超时（timeoutSeconds），缺省 60s（宿主调用默认）。
func (d ToolDeclaration) timeout() time.Duration {
	if d.TimeoutSeconds > 0 {
		return time.Duration(d.TimeoutSeconds) * time.Second
	}
	return time.Duration(HostCallTimeoutMs) * time.Millisecond
}

// AgentToolConfig 装配一个 agent 侧插件工具。Host 只在执行时必需（仅取
// Info 的调用方可不带 Host，InvokableRun 会报错）。Strings 是清单 locale
// 表（描述本地化）。
type AgentToolConfig struct {
	Host       *Host
	Descriptor Descriptor
	PluginID   string
	Tool       ToolDeclaration
	Strings    map[string]map[string]string
}

type agentTool struct {
	name        string
	description string
	input       string
	cfg         AgentToolConfig
}

// NewAgentTool 把一个插件工具声明包成 harness 可执行工具。
func NewAgentTool(cfg AgentToolConfig) (tool.InvokableTool, error) {
	if cfg.Tool.Name == "" {
		return nil, fmt.Errorf("pluginhost: tool declaration has no name")
	}
	var stringsTable map[string]map[string]string
	if cfg.Strings != nil {
		stringsTable = cfg.Strings
	} else {
		stringsTable = map[string]map[string]string{}
	}
	// 描述本地化对齐源码 pluginAgentToolDefinition 的 localizePluginString。
	description := cfg.Tool.Description
	if match := localizedKeyPattern.FindStringSubmatch(description); match != nil {
		key := match[1]
		if table, ok := stringsTable["en"]; ok {
			if text, present := table[key]; present {
				description = text
			}
		}
	}
	return &agentTool{
		name:        AgentToolName(cfg.PluginID, cfg.Tool.Name),
		description: description,
		input:       cfg.Tool.Input,
		cfg:         cfg,
	}, nil
}

func (t *agentTool) Info(ctx context.Context) (*schema.ToolInfo, error) {
	info := &schema.ToolInfo{Name: t.name, Desc: t.description}
	if t.input == "" {
		return info, nil
	}
	// input 允许是 schema 引用 id（清单原样；解析由 index 侧预编译后替换），
	// 不是 JSON 对象时按「无参数」软失败——对齐源码 pluginAgentToolDefinition
	// 的 ToolSchemas 未命中分支。
	var params jsonschema.Schema
	if err := json.Unmarshal([]byte(t.input), &params); err != nil || params.Type == "" {
		return info, nil
	}
	info.ParamsOneOf = schema.NewParamsOneOfByJSONSchema(&params)
	return info, nil
}

// InvokableRun 执行：参数 JSON 解析（空串→nil input）→ project 作用域宿主
// 调用（kind "tool"）→ 结果收成模型可读文本：紧凑 JSON；超过 100_000 字符
// 截尾（对齐 Node 的模型面截断，全量结果走 structuredContent——Go 侧该
// 通道后续接）。
func (t *agentTool) InvokableRun(ctx context.Context, argumentsInJSON string, opts ...tool.Option) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if t.cfg.Host == nil {
		return "", fmt.Errorf("pluginhost: host is required for tool %s", t.cfg.Tool.Name)
	}
	var input any
	if trimmed := strings.TrimSpace(argumentsInJSON); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &input); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
	}
	result, err := t.cfg.Host.Invoke(t.cfg.PluginID, "tool", t.cfg.Tool.Name, input, nil, t.cfg.Tool.timeout(), nil)
	if err != nil {
		return "", err
	}
	const toolTextMaxChars = 100_000
	text := strings.TrimSpace(string(result))
	if len(text) > toolTextMaxChars {
		text = text[:toolTextMaxChars] + "\n…(truncated)"
	}
	return text, nil
}
