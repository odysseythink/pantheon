package pluginhost

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// 插件决策（grants）：对齐 Node src/daemon/project-plugins.ts 的 PluginGrants。
// grants.json 记录每个人对插件的开关与许可；schema 3 起一个项目文件打开的
// 插件在安装同意后即可运行，不再按文件夹存许可。

const grantsSchemaVersion = 3

// PluginGrant 对齐 Node PluginGrant。
type PluginGrant struct {
	Enabled      bool     `json:"enabled"`
	Allowed      []string `json:"allowed"`
	EveryProject *bool    `json:"everyProject,omitempty"`
}

type grantsFile struct {
	Schema  int                     `json:"schema"`
	Plugins map[string]*PluginGrant `json:"plugins"`
}

// Grants 是决策库；safeMode 下全部读作关，存的内容不动（门控由调用方执行，
// 本包不重造）。
type Grants struct {
	mu       sync.Mutex
	file     string
	safeMode bool
	data     grantsFile
}

func NewGrants(file string, safeMode bool) *Grants {
	return &Grants{file: file, safeMode: safeMode}
}

// Snapshot 读一个插件的决策副本（缺省 ok=false）。与源码 plugin(id) 同语义：
// 返回原始 grant，safeMode 门控在调用方。
func (g *Grants) Snapshot(id string) (PluginGrant, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.loadLocked(); err != nil {
		return PluginGrant{}, false
	}
	current, ok := g.data.Plugins[id]
	if !ok {
		return PluginGrant{}, false
	}
	cp := *current
	cp.Allowed = append([]string(nil), current.Allowed...)
	return cp, true
}

// setPlugin 写一个插件的决策并落盘。
func (g *Grants) setPlugin(id string, grant *PluginGrant) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if grant == nil {
		delete(g.data.Plugins, id)
	} else {
		g.data.Plugins[id] = grant
	}
	if g.data.Schema < grantsSchemaVersion {
		g.data.Schema = grantsSchemaVersion
	}
	return g.saveLocked()
}

// Consent 记录一个插件被允许的许可；新插件以此为「开」起点（对齐 Node
// PluginGrants.consent：并集去重排序，enabled 保持已有值否则 true）。
func (g *Grants) Consent(id string, allowed []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.loadLocked(); err != nil {
		return err
	}
	current := g.data.Plugins[id]
	next := &PluginGrant{Enabled: true, Allowed: []string{}}
	if current != nil {
		next.Enabled = current.Enabled
		next.Allowed = append(next.Allowed, current.Allowed...)
		next.EveryProject = current.EveryProject
	}
	for _, grant := range allowed {
		if !containsString(next.Allowed, grant) {
			next.Allowed = append(next.Allowed, grant)
		}
	}
	sort.Strings(next.Allowed)
	g.data.Plugins[id] = next
	if g.data.Schema < grantsSchemaVersion {
		g.data.Schema = grantsSchemaVersion
	}
	return g.saveLocked()
}

// SetEveryProject 开关「每个项目都开」（对齐 Node：缺省行 enabled:true）。
func (g *Grants) SetEveryProject(id string, on bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.loadLocked(); err != nil {
		return err
	}
	current := g.data.Plugins[id]
	next := &PluginGrant{Enabled: true, Allowed: []string{}, EveryProject: &on}
	if current != nil {
		next.Enabled = current.Enabled
		next.Allowed = current.Allowed
		if current.EveryProject != nil {
			value := *current.EveryProject
			next.EveryProject = &value
		}
	}
	next.EveryProject = &on
	g.data.Plugins[id] = next
	if g.data.Schema < grantsSchemaVersion {
		g.data.Schema = grantsSchemaVersion
	}
	return g.saveLocked()
}

// Forget 全处忘掉一个插件（对齐 Node PluginGrants.forget）。
func (g *Grants) Forget(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.loadLocked(); err != nil {
		return err
	}
	if _, ok := g.data.Plugins[id]; !ok {
		return nil
	}
	delete(g.data.Plugins, id)
	return g.saveLocked()
}

func (g *Grants) saveLocked() error {
	payload, err := json.Marshal(g.data)
	if err != nil {
		return err
	}
	return writeFileAtomic(g.file, append(payload, '\n'))
}

// Upgrade 把旧 schema 的决策补齐安装插件要的许可（Node 的 upgrade 语义，
// schema 3 起为空操作——安装同意在添加时写入）。
func (g *Grants) Upgrade(installed map[string][]string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.loadLocked(); err != nil {
		return err
	}
	if g.data.Schema >= grantsSchemaVersion {
		return nil
	}
	// schema 1/2 → 3：关停全部的插件保持 off；其余补 allowed。
	for id, asks := range installed {
		current := g.data.Plugins[id]
		if current == nil {
			current = &PluginGrant{Enabled: true, Allowed: []string{}}
			g.data.Plugins[id] = current
		}
		for _, ask := range asks {
			if ask == "sessions" {
				continue
			}
			if !containsString(current.Allowed, ask) {
				current.Allowed = append(current.Allowed, ask)
			}
		}
		sort.Strings(current.Allowed)
	}
	g.data.Schema = grantsSchemaVersion
	return g.saveLocked()
}

// loadLocked 在锁内重读磁盘（见 §9-B 新鲜度语义的同一惯例：不跨调用缓存）。
// 读失败分三档：文件缺失或 JSON 损坏读作空（Node 语义）；其他读错误（EIO、
// 权限抖动等瞬时故障）保留内存态并上抛——调用方据此中止写操作，绝不把
// 健康文件的既有授权读成空态再落盘覆盖（终审 Important 1）。
func (g *Grants) loadLocked() error {
	text, err := os.ReadFile(g.file)
	if err != nil && !os.IsNotExist(err) {
		if g.data.Plugins == nil {
			g.data.Plugins = map[string]*PluginGrant{}
		}
		if g.data.Schema == 0 {
			g.data.Schema = grantsSchemaVersion
		}
		return err
	}
	value := grantsFile{}
	if err == nil {
		if jsonErr := json.Unmarshal(text, &value); jsonErr != nil {
			value = grantsFile{}
		}
	}
	schema := value.Schema
	if schema == 0 {
		if err == nil {
			schema = 1
		} else {
			schema = grantsSchemaVersion
		}
	}
	g.data = grantsFile{Schema: schema, Plugins: value.Plugins}
	if g.data.Plugins == nil {
		g.data.Plugins = map[string]*PluginGrant{}
	}
	return nil
}

// writeFileAtomic 原子写（原 odygame model.go helper，随搬移复制：MkdirAll
// + 临时文件 + rename）。
func writeFileAtomic(path string, payload []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temporary := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	if err := os.WriteFile(temporary, payload, 0o644); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
