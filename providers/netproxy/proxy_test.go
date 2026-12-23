// proxy_test.go — 出网代理选择的纯逻辑契约。
//
// 背景：Electron/终端拉起的后端不一定有 HTTP(S)_PROXY 环境变量，而用户
// 系统代理（Windows Internet Settings）是开着的——直连被 reset。这里钉住
// 「环境变量优先、注册表兜底、override 绕过名单」三条规则；注册表读取本身
// （proxy_windows.go）不可单测，靠端到端验证。
package netproxy

import (
	"net/http"
	"net/url"
	"testing"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func TestChooseProxyDisabledOrEmpty(t *testing.T) {
	target := mustURL(t, "https://open-design.ai/skills/")
	if got := chooseProxy(false, "127.0.0.1:7890", "", target); got != nil {
		t.Fatalf("disabled proxy must return nil, got %v", got)
	}
	if got := chooseProxy(true, "", "", target); got != nil {
		t.Fatalf("empty server must return nil, got %v", got)
	}
}

func TestChooseProxySimpleServer(t *testing.T) {
	target := mustURL(t, "https://open-design.ai/skills/")
	got := chooseProxy(true, "127.0.0.1:7890", "", target)
	if got == nil || got.String() != "http://127.0.0.1:7890" {
		t.Fatalf("simple server = %v, want http://127.0.0.1:7890", got)
	}
}

func TestChooseProxyPerProtocolForm(t *testing.T) {
	// Windows 高级代理：http=host:1;https=host:2;ftp=... 按目标协议选段。
	server := "http=10.0.0.1:8080;https=127.0.0.1:7890"
	got := chooseProxy(true, server, "", mustURL(t, "https://open-design.ai/"))
	if got == nil || got.String() != "http://127.0.0.1:7890" {
		t.Fatalf("https target = %v, want the https= entry", got)
	}
	got = chooseProxy(true, server, "", mustURL(t, "http://example.com/"))
	if got == nil || got.String() != "http://10.0.0.1:8080" {
		t.Fatalf("http target = %v, want the http= entry", got)
	}
}

func TestChooseProxyOverrideList(t *testing.T) {
	server := "127.0.0.1:7890"
	cases := []struct {
		name   string
		over   string
		target string
		bypass bool
	}{
		{"exact host", "localhost;192.168.10.98", "http://192.168.10.98:8085/", true},
		{"suffix star-dot", "*.internal.com", "https://kb.internal.com/", true},
		{"suffix no match", "*.internal.com", "https://open-design.ai/", false},
		{"local bare host", "<local>", "http://nas/", true},
		{"local still proxies fqdn", "<local>", "https://open-design.ai/", false},
		{"star prefix", "127.*", "http://127.0.0.1:7890/", true},
		{"semicolon spaces", " example.com ; <local>", "https://example.com/", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := chooseProxy(true, server, c.over, mustURL(t, c.target))
			if c.bypass && got != nil {
				t.Fatalf("%s must bypass proxy, got %v", c.target, got)
			}
			if !c.bypass && got == nil {
				t.Fatalf("%s must use proxy, got nil", c.target)
			}
		})
	}
}

func TestProxyFuncEnvWins(t *testing.T) {
	// 环境变量优先于注册表：设了 HTTPS_PROXY 就不读系统设置（后者本机
	// 可能恰好也有值，断言必须与环境变量一致而不是与注册表一致）。
	t.Setenv("HTTPS_PROXY", "http://10.9.9.9:3128")
	t.Setenv("NO_PROXY", "")
	got, err := ProxyFunc(mustURL(t, "https://open-design.ai/skills/"))
	if err != nil {
		t.Fatalf("ProxyFunc: %v", err)
	}
	if got == nil || got.String() != "http://10.9.9.9:3128" {
		t.Fatalf("env proxy must win, got %v", got)
	}
}

func TestTransportIsSharedAndProxyAware(t *testing.T) {
	// 连接池要复用：每次 new 一个 Transport 等于每次重新握手。
	if Transport() != Transport() {
		t.Fatal("Transport() must return one shared instance")
	}
	if Transport().Proxy == nil {
		t.Fatal("shared transport lost the proxy decision — every outbound call would go direct")
	}
	t.Setenv("HTTPS_PROXY", "http://10.9.9.9:3128")
	t.Setenv("NO_PROXY", "")
	req, err := http.NewRequest(http.MethodGet, "https://mcp.notion.com/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	got, err := Transport().Proxy(req)
	if err != nil {
		t.Fatalf("transport proxy: %v", err)
	}
	if got == nil || got.Host != "10.9.9.9:3128" {
		t.Fatalf("transport must honor HTTPS_PROXY, got %v", got)
	}
}

func TestDescriptionNamesTheRoute(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://10.9.9.9:3128")
	t.Setenv("NO_PROXY", "")
	if got := Description(); got != "proxy=http://10.9.9.9:3128 (env)" {
		t.Fatalf("Description() = %q", got)
	}
}

func TestProxyFuncNeverProxiesLoopback(t *testing.T) {
	// 本机 MCP server / 本地服务：走代理只会 502，而用户的 ProxyOverride
	// 未必写了 127.0.0.1。即便显式设了 HTTPS_PROXY 也必须直连。
	t.Setenv("HTTPS_PROXY", "http://10.9.9.9:3128")
	t.Setenv("NO_PROXY", "")
	for _, raw := range []string{
		"http://127.0.0.1:3333/mcp",
		"http://localhost:8080/health",
		"http://[::1]:9000/mcp",
		"http://foo.localhost/",
	} {
		got, err := ProxyFunc(mustURL(t, raw))
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got != nil {
			t.Fatalf("%s must bypass the proxy, got %v", raw, got)
		}
	}
}

// clearManualProxy 测试收尾用：手动覆盖是包级状态，泄漏到后续测试会让
// "未设置覆盖"的断言莫名失败。
func clearManualProxy(t *testing.T) {
	t.Helper()
	t.Cleanup(ClearManualProxy)
}

func TestManualProxyOverridesEnvAndSystem(t *testing.T) {
	// 用户在设置里填了手动代理：即便进程有 HTTP(S)_PROXY、系统也有代理，
	// 决策都必须以手动值为准（Node resolveNetworkProxy 里 manual 分支的语义）。
	clearManualProxy(t)
	t.Setenv("HTTP_PROXY", "http://10.9.9.9:3128")
	t.Setenv("HTTPS_PROXY", "http://10.9.9.9:3128")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	SetManualProxy("http://manual:8080", "http://manual:8443", "")
	got, err := ProxyFunc(mustURL(t, "https://api.openai.com/v1/models"))
	if err != nil {
		t.Fatalf("ProxyFunc: %v", err)
	}
	if got == nil || got.String() != "http://manual:8443" {
		t.Fatalf("https must use the manual https proxy, got %v", got)
	}
	got, err = ProxyFunc(mustURL(t, "http://example.com/"))
	if err != nil {
		t.Fatalf("ProxyFunc: %v", err)
	}
	if got == nil || got.String() != "http://manual:8080" {
		t.Fatalf("http must use the manual http proxy, got %v", got)
	}
}

func TestManualProxyHonorsNoProxyList(t *testing.T) {
	clearManualProxy(t)
	t.Setenv("HTTP_PROXY", "http://env-proxy:8080")
	t.Setenv("http_proxy", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	SetManualProxy("http://manual:8080", "http://manual:8080", "example.com,.internal.corp")
	for _, tc := range []struct {
		target string
		bypass bool
	}{
		{"http://example.com/", true},
		{"http://sub.example.com/", true},
		{"http://a.internal.corp/", true},
		{"http://other.com/", false},
	} {
		got, err := ProxyFunc(mustURL(t, tc.target))
		if err != nil {
			t.Fatalf("%s: %v", tc.target, err)
		}
		if tc.bypass && got != nil {
			t.Fatalf("%s must bypass the manual proxy, got %v", tc.target, got)
		}
		if !tc.bypass && (got == nil || got.Host != "manual:8080") {
			t.Fatalf("%s must go through the manual proxy, got %v", tc.target, got)
		}
	}
}

func TestManualProxyStarBypassesEverything(t *testing.T) {
	// noProxy 里的 "*" 表示整列失效（Node networkBypassList 的早退语义）：
	// 所有目标直连，即使手动代理已设置。
	clearManualProxy(t)
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	SetManualProxy("http://manual:8080", "http://manual:8080", "*")
	got, err := ProxyFunc(mustURL(t, "http://example.com/"))
	if err != nil {
		t.Fatalf("ProxyFunc: %v", err)
	}
	if got != nil {
		t.Fatalf("noProxy \"*\" must send everything direct, got %v", got)
	}
}

func TestClearManualProxyRestoresEnvRoute(t *testing.T) {
	clearManualProxy(t)
	// 注意：Windows 环境变量大小写不敏感，t.Setenv("http_proxy","") 会把
	// 上面刚设的 HTTP_PROXY 一并清掉——这里只设大写形式。
	t.Setenv("HTTP_PROXY", "http://env-proxy:8080")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	SetManualProxy("http://manual:8080", "http://manual:8080", "")
	ClearManualProxy()
	// 用 loopback 目标验证覆盖已撤：loopback 永远直连，覆盖若在必被代理。
	got, err := ProxyFunc(mustURL(t, "http://127.0.0.1:43120/mcp"))
	if err != nil {
		t.Fatalf("ProxyFunc: %v", err)
	}
	if got != nil {
		t.Fatalf("after ClearManualProxy loopback must be direct again, got %v", got)
	}
	// 非 loopback 目标回到 env 路由（env 优先于系统代理，断言与环境一致）。
	got, err = ProxyFunc(mustURL(t, "http://example.com/"))
	if err != nil {
		t.Fatalf("ProxyFunc: %v", err)
	}
	if got == nil || got.String() != "http://env-proxy:8080" {
		t.Fatalf("after ClearManualProxy the env route must win again, got %v", got)
	}
}

func TestManualProxyLoopbackStillDirect(t *testing.T) {
	// loopback 直连优先于一切覆盖——本机 MCP 回桥被代理截胡会 502。
	clearManualProxy(t)
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	SetManualProxy("http://manual:8080", "http://manual:8080", "")
	got, err := ProxyFunc(mustURL(t, "http://127.0.0.1:43120/mcp"))
	if err != nil {
		t.Fatalf("ProxyFunc: %v", err)
	}
	if got != nil {
		t.Fatalf("loopback must stay direct even with a manual proxy, got %v", got)
	}
}

func TestManualProxyEmptyClearsOverride(t *testing.T) {
	// SetManualProxy 收到空 http 与空 https 等价于清除：调用方（odygame
	// network 域）在 mode 切回 auto/direct 时会传空值。
	clearManualProxy(t)
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	SetManualProxy("http://manual:8080", "http://manual:8080", "")
	SetManualProxy("", "", "")
	// loopback 目标：覆盖若还在必被代理；撤掉后永远直连（不依赖系统代理状态）。
	got, err := ProxyFunc(mustURL(t, "http://127.0.0.1:43120/mcp"))
	if err != nil {
		t.Fatalf("ProxyFunc: %v", err)
	}
	if got != nil {
		t.Fatalf("empty manual proxy must clear the override, got %v", got)
	}
}

func TestDetectSystemProxyDoesNotPanic(t *testing.T) {
	// 真值依赖运行机器的注册表，CI 上无法钉死；这里只钉 API 形状与
	// "绝不 panic"——odygame network 域会在每次 GET /settings/network 调它。
	server, ok := DetectSystemProxy()
	if ok && server == "" {
		t.Fatal("ok=true must carry a non-empty server")
	}
	if !ok && server != "" {
		t.Fatalf("ok=false must carry an empty server, got %q", server)
	}
}
