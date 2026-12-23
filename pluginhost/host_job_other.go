//go:build !windows

// host_job_other.go — 非 Windows 没有 Job Object；stdio 管道关闭即
// 退出（extension-host-process 的 stdin end → leave()）已经覆盖清理。
package pluginhost

import "os/exec"

func attachHostToJobObject(*exec.Cmd) {}
