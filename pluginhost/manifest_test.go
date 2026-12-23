package pluginhost

import (
	"encoding/json"
	"testing"
)

// 机制级表驱动（判据取自 odygame plugins_test.go / plugins_sources_test.go 的
// 事实；搬移时行为逐字保留）。

func TestPluginIDAndVersions(t *testing.T) {
	ids := map[string]bool{
		"acme/flash":       true,
		"a1/b2":            true,
		"personal/secret":  true, // isPluginId 只查形状；保留 publisher 由索引层拒
		"ACME/flash":       false,
		"acme":             false,
		"/flash":           false,
		"acme/":            false,
		"":                 false,
		"acme/flash extra": false,
	}
	for id, want := range ids {
		if got := IsPluginID(id); got != want {
			t.Fatalf("IsPluginID(%q) = %v, want %v", id, got, want)
		}
	}
	// 长度上限：129 字符封顶。
	long := "acme/" + string(make([]byte, 130))
	if IsPluginID(long) {
		t.Fatal("overlong id must be rejected")
	}

	versions := map[string]bool{
		"1.2.3": true, "1.2.3-beta.1": true, "1.2.3+build": true,
		"1.2": false, "v1.2.3": false, "": false,
	}
	for v, want := range versions {
		if got := IsVersion(v); got != want {
			t.Fatalf("IsVersion(%q) = %v, want %v", v, got, want)
		}
	}

	// semver 比较：数字段按数值、prerelease 低于正式版、数字段小于字符串段。
	cases := []struct {
		candidate, current string
		want               bool
	}{
		{"1.10.0", "1.9.9", true},
		{"1.2.4", "1.2.3", true},
		{"2.0.0", "1.9.9", true},
		{"1.2.3", "1.2.3", false},
		{"1.2.2", "1.2.3", false},
		{"1.2.3", "1.2.3-beta.1", true}, // 正式版 > prerelease
		{"1.2.3-beta.1", "1.2.3", false},
		{"1.2.3-beta.2", "1.2.3-beta.1", true},
		{"1.2.3-beta.10", "1.2.3-beta.9", true}, // 数值比较
		{"1.2.3-beta", "1.2.3-beta.1", false},   // 段少者旧
		{"1.2.3-1", "1.2.3-alpha", false},       // 数字段优先级低于字符串段
	}
	for _, c := range cases {
		if got := IsNewerVersion(c.candidate, c.current); got != c.want {
			t.Fatalf("IsNewerVersion(%q, %q) = %v, want %v", c.candidate, c.current, got, c.want)
		}
	}
}

func TestAgentToolNameRoundTrip(t *testing.T) {
	if got := AgentToolName("acme/flash", "deal"); got != "acme__flash__deal" {
		t.Fatalf("AgentToolName = %q", got)
	}
	pluginID, tool, ok := SplitAgentToolName("acme__flash__deal")
	if !ok || pluginID != "acme/flash" || tool != "deal" {
		t.Fatalf("SplitAgentToolName = %q %q %v", pluginID, tool, ok)
	}
	for _, bad := range []string{"builtin__thing", "a__b", "__x__y", "acme/flash", ""} {
		if _, _, ok := SplitAgentToolName(bad); ok {
			t.Fatalf("SplitAgentToolName(%q) must not parse", bad)
		}
	}
}

const fixtureManifestJSON = `{
	"id": "acme/flash",
	"version": "1.2.3",
	"displayName": "%key.title%",
	"description": "plain desc",
	"icon": {"type": "asset", "path": "./icon.png"},
	"entrypoints": {"native": "./main.js"},
	"configuration": {"endpoint": {"type": "string"}},
	"capabilities": {
		"native": true,
		"project.files": 3,
		"network": ["api.example.com"],
		"processes": ["make"],
		"sessions": true
	},
	"projectFiles": ["./a.txt", 42, "./b.txt"],
	"engines": {"ohmygame-api": "^2.0.0"},
	"contributes": {
		"tools": [
			{"name": "deal", "description": "%key.deal%", "input": "dealSchema"},
			{"name": "panelOnly", "panel": "./panel.js"}
		],
		"commands": [{"title": "%key.cmd%"}],
		"hooks": ["turn.completed", "not.a.hook"]
	}
}`

func TestParseManifestFields(t *testing.T) {
	m, ok := ParseManifest(json.RawMessage(fixtureManifestJSON))
	if !ok {
		t.Fatal("ParseManifest failed")
	}
	if m.ID() != "acme/flash" || m.Version() != "1.2.3" {
		t.Fatalf("id/version = %q %q", m.ID(), m.Version())
	}
	if m.IconPath() != "./icon.png" {
		t.Fatalf("iconPath = %q", m.IconPath())
	}
	if m.EnginesAPI() != "^2.0.0" {
		t.Fatalf("enginesAPI = %q", m.EnginesAPI())
	}
	if got := m.ProjectFiles(); len(got) != 2 || got[0] != "./a.txt" || got[1] != "./b.txt" {
		t.Fatalf("projectFiles = %v", got)
	}
	tools := m.List("tools")
	if len(tools) != 2 {
		t.Fatalf("tools = %v", tools)
	}

	grants := m.CapabilityGrants()
	want := []string{"native", "network:api.example.com", "process:make", "project.files:3", "sessions"}
	if len(grants) != len(want) {
		t.Fatalf("capabilityGrants = %v", grants)
	}
	for i := range want {
		if grants[i] != want[i] {
			t.Fatalf("capabilityGrants[%d] = %q, want %q (%v)", i, grants[i], want[i], grants)
		}
	}

	hooks := m.Hooks()
	if len(hooks) != 1 || hooks[0] != "turn.completed" {
		t.Fatalf("hooks = %v", hooks)
	}

	// Localize：%key% 查 locale 表再查 en，未命中回原文（Strings 由调用方灌入）。
	m.Strings = map[string]map[string]string{
		"zh": {"key.title": "闪卡"},
		"en": {"key.title": "Flash", "key.deal": "Deal a card", "key.cmd": "Command"},
	}
	if got := m.Localize("%key.title%", "zh"); got != "闪卡" {
		t.Fatalf("localize zh = %q", got)
	}
	if got := m.Localize("%key.deal%", "zh"); got != "Deal a card" {
		t.Fatalf("localize en fallback = %q", got)
	}
	if got := m.Localize("%key.missing%", "zh"); got != "%key.missing%" {
		t.Fatalf("localize miss = %q", got)
	}
	if got := m.Localize("plain desc", "zh"); got != "plain desc" {
		t.Fatalf("non-key passthrough = %q", got)
	}
}

func TestParseManifestRejectsGarbage(t *testing.T) {
	if _, ok := ParseManifest(json.RawMessage(`not json`)); ok {
		t.Fatal("garbage must not parse")
	}
	if _, ok := ParseManifest(json.RawMessage(`null`)); ok {
		t.Fatal("null must not parse")
	}
}
