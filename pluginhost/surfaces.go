package pluginhost

// surfaces.go — UI surface 扩展点（Mentorion 设计 §2 新增，learnharness 插件
// UI 半边的承载位，odygame / app / Mentorion 三家共用）：
//   - 清单声明 `surfaces: [{id, kind: panel|widget, entry}]`，插件 UI 构建
//     为静态产物；
//   - 宿主经受控桥接协议（postMessage/WS 的 Go 半边）加载进 webview panel：
//     方法白名单（context.get / context.set / submit / host.call），payload
//     上限 1MB，插件身份由 Serve 参数绑定而非请求自带——插件 UI 不直接访问
//     网络与文件系统，一切经注入的 HostAPI。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// SurfaceKindPanel / SurfaceKindWidget 是 surface 的两种 kind。
const (
	SurfaceKindPanel  = "panel"
	SurfaceKindWidget = "widget"
)

// Surface 是清单 surfaces 贡献的一条（插件 UI 的静态产物入口）。
type Surface struct {
	ID    string
	Kind  string
	Entry string
}

// Surfaces 解析清单的 surfaces 贡献；非法 kind、空 entry、重复 id 的条目
// 跳过（清单宽松解析惯例与 manifest.go 一致）。
func (m *Manifest) Surfaces() []Surface {
	items := m.List("surfaces")
	var out []Surface
	seen := map[string]bool{}
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := stringOf(obj["id"])
		kind := stringOf(obj["kind"])
		entry := stringOf(obj["entry"])
		if id == "" || entry == "" {
			continue
		}
		if kind != SurfaceKindPanel && kind != SurfaceKindWidget {
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, Surface{ID: id, Kind: kind, Entry: entry})
	}
	return out
}

// 桥接协议：宿主侧的纯 Go 半边（webview/WS 传输由宿主装配，把帧解成
// BridgeRequest、把结果封回帧）。方法白名单是协议事实，传输层不得放宽。

// BridgeMethodContextGet 读宿主注入的插件上下文。
const BridgeMethodContextGet = "context.get"

// BridgeMethodContextSet 写宿主注入的插件上下文。
const BridgeMethodContextSet = "context.set"

// BridgeMethodSubmit 提交数据回宿主（如 flashcards 生成一张卡片）。
const BridgeMethodSubmit = "submit"

// BridgeMethodHostCall 调宿主 API（子方法白名单由 HostAPI 实现方裁决）。
const BridgeMethodHostCall = "host.call"

// BridgePayloadMaxBytes 是桥接 payload 上限。
const BridgePayloadMaxBytes = 1024 * 1024

// bridgeMethods 是放行集合。
var bridgeMethods = map[string]bool{
	BridgeMethodContextGet: true,
	BridgeMethodContextSet: true,
	BridgeMethodSubmit:     true,
	BridgeMethodHostCall:   true,
}

// BridgeRequest 是插件 UI 发来的一帧（传输层解出的形状）。
type BridgeRequest struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// HostAPI 是宿主注入的桥接后端：Context/Submit/Call 都携带 pluginID——宿主
// 据此校验插件身份与授权，桥不信任请求 params 里的任何身份字段。
type HostAPI interface {
	// Context 读插件上下文（host.call 的 context.* 不经这里）。
	Context(ctx context.Context, pluginID string) (any, error)
	// SetContext 写插件上下文。
	SetContext(ctx context.Context, pluginID string, payload json.RawMessage) error
	// Submit 收插件提交的数据。
	Submit(ctx context.Context, pluginID string, payload json.RawMessage) error
	// Call 调宿主 API：method/params 原样透传，允许哪些 method 由实现方裁决。
	Call(ctx context.Context, pluginID, method string, params json.RawMessage) (any, error)
}

// Bridge 是桥接协议宿主侧的执行器（每宿主一个，方法可并发）。
type Bridge struct {
	api HostAPI
}

// NewBridge 装配桥。
func NewBridge(api HostAPI) *Bridge {
	return &Bridge{api: api}
}

// Serve 执行一帧请求。安全不变量：白名单外方法拒绝；payload 超限拒绝；
// pluginID 一律取参数（传输层必须来自已认证的 webview 会话），不取 params。
func (b *Bridge) Serve(ctx context.Context, pluginID string, req BridgeRequest) (any, error) {
	if b.api == nil {
		return nil, errors.New("pluginhost: bridge has no host api")
	}
	if !bridgeMethods[req.Method] {
		return nil, fmt.Errorf("pluginhost: bridge method %q is not allowed", req.Method)
	}
	if len(req.Params) > BridgePayloadMaxBytes {
		return nil, errors.New("pluginhost: bridge payload too large")
	}
	switch req.Method {
	case BridgeMethodContextGet:
		return b.api.Context(ctx, pluginID)
	case BridgeMethodContextSet:
		return nil, b.api.SetContext(ctx, pluginID, req.Params)
	case BridgeMethodSubmit:
		return nil, b.api.Submit(ctx, pluginID, req.Params)
	case BridgeMethodHostCall:
		var params struct {
			Method string `json:"method"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Method == "" {
			return nil, errors.New("pluginhost: host.call requires a method")
		}
		return b.api.Call(ctx, pluginID, params.Method, req.Params)
	}
	return nil, fmt.Errorf("pluginhost: bridge method %q is not allowed", req.Method)
}
