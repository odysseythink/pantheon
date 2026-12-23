// Package netproxy 解决「后端进程该走哪个代理」这一个问题：环境变量优先，
// Windows 系统代理（Internet 选项）兜底。
//
// 为什么需要它：桌面端由 Electron 拉起、服务端被各种脚本直启，进程环境里
// 经常没有 HTTP(S)_PROXY，而用户系统代理是开着的。Go 标准库只认环境变量，
// 于是所有出网请求都变成裸直连——在受限网络下 TLS 握手直接被 reset，症状是
// `wsarecv: An existing connection was forcibly closed by the remote host`，
// 看上去像「服务商挂了」，实际是本机没走代理。
//
// 连接器 OAuth、远端 MCP、插件市场都要用它，所以单独成包：谁起 HTTP 客户端
// 谁就用 NewClient（见 client.go），别再各自 new 一个只认环境变量的。
package netproxy

import (
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/http/httpproxy"
)

// ProxyFunc 是 http.Transport.Proxy 的实现：loopback 直连 → 手动覆盖（若
// 设置且目标未被其 noProxy 绕过）→ 环境变量 → 系统代理设置。
//
// 用 x/net/httpproxy 每次现读而不是 net/http 的 ProxyFromEnvironment——后者
// 有 sync.Once 缓存，dev 改完环境变量不重启进程不会生效。
//
// 回环地址永远直连：本机的 MCP server、本地服务走代理只会 502，而用户系统
// 代理的 ProxyOverride 未必写了 127.0.0.1。
func ProxyFunc(u *url.URL) (*url.URL, error) {
	if u == nil {
		return nil, nil
	}
	if isLoopback(u.Hostname()) {
		return nil, nil
	}
	if pu, handled := manualProxyFor(u); handled {
		return pu, nil
	}
	if pu, err := httpproxy.FromEnvironment().ProxyFunc()(u); pu != nil || err != nil {
		return pu, err
	}
	enabled, server, override := systemProxySettings()
	return chooseProxy(enabled, server, override, u), nil
}

// isLoopback 判断目标是否本机（含 localhost 与 *.localhost）。
func isLoopback(host string) bool {
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// sharedTransport 只建一次：连接池、HTTP/2 状态要跨请求复用，每次 new 一个
// Transport 等于每次握手。
var sharedTransport = func() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = func(r *http.Request) (*url.URL, error) { return ProxyFunc(r.URL) }
	return tr
}()

// Transport 返回带代理决策的共享 Transport。起客户端时优先用 NewClient：
//
//	client := netproxy.NewClient(30 * time.Second)
//
// 需要叠加请求头时不要替换它，包一层 RoundTripper 并把 base 设成它（否则
// 代理决策又丢了）。
func Transport() *http.Transport { return sharedTransport }

// Description 给出当前生效的出网方式，只用于把错误说清楚。
//
// 「连不上」这类报错如果没有这一句，用户无法区分「代理没开」和「代理开了但
// 后端没走」。返回形如 `proxy=http://127.0.0.1:7890 (system)`。
func Description() string {
	probe := &url.URL{Scheme: "https", Host: "example.com"}
	if pu, handled := manualProxyFor(probe); handled {
		if pu != nil {
			return "proxy=" + pu.String() + " (manual)"
		}
		return "proxy=none (manual bypass)"
	}
	if pu, _ := httpproxy.FromEnvironment().ProxyFunc()(probe); pu != nil {
		return "proxy=" + pu.String() + " (env)"
	}
	enabled, server, override := systemProxySettings()
	if pu := chooseProxy(enabled, server, override, probe); pu != nil {
		return "proxy=" + pu.String() + " (system)"
	}
	if enabled && server != "" {
		return "proxy=" + server + " (system, bypassed by ProxyOverride)"
	}
	return "proxy=none"
}

// chooseProxy 是纯决策：给定系统代理三要素与目标 URL，给出代理地址或 nil。
// server 支持两种形态："host:port" 或分协议 "http=host:1;https=host:2"。
func chooseProxy(enabled bool, server, override string, target *url.URL) *url.URL {
	if !enabled || server == "" {
		return nil
	}
	addr := proxyAddrForScheme(server, target.Scheme)
	if addr == "" || bypassedByOverride(override, target.Hostname()) {
		return nil
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	pu, err := url.Parse(addr)
	if err != nil {
		return nil
	}
	return pu
}

// proxyAddrForScheme 从 ProxyServer 字符串里挑出目标协议对应的地址。
func proxyAddrForScheme(server, scheme string) string {
	if !strings.Contains(server, "=") {
		return server
	}
	entries := map[string]string{}
	for _, part := range strings.Split(server, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 {
			entries[strings.ToLower(kv[0])] = kv[1]
		}
	}
	return entries[strings.ToLower(scheme)]
}

// bypassedByOverride 按 Windows ProxyOverride 语义判断目标主机是否绕过：
// 分号分隔；"*" 全绕；"<local>" 绕无点裸主机；含 * 按通配；否则精确或
// 点后缀匹配（大小写不敏感）。
func bypassedByOverride(override, host string) bool {
	host = strings.ToLower(host)
	for _, tok := range strings.Split(override, ";") {
		tok = strings.ToLower(strings.TrimSpace(tok))
		if tok == "" {
			continue
		}
		switch {
		case tok == "*":
			return true
		case tok == "<local>":
			if !strings.Contains(host, ".") {
				return true
			}
		case strings.Contains(tok, "*"):
			re := "^" + regexp.QuoteMeta(tok) + "$"
			re = strings.ReplaceAll(re, `\*`, ".*")
			if matched, _ := regexp.MatchString(re, host); matched {
				return true
			}
		case strings.HasPrefix(tok, "."):
			if strings.HasSuffix(host, tok) {
				return true
			}
		default:
			if host == tok {
				return true
			}
		}
	}
	return false
}
