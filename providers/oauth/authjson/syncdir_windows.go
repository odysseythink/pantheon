//go:build windows

package authjson

// syncDir：Windows 目录 fsync 需要目录句柄的 FILE_FLAG_BACKUP_SEMANTICS，
// os.Open 拿不到可用句柄——rename 在 NTFS 上经元数据日志已保序，省略。
func syncDir(dir string) {}
