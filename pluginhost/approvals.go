package pluginhost

// 插件工具审批存（对齐 Node plugin-tool-approvals.ts）：哪些插件在哪个范围
// 上被允许过跑工具。单个 daemon 独占；插件 API 写不到它。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// savedToolApproval 一条已保存的许可（对齐 SavedToolApproval；保留装载时的
// 未知键，写出时原样带回）。
type savedToolApproval map[string]any

// toolApprovalsScope 许可范围（对齐 ToolApprovalScope）。
type toolApprovalsScope struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

var toolApprovalKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/ -]{0,199}$`)

// validToolApprovalScope 对齐 Node validScope。
func validToolApprovalScope(value any) bool {
	scope, ok := value.(map[string]any)
	if !ok {
		return false
	}
	key, _ := scope["key"].(string)
	if !toolApprovalKeyPattern.MatchString(key) {
		return false
	}
	label, _ := scope["label"].(string)
	if strings.TrimSpace(label) == "" || len(label) > 200 {
		return false
	}
	return !strings.ContainsFunc(label, func(r rune) bool { return r <= 0x7f && r < ' ' || r == 0x7f })
}

// ToolApprovals 是审批存；装载在构造时发生，装载失败经 loadErr 从每个方法
// 原样上抛（路由层转 409）。
type ToolApprovals struct {
	mu       sync.Mutex
	file     string
	document map[string]any // version + grants + 未知顶层键透传
	loadErr  error
	// 内存态：许可被并行审批流使用时的乐观锁与墓碑。
	revisions map[string]int
	revoked   map[string]bool
	forgotten map[string]bool
}

func NewToolApprovals(dataDirectory string) *ToolApprovals {
	store := &ToolApprovals{
		file:      filepath.Join(dataDirectory, "plugin-tool-approvals.json"),
		revisions: map[string]int{},
		revoked:   map[string]bool{},
		forgotten: map[string]bool{},
	}
	store.loadErr = store.load()
	return store
}

// load 读回存档；读不出时报「文件未被改动」（对齐 Node 文案），列表路由
// 会把它变成 409。
func (a *ToolApprovals) load() error {
	raw, err := os.ReadFile(a.file)
	if err != nil {
		if os.IsNotExist(err) {
			a.document = map[string]any{"version": 1, "grants": []any{}}
			return nil
		}
		return err
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("Cannot read saved plugin access; the file was left unchanged")
	}
	if number, ok := value["version"].(float64); !ok || number != 1 {
		return fmt.Errorf("Cannot read saved plugin access; the file was left unchanged")
	}
	rawGrants, ok := value["grants"].([]any)
	if !ok {
		return fmt.Errorf("Cannot read saved plugin access; the file was left unchanged")
	}
	for _, item := range rawGrants {
		grant, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("Cannot read saved plugin access; the file was left unchanged")
		}
		plugin, _ := grant["plugin"].(string)
		digest, _ := grant["digest"].(string)
		if plugin == "" || digest == "" || !validToolApprovalScope(grant) {
			return fmt.Errorf("Cannot read saved plugin access; the file was left unchanged")
		}
	}
	value["version"] = 1
	if _, ok := value["grants"]; !ok {
		value["grants"] = []any{}
	}
	a.document = value
	return nil
}

// grantsOf 拷出某插件的许可（对齐 list；调用方持锁）。
func (a *ToolApprovals) grantsOf(plugin string) []map[string]any {
	raw, _ := a.document["grants"].([]any)
	out := []map[string]any{}
	for _, item := range raw {
		grant, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if text, _ := grant["plugin"].(string); text != plugin {
			continue
		}
		copy := make(map[string]any, len(grant))
		for key, value := range grant {
			copy[key] = value
		}
		out = append(out, copy)
	}
	return out
}

// List 某插件的许可列表；装载失败原样抛（路由转 409）。
func (a *ToolApprovals) List(plugin string) ([]map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loadErr != nil {
		return nil, a.loadErr
	}
	return a.grantsOf(plugin), nil
}

// Has 某插件的某 digest、某范围是否已允许。
func (a *ToolApprovals) Has(plugin, digest string, scope map[string]any) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.forgotten[plugin] {
		return false
	}
	key, _ := scope["key"].(string)
	label, _ := scope["label"].(string)
	if a.revoked[plugin+"\x00"+key] {
		return false
	}
	for _, grant := range a.grantsOf(plugin) {
		grantDigest, _ := grant["digest"].(string)
		grantKey, _ := grant["key"].(string)
		grantLabel, _ := grant["label"].(string)
		if grantDigest == digest && grantKey == key && grantLabel == label {
			return true
		}
	}
	return false
}

// Grant 记一条许可；revision 不匹配报「Plugin access changed; retry the call」。
func (a *ToolApprovals) Grant(plugin, digest string, scope map[string]any, revision int) error {
	if !validToolApprovalScope(scope) {
		return fmt.Errorf("Invalid plugin approval scope")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loadErr != nil {
		return a.loadErr
	}
	if a.revisions[plugin] != revision {
		return fmt.Errorf("Plugin access changed; retry the call")
	}
	key, _ := scope["key"].(string)
	label, _ := scope["label"].(string)
	raw, _ := a.document["grants"].([]any)
	grants := []any{}
	for _, item := range raw {
		grant, _ := item.(map[string]any)
		grantKey, _ := grant["key"].(string)
		grantPlugin, _ := grant["plugin"].(string)
		if grant == nil || (grantPlugin == plugin && grantKey == key) {
			continue
		}
		grants = append(grants, grant)
	}
	grants = append(grants, map[string]any{"plugin": plugin, "digest": digest, "key": key, "label": label})
	a.document["grants"] = grants
	if err := a.write(); err != nil {
		return err
	}
	delete(a.revoked, plugin+"\x00"+key)
	delete(a.forgotten, plugin)
	return nil
}

// Revoke 撤一条许可（立即失效，盘上照写）。
func (a *ToolApprovals) Revoke(plugin, key string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loadErr != nil {
		return a.loadErr
	}
	a.revisions[plugin]++
	a.revoked[plugin+"\x00"+key] = true
	return a.removeGrants(func(grant map[string]any) bool {
		grantKey, _ := grant["key"].(string)
		grantPlugin, _ := grant["plugin"].(string)
		return grantPlugin == plugin && grantKey == key
	})
}

// Forget 一个插件的全部许可（卸载时）。
func (a *ToolApprovals) Forget(plugin string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loadErr != nil {
		return a.loadErr
	}
	a.revisions[plugin]++
	a.forgotten[plugin] = true
	return a.removeGrants(func(grant map[string]any) bool {
		grantPlugin, _ := grant["plugin"].(string)
		return grantPlugin == plugin
	})
}

// removeGrants 按谓词过滤并落盘（调用方持锁）。
func (a *ToolApprovals) removeGrants(drop func(map[string]any) bool) error {
	raw, _ := a.document["grants"].([]any)
	grants := []any{}
	for _, item := range raw {
		grant, _ := item.(map[string]any)
		if grant == nil || drop(grant) {
			continue
		}
		grants = append(grants, grant)
	}
	a.document["grants"] = grants
	return a.write()
}

// write 原子落盘（temp + rename，0600；顶层未知键透传）。
func (a *ToolApprovals) write() error {
	payload, err := json.MarshalIndent(a.document, "", "  ")
	if err != nil {
		return err
	}
	text := append(payload, '\n')
	if dir := filepath.Dir(a.file); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	temporary := fmt.Sprintf("%s.%d.tmp", a.file, os.Getpid())
	if err := os.WriteFile(temporary, text, 0o600); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Rename(temporary, a.file); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

var _ = savedToolApproval(nil)
var _ = toolApprovalsScope{}
