//go:build windows

package authjson

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// AcquireFileLock 取排它锁（LockFileEx，FAIL_IMMEDIATELY 非阻塞）。
// golang.org/x/sys 已在 module 依赖里，不引第三方锁库。
func AcquireFileLock(path string) (LockHandle, error) {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, // 不共享：锁语义的第二道保险
		nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		// share mode 0 下第二个打开者在 CreateFile 阶段就会因共享冲突失败，根本到不了 LockFileEx；
		// 这里必须同样归一为 ErrLockBusy，否则上层锁等待重试在 Windows 上完全失效。
		if errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, fmt.Errorf("%w: %v", ErrLockBusy, err)
		}
		return nil, err
	}
	var overlapped windows.Overlapped
	if err := windows.LockFileEx(handle,
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &overlapped); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("%w: %v", ErrLockBusy, err)
	}
	return &winLockHandle{handle: handle, path: path}, nil
}

type LockHandle interface{ Unlock() error }

type winLockHandle struct {
	handle windows.Handle
	path   string
}

func (h *winLockHandle) Unlock() error {
	var overlapped windows.Overlapped
	if err := windows.UnlockFileEx(h.handle, 0, 1, 0, &overlapped); err != nil {
		windows.CloseHandle(h.handle)
		return err
	}
	// 顺序不可倒：句柄以 share mode 0 打开（无 FILE_SHARE_DELETE），
	// CloseHandle 之前 os.Remove 必然失败。
	if err := windows.CloseHandle(h.handle); err != nil {
		return err
	}
	// 不删除锁文件（与 flock 分支同因：unlink 竞态）。
	return nil
}
