//go:build windows

package agentruntime

import "syscall"

// sysProcAttrHideWindow hides the console window a spawned console binary
// would otherwise pop. Applied to the agent itself and to taskkill.
func sysProcAttrHideWindow() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}

// killProcessGroup is unused on Windows: kill() goes through taskkill /T,
// which takes down the whole process tree (Windows has no POSIX-style
// process groups to signal).
func killProcessGroup(pid int) {}
