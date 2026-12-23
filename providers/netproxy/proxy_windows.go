//go:build windows

package netproxy

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// DetectSystemProxy 返回 Windows 系统代理（Internet 选项）的主代理地址，
// 形如 "http://127.0.0.1:7890"（缺 scheme 时补 http://）；未启用或读不到
// 注册表时 ok=false。分协议形态（http=host:1;https=host:2）原样返回，由
// 调用方（odygame network 域）按 Electron 风格解析。
func DetectSystemProxy() (server string, ok bool) {
	enabled, proxyServer, _ := systemProxySettings()
	if !enabled || strings.TrimSpace(proxyServer) == "" {
		return "", false
	}
	server = strings.TrimSpace(proxyServer)
	// 分协议形态没有单一地址，原样上抛；单地址形态补 scheme 方便直接解析。
	if !strings.Contains(server, "=") && !strings.Contains(server, "://") {
		server = "http://" + server
	}
	return server, true
}

// systemProxySettings 读 Windows「Internet 选项 → 代理」三要素。
// 读失败（键不存在等）一律当未启用——代理是兜底，不能反过来弄坏本来
// 能直连的环境。
func systemProxySettings() (enabled bool, server, override string) {
	k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return false, "", ""
	}
	defer k.Close()
	en, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || en == 0 {
		return false, "", ""
	}
	server, _, _ = k.GetStringValue("ProxyServer")
	override, _, _ = k.GetStringValue("ProxyOverride")
	return true, server, override
}
