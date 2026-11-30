//go:build !windows

package agentruntime

import "syscall"

// sysProcAttrHideWindow hides nothing off Windows (there is no console window
// to suppress); it puts the child in its own process group so kill() can
// signal the whole group — the agent plus the interpreter it re-execs
// (node/python) — instead of just the direct child.
func sysProcAttrHideWindow() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup sends SIGKILL to the child's entire process group. The
// child is a group leader (Setpgid above), so -pid addresses the group.
func killProcessGroup(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
