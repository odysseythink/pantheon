//go:build !windows

package netproxy

// DetectSystemProxy：非 Windows 没有可读的注册表系统代理，恒不可用；
// odygame network 域据此把 systemProxyAvailable 置 false。
func DetectSystemProxy() (server string, ok bool) { return "", false }

// systemProxySettings：非 Windows 平台没有这份注册表设置，macOS/Linux 的
// 系统代理由各自桌面栈管理，命令行进程惯例上读环境变量——保持空实现，
// 让 env 语义单独生效。
func systemProxySettings() (enabled bool, server, override string) {
	return false, "", ""
}
