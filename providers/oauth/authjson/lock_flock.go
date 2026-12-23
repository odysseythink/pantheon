//go:build !windows

package authjson

import (
	"fmt"
	"os"
	"syscall"
)

// AcquireFileLock 取 <file>.lock 的排它锁，非阻塞：拿不到立即返回错误
// （互斥语义明确，不做静默排队）。锁随 fd 生命周期——持锁进程 kill -9 由
// 内核释放，不会留下死锁文件。
func AcquireFileLock(path string) (LockHandle, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, fmt.Errorf("%w: %v", ErrLockBusy, err)
	}
	return &flockHandle{file: file}, nil
}

type LockHandle interface{ Unlock() error }

type flockHandle struct{ file *os.File }

func (h *flockHandle) Unlock() error {
	defer h.file.Close()
	if err := syscall.Flock(int(h.file.Fd()), syscall.LOCK_UN); err != nil {
		return err
	}
	// 不 unlink：解锁后删文件有 A/C 建、B 锁旧 inode 的经典竞态。锁文件
	// 留存（0o600 空文件），单写者期无影响，多写者期也不依赖删除。
	return nil
}
