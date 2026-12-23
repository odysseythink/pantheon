// override.go — 手动代理覆盖（Node network-settings.ts 的 Go 等价物）。
//
// Node 版把解析结果包成 undici dispatcher 全局生效；Go 没有等价物，出网统一
// 走本包的 ProxyFunc/Transport，所以"手动覆盖"落成一个包级状态：设置后
// ProxyFunc 的决策顺序变为 loopback 直连 → 手动覆盖 → env → 系统代理。
// 未设置覆盖时（零值）行为与覆盖功能引入前完全一致。
package netproxy

import (
	"net/url"
	"strings"
	"sync"
)

// manualOverride 是用户在网络设置里显式配置的代理。http/https 分开存：
// 目前调用方（odygame network 域）两值总相同，但 Node 的 EffectiveNetworkProxy
// 结构允许不同，这里不提前合并。
type manualOverride struct {
	httpProxy  *url.URL
	httpsProxy *url.URL
	noProxy    []string
}

var (
	overrideMu sync.RWMutex
	override   manualOverride
)

// SetManualProxy 设置手动代理覆盖；httpProxy 与 httpsProxy 都为空等价于
// ClearManualProxy（odygame network 域在 mode 切回 auto/direct 时传空值）。
// noProxy 是逗号分隔的绕过名单，"*" 表示全部直连。
func SetManualProxy(httpProxy, httpsProxy, noProxy string) {
	next := manualOverride{}
	if strings.TrimSpace(httpProxy) != "" {
		if parsed, err := url.Parse(strings.TrimSpace(httpProxy)); err == nil {
			next.httpProxy = parsed
		}
	}
	if strings.TrimSpace(httpsProxy) != "" {
		if parsed, err := url.Parse(strings.TrimSpace(httpsProxy)); err == nil {
			next.httpsProxy = parsed
		}
	}
	next.noProxy = parseNoProxyList(noProxy)
	if next.httpProxy == nil && next.httpsProxy == nil {
		ClearManualProxy()
		return
	}
	overrideMu.Lock()
	override = next
	overrideMu.Unlock()
}

// ClearManualProxy 撤掉手动覆盖，ProxyFunc 回到 env → 系统代理的默认决策。
func ClearManualProxy() {
	overrideMu.Lock()
	override = manualOverride{}
	overrideMu.Unlock()
}

// manualProxyFor 返回当前手动覆盖下 target 应走的代理；未设置覆盖或目标被
// noProxy 绕过时返回 (nil, false)。协议回退与 Node 一致：http 目标只有
// httpsProxy 时用它，反之亦然（proxyUrlsFromEnvironment 的回退语义）。
func manualProxyFor(target *url.URL) (*url.URL, bool) {
	overrideMu.RLock()
	current := override
	overrideMu.RUnlock()
	if current.httpProxy == nil && current.httpsProxy == nil {
		return nil, false
	}
	if bypassedByNoProxyList(current.noProxy, target.Hostname()) {
		return nil, true
	}
	proxy := current.httpsProxy
	if target.Scheme == "http" {
		proxy = current.httpProxy
	}
	if proxy == nil {
		proxy = current.httpProxy
		if target.Scheme == "http" {
			proxy = current.httpsProxy
		}
	}
	return proxy, true
}

// parseNoProxyList 解析逗号分隔的绕过名单：逐项 trim、去空；"*" 整列生效
// （Node networkBypassList 的早退语义——列表里有 * 就只留 *）。
func parseNoProxyList(raw string) []string {
	entries := make([]string, 0, 8)
	seen := make(map[string]bool, 8)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if entry == "*" {
			return []string{"*"}
		}
		if seen[entry] {
			continue
		}
		seen[entry] = true
		entries = append(entries, entry)
	}
	return entries
}

// bypassedByNoProxyList 对齐 Node 侧 no_proxy 的语义：裸域名同时匹配自身与
// 子域，".example.com" 与 "example.com" 等价；"*" 匹配一切。
func bypassedByNoProxyList(list []string, hostname string) bool {
	host := strings.ToLower(strings.TrimSuffix(hostname, "."))
	for _, entry := range list {
		if entry == "*" {
			return true
		}
		if host == entry || strings.HasSuffix(host, "."+strings.TrimPrefix(entry, ".")) {
			return true
		}
	}
	return false
}
