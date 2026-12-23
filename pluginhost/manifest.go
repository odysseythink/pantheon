// Package pluginhost 承载插件宿主机制（自 odyBox backend/internal/odygame
// 下沉，Mentorion 设计 §2）：plugin.json 清单解析、extension-host NDJSON
// 协议、`publisher__name__tool` 工具注入、grants/审批、QuickJS 沙箱与 UI
// surface 桥接。odygame 改引用是后续任务；wire 协议与磁盘格式在本包逐字
// 保持，见 host.go 与 grants.go 的来源注释。
package pluginhost

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// 插件清单（plugin manifest）与共享辅助：对齐 Node src/shared/plugin-manifest.ts
// 与 src/shared/plugins.ts 中的纯函数部分。清单本体保持 raw JSON——Go 端不做
// typebox 级别的全量 schema 校验（那是安装器/校验器的职责），只在索引时做
// 结构性检查；wire 输出按 Node 的 StorePlugin 形状装配。

const (
	// 与 Node PLUGIN_HOST_API_VERSION 一致：index.json 记录它，换版本即重建。
	PluginHostAPIVersion = "2.37.0"
	// 插件清单在包内的路径。
	PluginManifestPath = ".ohmygame-plugin/plugin.json"

	pluginArchiveMaxBytes   = 50 * 1024 * 1024
	pluginArchiveMaxEntries = 5000
	pluginToolSchemaMax     = 32 * 1024
	pluginSkillContentMax   = 512 * 1024
	pluginScreenshotMax     = 1024 * 1024
	pluginIconMaxBytes      = 1024 * 1024
	pluginIconMaxDimension  = 2048
	pluginMediaAdapterMax   = 512 * 1024

	pluginIDMaxLen = 129

	PersonalPublisher   = "personal"
	OhmygamePublisher   = "ohmygame"
	ProjectPublisher    = "project"
	ohmygameGitHubOwner = "WhiteTowerAI"
)

var (
	pluginIDPattern     = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*/[a-z0-9]+(?:-[a-z0-9]+)*$`)
	semverPattern       = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
	localizedKeyPattern = regexp.MustCompile(`^%([A-Za-z0-9_.-]+)%$`)
)

// ReservedPublishers 只有应用与 Plugin Builder 能给出。
var ReservedPublishers = map[string]bool{OhmygamePublisher: true, PersonalPublisher: true, ProjectPublisher: true}

// IsPluginID 对齐 Node isPluginId：`publisher/name`。
func IsPluginID(id string) bool {
	return len(id) <= pluginIDMaxLen && pluginIDPattern.MatchString(id)
}

// IsVersion 对齐 Node isPluginVersion（semver）。
func IsVersion(value string) bool {
	return len(value) <= 256 && semverPattern.MatchString(value)
}

// pluginVersionParsed 拆 semver：core 三段 + prerelease 点分段。
func pluginVersionParsed(value string) ([3]int, []string, bool) {
	match := semverPattern.FindStringSubmatch(value)
	if match == nil {
		return [3]int{}, nil, false
	}
	var core [3]int
	for i := 0; i < 3; i++ {
		fmt.Sscanf(match[i+1], "%d", &core[i])
	}
	if match[4] == "" {
		return core, nil, true
	}
	return core, strings.Split(match[4], "."), true
}

// IsNewerVersion 对齐 Node isNewerPluginVersion：semver 比较，prerelease
// 优先级低于正式版，数字段按数值比、其余按字典序。
func IsNewerVersion(candidate, current string) bool {
	leftCore, leftPre, leftOK := pluginVersionParsed(candidate)
	rightCore, rightPre, rightOK := pluginVersionParsed(current)
	if !leftOK || !rightOK {
		return false
	}
	for i := 0; i < 3; i++ {
		if leftCore[i] != rightCore[i] {
			return leftCore[i] > rightCore[i]
		}
	}
	if len(leftPre) == 0 || len(rightPre) == 0 {
		return len(leftPre) == 0 && len(rightPre) > 0
	}
	length := len(leftPre)
	if len(rightPre) > length {
		length = len(rightPre)
	}
	for i := 0; i < length; i++ {
		if i >= len(leftPre) {
			return false // 左边段少：旧
		}
		if i >= len(rightPre) {
			return true // 右边段少：候选新
		}
		a, b := leftPre[i], rightPre[i]
		if a == b {
			continue
		}
		aNum, aIsNum := parseUintString(a)
		bNum, bIsNum := parseUintString(b)
		if aIsNum && bIsNum {
			return aNum > bNum
		}
		if aIsNum != bIsNum {
			return bIsNum // 数字段小于字符串段
		}
		return a > b
	}
	return false
}

func parseUintString(value string) (int, bool) {
	if value == "" {
		return 0, false
	}
	n := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}

// IsOfficialRepository 对齐 Node isOfficialRepository。
func IsOfficialRepository(repository string) bool {
	prefix := ohmygameGitHubOwner + "/"
	return len(repository) > len(prefix) && strings.EqualFold(repository[:len(prefix)], prefix)
}

// AgentToolName 对齐 Node agentToolName：`publisher__name__tool`。
func AgentToolName(pluginID, tool string) string {
	parts := strings.SplitN(pluginID, "/", 2)
	if len(parts) != 2 {
		return tool
	}
	return parts[0] + "__" + parts[1] + "__" + tool
}

// SplitAgentToolName 是 AgentToolName 的逆运算；名字不像插件工具时 ok=false
// （调用方回落到内置工具的报错）。
func SplitAgentToolName(name string) (pluginID, tool string, ok bool) {
	parts := strings.Split(name, "__")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[0] + "/" + parts[1], parts[2], true
}

// Manifest 是包清单的 raw 视图：字段访问用小写 JSON 键直接读。Strings 是
// `./locales/<locale>.json` 表（调用方/索引层灌入；odygame 的 pluginIndexEntry
// 半边不入本包）。
type Manifest struct {
	raw json.RawMessage
	// obj 是解出的映射（懒解，load 一次性填）。
	obj map[string]any
	// Strings[locale][key] 供 Localize 用。
	Strings map[string]map[string]string
}

func ParseManifest(raw json.RawMessage) (*Manifest, bool) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, false
	}
	return &Manifest{raw: raw, obj: obj}, true
}

func (m *Manifest) ID() string      { s, _ := m.obj["id"].(string); return s }
func (m *Manifest) Version() string { s, _ := m.obj["version"].(string); return s }
func (m *Manifest) DisplayName() string {
	s, _ := m.obj["displayName"].(string)
	return s
}
func (m *Manifest) Description() string {
	s, _ := m.obj["description"].(string)
	return s
}
func (m *Manifest) LongDescription() string {
	s, _ := m.obj["longDescription"].(string)
	return s
}

// IconPath 读清单的 icon：v2 是相对路径字符串，早期形状是 {path}。
func (m *Manifest) IconPath() string {
	switch icon := m.obj["icon"].(type) {
	case string:
		return icon
	case map[string]any:
		s, _ := icon["path"].(string)
		return s
	}
	return ""
}
func (m *Manifest) Contributes() map[string]any {
	c, _ := m.obj["contributes"].(map[string]any)
	return c
}

// ProjectFiles 读清单顶层的 projectFiles（1-20 个相对路径）。
func (m *Manifest) ProjectFiles() []string {
	items, _ := m.obj["projectFiles"].([]any)
	var out []string
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
func (m *Manifest) Capabilities() map[string]any {
	c, _ := m.obj["capabilities"].(map[string]any)
	return c
}
func (m *Manifest) List(kind string) []any {
	c := m.Contributes()
	if c == nil {
		return nil
	}
	items, _ := c[kind].([]any)
	return items
}

// EnginesAPI 读 engines["ohmygame-api"]，缺省空串。
func (m *Manifest) EnginesAPI() string {
	engines, _ := m.obj["engines"].(map[string]any)
	if engines == nil {
		return ""
	}
	s, _ := engines["ohmygame-api"].(string)
	return s
}

// CapabilityGrants 对齐 Node capabilityGrants：清单的 capabilities 变成
// 请求字符串集合（如 `project.files:3`、`network:api.example.com`）。
func (m *Manifest) CapabilityGrants() []string {
	caps := m.Capabilities()
	grants := map[string]bool{}
	yes := func(key string) bool { v, _ := caps[key].(bool); return v }
	if yes("native") {
		grants["native"] = true
	}
	if yes("project.selection") {
		grants["project.selection"] = true
	}
	if v, ok := caps["project.files"]; ok && v != nil && v != false {
		// 数值是目录层数，字符串是 "read"/"write"（Node 原样拼进授权串）。
		switch typed := v.(type) {
		case float64:
			grants[fmt.Sprintf("project.files:%d", int(typed))] = true
		case string:
			if typed != "" {
				grants["project.files:"+typed] = true
			}
		}
	}
	if yes("composer") {
		grants["composer"] = true
	}
	for _, key := range []string{"project.history", "project.usage", "agent", "game", "sessions", "models", "library", "secrets"} {
		if yes(key) {
			grants[key] = true
		}
	}
	if hosts, ok := caps["network"].([]any); ok {
		for _, host := range hosts {
			if s, isStr := host.(string); isStr {
				grants["network:"+s] = true
			}
		}
	}
	if commands, ok := caps["processes"].([]any); ok {
		for _, command := range commands {
			if s, isStr := command.(string); isStr {
				grants["process:"+s] = true
			}
		}
	}
	// projectModules：页面可运行的工程文件夹，授予 modules: 前缀。
	if _, ok := caps["project.files"]; ok && caps["project.files"] != nil && caps["project.files"] != false {
		if ui, okUI := m.obj["ui"].(map[string]any); okUI {
			if modules, okMod := ui["projectModules"].([]any); okMod {
				for _, module := range modules {
					s, isStr := module.(string)
					if !isStr {
						continue
					}
					s = strings.TrimPrefix(s, "./")
					s = strings.TrimRight(s, "/")
					if s != "" {
						grants["modules:"+s] = true
					}
				}
			}
		}
	}
	out := make([]string, 0, len(grants))
	for grant := range grants {
		out = append(out, grant)
	}
	sort.Strings(out)
	return out
}

var pluginHooksSet = map[string]bool{
	"asset.added": true, "turn.completed": true, "build.started": true,
	"build.completed": true, "files.changed": true, "image.beforeGenerate": true,
	"tool.beforeCall": true, "tool.afterCall": true,
}

// Hooks 对齐 Node manifestHooks：contributes.hooks 里已知的事件。
func (m *Manifest) Hooks() []string {
	items := m.List("hooks")
	var hooks []string
	for _, item := range items {
		if s, ok := item.(string); ok && pluginHooksSet[s] {
			hooks = append(hooks, s)
		}
	}
	return hooks
}

// AppWide 对齐 Node isAppWidePlugin：只加 Skills（和可选模板）、不跑
// 代码不要配置的插件，适用于它适合的每个项目。
func (m *Manifest) AppWide() bool {
	entrypoints, _ := m.obj["entrypoints"].(map[string]any)
	if entrypoints != nil && entrypoints["native"] != nil {
		return false
	}
	if m.obj["configuration"] != nil {
		return false
	}
	for _, value := range m.Capabilities() {
		switch v := value.(type) {
		case nil:
		case bool:
			if v {
				return false
			}
		case []any:
			if len(v) > 0 {
				return false
			}
		default:
			return false
		}
	}
	contributes := m.Contributes()
	if contributes == nil || contributes["skills"] == nil {
		return false
	}
	for key, value := range contributes {
		if key != "skills" && key != "templates" && value != nil {
			return false
		}
	}
	return true
}

// AppOnly 对齐 Node pluginAppOnly：只贡献 providers/agents/templates。
func (m *Manifest) AppOnly() bool {
	contributes := m.Contributes()
	if contributes == nil || len(contributes) == 0 {
		return false
	}
	for key, value := range contributes {
		if key != "providers" && key != "agents" && key != "templates" && value != nil {
			return false
		}
	}
	return true
}

// Localize 对齐 Node localizePluginString：`%key%` 先查 locale 表再查 en，
// 都没有就原样返回。
func (m *Manifest) Localize(value, locale string) string {
	match := localizedKeyPattern.FindStringSubmatch(value)
	if match == nil {
		return value
	}
	key := match[1]
	if table, ok := m.Strings[locale]; ok {
		if text, present := table[key]; present {
			return text
		}
	}
	if table, ok := m.Strings["en"]; ok {
		if text, present := table[key]; present {
			return text
		}
	}
	return value
}

// LocalizedKeys 对齐 Node localizedKeys：清单展示字段里引用的 `%key%`。
func (m *Manifest) LocalizedKeys() map[string]bool {
	keys := map[string]bool{}
	add := func(value any) {
		if s, ok := value.(string); ok {
			if match := localizedKeyPattern.FindStringSubmatch(s); match != nil {
				keys[match[1]] = true
			}
		}
	}
	add(m.obj["displayName"])
	add(m.obj["description"])
	add(m.obj["longDescription"])
	if examples, ok := m.obj["examples"].([]any); ok {
		for _, example := range examples {
			add(example)
		}
	}
	contributes := m.Contributes()
	if contributes == nil {
		return keys
	}
	addTitles := func(kind string, field string) {
		for _, item := range m.List(kind) {
			if obj, ok := item.(map[string]any); ok {
				if field == "" {
					add(obj["title"])
				} else {
					add(obj[field])
				}
			}
		}
	}
	addTitles("commands", "title")
	addTitles("themes", "title")
	addTitles("panels", "title")
	addTitles("previewDevices", "title")
	addTitles("inputMaps", "title")
	addTitles("browserShortcuts", "title")
	for _, item := range m.List("providers") {
		if obj, ok := item.(map[string]any); ok {
			add(obj["title"])
			if models, ok := obj["models"].([]any); ok {
				for _, model := range models {
					if m, ok := model.(map[string]any); ok {
						add(m["title"])
					}
				}
			}
		}
	}
	for _, item := range m.List("projectTypes") {
		if obj, ok := item.(map[string]any); ok {
			add(obj["title"])
			add(obj["description"])
		}
	}
	for _, item := range m.List("previewFilters") {
		if obj, ok := item.(map[string]any); ok {
			add(obj["title"])
			add(obj["source"])
		}
	}
	if screenshots, ok := m.obj["screenshots"].([]any); ok {
		for _, shot := range screenshots {
			if obj, ok := shot.(map[string]any); ok {
				add(obj["caption"])
			}
		}
	}
	if configuration, ok := m.obj["configuration"].(map[string]any); ok {
		for _, fieldAny := range configuration {
			if field, ok := fieldAny.(map[string]any); ok {
				add(field["title"])
				add(field["description"])
			}
		}
	}
	if settings, ok := contributes["settings"].(map[string]any); ok {
		if groups, ok := settings["groups"].([]any); ok {
			for _, groupAny := range groups {
				group, ok := groupAny.(map[string]any)
				if !ok {
					continue
				}
				add(group["title"])
				if rows, ok := group["rows"].([]any); ok {
					for _, rowAny := range rows {
						if row, ok := rowAny.(map[string]any); ok {
							add(row["title"])
							add(row["description"])
						}
					}
				}
			}
		}
	}
	return keys
}

// IsSettingsCommand 对齐 Node isPluginSettingsCommand：连接设置的命令。
func (m *Manifest) IsSettingsCommand(commandID string) bool {
	view := m.SettingsView()
	if view == nil {
		return false
	}
	if commandID == "settings-status" && view.Status {
		return true
	}
	for _, action := range view.Actions {
		if action.ID == commandID {
			return true
		}
	}
	return false
}

// SettingsViewShape 是 settingsView 的 wire 形状（Node PluginSettingsView）。
type SettingsViewShape struct {
	Fields     []map[string]any `json:"fields,omitempty"`
	Status     bool             `json:"status"`
	Connection bool             `json:"connection"`
	Actions    []struct {
		ID          string `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description,omitempty"`
	} `json:"actions"`
}

// SettingsView 对齐 Node pluginSettingsView（shared/plugin-settings.ts）。
func (m *Manifest) SettingsView() *SettingsViewShape {
	contributes := m.Contributes()
	if contributes == nil {
		return nil
	}
	settings, ok := contributes["settings"].(map[string]any)
	if !ok {
		return nil
	}
	caps := m.Capabilities()
	var sessions bool
	if v, ok := caps["sessions"].(bool); ok {
		sessions = v
	}
	groups, _ := settings["groups"].([]any)
	view := &SettingsViewShape{Fields: []map[string]any{}}
	for _, groupAny := range groups {
		group, ok := groupAny.(map[string]any)
		if !ok {
			continue
		}
		rows, _ := group["rows"].([]any)
		for _, rowAny := range rows {
			row, ok := rowAny.(map[string]any)
			if !ok {
				continue
			}
			if field, ok := row["field"].(map[string]any); ok {
				view.Fields = append(view.Fields, field)
			}
			if widget, ok := row["widget"].(string); ok && widget == "status" {
				view.Status = true
			}
			if action, ok := row["action"].(map[string]any); ok {
				command, _ := action["command"].(string)
				title, _ := row["title"].(string)
				description, _ := row["description"].(string)
				view.Actions = append(view.Actions, struct {
					ID          string `json:"id"`
					Title       string `json:"title"`
					Description string `json:"description,omitempty"`
				}{command, title, description})
			}
		}
	}
	if !sessions && !view.Status {
		return nil
	}
	view.Connection = sessions
	return view
}

// DigestText 是包摘要外的稳定签名（占位，Node 未有对应物）。
func DigestText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%x", sum[:])
}

// stringOf / intValue 是清单字段的宽松取值 helper（原 odygame plugin_index.go /
// plugin_media_models.go 内联小函数，随搬移复制）。
func stringOf(value any) string {
	s, _ := value.(string)
	return s
}

func intValue(value any) int {
	n, _ := value.(float64)
	return int(n)
}
