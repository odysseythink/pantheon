//go:build !windows

package agentruntime

import "syscall"

// sysProcAttrHideWindow is a no-op off Windows.
func sysProcAttrHideWindow() *syscall.SysProcAttr { return nil }
