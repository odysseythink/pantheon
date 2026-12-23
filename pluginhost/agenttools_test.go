package pluginhost

import (
	"context"
	"strings"
	"testing"
	"time"
)

func manifestWithTools(t *testing.T) *Manifest {
	t.Helper()
	raw := `{
		"id": "acme/flash",
		"contributes": {
			"tools": [
				{"name": "deal", "description": "%key.deal%", "input": "dealSchema", "timeoutSeconds": 2},
				{"name": "panelOnly", "panel": "./panel.js"}
			]
		}
	}`
	m, ok := ParseManifest([]byte(raw))
	if !ok {
		t.Fatal("parse")
	}
	return m
}

func TestToolDeclarationsFiltersPanelTools(t *testing.T) {
	decls := ToolDeclarations(manifestWithTools(t))
	if len(decls) != 1 {
		t.Fatalf("decls = %+v", decls)
	}
	if decls[0].Name != "deal" || decls[0].Input != "dealSchema" || decls[0].TimeoutSeconds != 2 {
		t.Fatalf("decl = %+v", decls[0])
	}
}

func TestAgentToolInfoShapeAndLocalization(t *testing.T) {
	m := manifestWithTools(t)
	m.Strings = map[string]map[string]string{"en": {"key.deal": "Deal a card"}}
	decls := ToolDeclarations(m)
	cfg := AgentToolConfig{PluginID: "acme/flash", Tool: decls[0], Strings: m.Strings}
	tool, err := NewAgentTool(cfg)
	if err != nil {
		t.Fatalf("NewAgentTool: %v", err)
	}
	info, err := tool.Info(context.Background())
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.Name != "acme__flash__deal" {
		t.Fatalf("name = %q", info.Name)
	}
	if info.Desc != "Deal a card" {
		t.Fatalf("desc = %q (want localized)", info.Desc)
	}
	// input 是引用 id（非 JSON）：软失败为无参（对齐源码 ToolSchemas 未命中）。
	if info.ParamsOneOf != nil {
		t.Fatal("reference-id input must yield no params")
	}
}

func TestAgentToolInfoFromInputSchema(t *testing.T) {
	decl := ToolDeclaration{
		Name:        "deal",
		Description: "d",
		Input:       `{"type":"object","properties":{"deck":{"type":"string"}},"required":["deck"]}`,
	}
	tool, err := NewAgentTool(AgentToolConfig{PluginID: "acme/flash", Tool: decl})
	if err != nil {
		t.Fatalf("NewAgentTool: %v", err)
	}
	info, err := tool.Info(context.Background())
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.Name != "acme__flash__deal" {
		t.Fatalf("name = %q", info.Name)
	}
	if info.ParamsOneOf == nil {
		t.Fatal("params schema missing")
	}
	params, err := info.ParamsOneOf.ToJSONSchema()
	if err != nil {
		t.Fatalf("ToJSONSchema: %v", err)
	}
	if params.Type != "object" {
		t.Fatalf("type = %q", params.Type)
	}
}

func TestAgentToolInvokeAndTruncate(t *testing.T) {
	host := newTestHost(t, "ok", nil)
	_ = host.Activate(testDescriptor(), HostActivationTimeout)
	decl := ToolDeclaration{Name: "deal", Description: "d", Input: `{"type":"object"}`}
	tool, err := NewAgentTool(AgentToolConfig{Host: host, Descriptor: testDescriptor(), PluginID: "acme/flash", Tool: decl})
	if err != nil {
		t.Fatalf("NewAgentTool: %v", err)
	}
	out, err := tool.InvokableRun(context.Background(), `{"deck":"a"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, `"kind":"tool"`) {
		t.Fatalf("out = %q", out)
	}
	// 无效参数 JSON 原样报错。
	if _, err := tool.InvokableRun(context.Background(), `{`); err == nil {
		t.Fatal("invalid args must error")
	}
}

func TestAgentToolTruncatesLargeResult(t *testing.T) {
	host := newTestHost(t, "huge", nil)
	_ = host.Activate(testDescriptor(), HostActivationTimeout)
	decl := ToolDeclaration{Name: "deal", Description: "d"}
	tool, err := NewAgentTool(AgentToolConfig{Host: host, Descriptor: testDescriptor(), PluginID: "acme/flash", Tool: decl})
	if err != nil {
		t.Fatalf("NewAgentTool: %v", err)
	}
	out, err := tool.InvokableRun(context.Background(), "")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(out) <= 100_000 {
		t.Fatalf("out must be truncated: %d", len(out))
	}
	if !strings.HasSuffix(out, "(truncated)") {
		t.Fatalf("suffix = %q", out[len(out)-40:])
	}
}

func TestAgentToolNilHostErrors(t *testing.T) {
	tool, err := NewAgentTool(AgentToolConfig{PluginID: "acme/flash", Tool: ToolDeclaration{Name: "x"}})
	if err != nil {
		t.Fatalf("construct: %v", err)
	}
	// nil Host 在执行时报错（仅取 Info 的调用方可不带 Host）。
	if _, err := tool.InvokableRun(context.Background(), "{}"); err == nil {
		t.Fatal("nil host must error on run")
	}
}

// helper "huge" 模式：见 host_test.go runHelper 的 "huge" 分支（大 result 走
// 截断路径）。

// Deferred-minor 1：timeoutSeconds 生效（短超时按声明而非 60s 默认）。
func TestAgentToolTimeoutFromDeclaration(t *testing.T) {
	host := newTestHost(t, "hang", nil)
	_ = host.Activate(testDescriptor(), HostActivationTimeout)
	decl := ToolDeclaration{Name: "deal", Description: "d", TimeoutSeconds: 1}
	tool, err := NewAgentTool(AgentToolConfig{Host: host, Descriptor: testDescriptor(), PluginID: "acme/flash", Tool: decl})
	if err != nil {
		t.Fatalf("NewAgentTool: %v", err)
	}
	start := time.Now()
	_, err = tool.InvokableRun(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "timed out after 1 seconds") {
		t.Fatalf("err = %v, want 1s timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout did not honor declaration: %v", elapsed)
	}
}

// Deferred-minor 2：无 name 的工具条目在收集期宽松跳过（对齐源码
// pluginAgentToolDefinition 的 name=="" 分支），不延迟到 NewAgentTool 报错。
func TestToolDeclarationsSkipsNameless(t *testing.T) {
	raw := `{"id":"acme/flash","contributes":{"tools":[{"description":"no name"},{"name":"real"}]}}`
	m, ok := ParseManifest([]byte(raw))
	if !ok {
		t.Fatal("parse")
	}
	decls := ToolDeclarations(m)
	if len(decls) != 1 || decls[0].Name != "real" {
		t.Fatalf("decls = %+v", decls)
	}
}
