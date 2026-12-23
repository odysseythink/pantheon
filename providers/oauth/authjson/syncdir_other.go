//go:build !windows

package authjson

import "os"

// syncDir fsync 父目录，让 rename 落盘（原子性到文件系统层）。不支持的
// 文件系统（部分挂载）忽略错误。
func syncDir(dir string) {
	handle, err := os.Open(dir)
	if err != nil {
		return
	}
	defer handle.Close()
	_ = handle.Sync()
}
