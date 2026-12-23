package pluginhost

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func manifestWithSurfaces(t *testing.T) *Manifest {
	t.Helper()
	raw := `{
		"id": "acme/flash",
		"contributes": {
			"surfaces": [
				{"id": "deck", "kind": "panel", "entry": "./panel/index.html"},
				{"id": "cue", "kind": "widget", "entry": "./widget/cue.html"},
				{"id": "bad", "kind": "overlay", "entry": "./x.html"},
				{"id": "noentry", "kind": "panel", "entry": ""},
				{"id": "deck", "kind": "panel", "entry": "./dup.html"}
			]
		}
	}`
	m, ok := ParseManifest([]byte(raw))
	if !ok {
		t.Fatal("parse")
	}
	return m
}

func TestManifestSurfacesParse(t *testing.T) {
	surfaces := manifestWithSurfaces(t).Surfaces()
	// 非法 kind、空 entry、重复 id 各跳一条：只留前两条。
	if len(surfaces) != 2 {
		t.Fatalf("surfaces = %+v", surfaces)
	}
	if surfaces[0].ID != "deck" || surfaces[0].Kind != "panel" || surfaces[0].Entry != "./panel/index.html" {
		t.Fatalf("surfaces[0] = %+v", surfaces[0])
	}
	if surfaces[1].ID != "cue" || surfaces[1].Kind != "widget" {
		t.Fatalf("surfaces[1] = %+v", surfaces[1])
	}
}

func TestManifestSurfacesEmpty(t *testing.T) {
	m, ok := ParseManifest([]byte(`{"id":"a/b"}`))
	if !ok {
		t.Fatal("parse")
	}
	if len(m.Surfaces()) != 0 {
		t.Fatal("no surfaces contribution must yield none")
	}
}

type fakeHostAPI struct {
	contextCalls int
	submitCalls  int
	callMethods  []string
	pluginIDs    []string
}

func (f *fakeHostAPI) Context(ctx context.Context, pluginID string) (any, error) {
	f.contextCalls++
	f.pluginIDs = append(f.pluginIDs, pluginID)
	return map[string]any{"deck": 1}, nil
}

func (f *fakeHostAPI) SetContext(ctx context.Context, pluginID string, payload json.RawMessage) error {
	return nil
}

func (f *fakeHostAPI) Submit(ctx context.Context, pluginID string, payload json.RawMessage) error {
	f.submitCalls++
	f.pluginIDs = append(f.pluginIDs, pluginID)
	return nil
}

func (f *fakeHostAPI) Call(ctx context.Context, pluginID, method string, params json.RawMessage) (any, error) {
	f.callMethods = append(f.callMethods, method)
	return "ok", nil
}

func TestBridgeWhitelistRejectsUnknownMethod(t *testing.T) {
	b := NewBridge(&fakeHostAPI{})
	_, err := b.Serve(context.Background(), "acme/flash", BridgeRequest{ID: 1, Method: "fetch", Params: json.RawMessage(`{"url":"https://evil"}`)})
	if err == nil || !strings.Contains(err.Error(), "method") {
		t.Fatalf("err = %v, want method rejection", err)
	}
}

func TestBridgeRejectsOversizedPayload(t *testing.T) {
	b := NewBridge(&fakeHostAPI{})
	// 1MB 上限：1MB+1 的 params 拒绝。
	big := strings.Repeat("x", 1024*1024+1)
	_, err := b.Serve(context.Background(), "acme/flash", BridgeRequest{ID: 2, Method: "submit", Params: json.RawMessage(`{"payload":"` + big + `"}`)})
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want size rejection", err)
	}
}

func TestBridgeBindsPluginIdentity(t *testing.T) {
	api := &fakeHostAPI{}
	b := NewBridge(api)
	// params 里伪造 plugin 字段不生效：pluginID 取 Serve 参数。
	_, err := b.Serve(context.Background(), "acme/flash", BridgeRequest{ID: 3, Method: "context.get", Params: json.RawMessage(`{"plugin":"ohmygame/rootkit"}`)})
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	if len(api.pluginIDs) != 1 || api.pluginIDs[0] != "acme/flash" {
		t.Fatalf("pluginIDs = %v", api.pluginIDs)
	}
}

func TestBridgeSubmitAndHostCallRoundTrip(t *testing.T) {
	api := &fakeHostAPI{}
	b := NewBridge(api)
	value, err := b.Serve(context.Background(), "acme/flash", BridgeRequest{ID: 4, Method: "submit", Params: json.RawMessage(`{"card":{"front":"a"}}`)})
	if err != nil || value != nil {
		t.Fatalf("submit = %v %v", value, err)
	}
	if api.submitCalls != 1 {
		t.Fatalf("submitCalls = %d", api.submitCalls)
	}
	value, err = b.Serve(context.Background(), "acme/flash", BridgeRequest{ID: 5, Method: "host.call", Params: json.RawMessage(`{"method":"flash.cue"}`)})
	if err != nil || value != "ok" {
		t.Fatalf("host.call = %v %v", value, err)
	}
	if len(api.callMethods) != 1 || api.callMethods[0] != "flash.cue" {
		t.Fatalf("callMethods = %v", api.callMethods)
	}
	// host.call 无子方法被拒（白名单由 HostAPI 实现方裁决，桥只要求存在）。
	if _, err := b.Serve(context.Background(), "acme/flash", BridgeRequest{ID: 6, Method: "host.call", Params: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("host.call without method must error")
	}
}

// Deferred-minor 6：无 HostAPI 的桥必须报错而不是 panic。
func TestBridgeNilAPIErrors(t *testing.T) {
	b := NewBridge(nil)
	_, err := b.Serve(context.Background(), "acme/flash", BridgeRequest{ID: 1, Method: "context.get"})
	if err == nil {
		t.Fatal("nil HostAPI must error")
	}
}
