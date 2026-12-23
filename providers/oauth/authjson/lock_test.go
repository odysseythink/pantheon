package authjson

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestLockMutualExclusion：持锁期间第二次 acquire 立即失败（§9-B 判据 a 的
// 机制半边：互斥存在，恰好一个写者）。
func TestLockMutualExclusion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json.lock")
	handle, err := AcquireFileLock(path)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, err := AcquireFileLock(path); err == nil {
		t.Fatal("second acquire on held lock should fail")
	}
	if err := handle.Unlock(); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	again, err := AcquireFileLock(path)
	if err != nil {
		t.Fatalf("reacquire after unlock: %v", err)
	}
	_ = again.Unlock()
}

// TestLockSurvivesKilledHolder：持锁进程 kill -9 后另一进程能取锁
// （§9-B 判据 c：flock 随 fd 释放，崩溃不留下死锁）。子进程经
// TestLockChildMode 入口取锁后 os.Exit(1)（故意不 Unlock）。
func TestLockSurvivesKilledHolder(t *testing.T) {
	if os.Getenv("AUTHJSON_LOCK_CHILD") != "" {
		// 子进程分支：取锁、写标记文件、硬退出。
		path := os.Getenv("AUTHJSON_LOCK_PATH")
		handle, err := AcquireFileLock(path)
		if err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv("AUTHJSON_LOCK_MARKER"), []byte("held"), 0o644); err != nil {
			os.Exit(3)
		}
		_ = handle // 不 Unlock
		os.Exit(1)
	}

	path := filepath.Join(t.TempDir(), "auth.json.lock")
	marker := filepath.Join(t.TempDir(), "marker")
	cmd := exec.Command(os.Args[0], "-test.run", "TestLockSurvivesKilledHolder", "-test.v")
	cmd.Env = append(os.Environ(),
		"AUTHJSON_LOCK_CHILD=1",
		"AUTHJSON_LOCK_PATH="+path,
		"AUTHJSON_LOCK_MARKER="+marker,
	)
	if err := cmd.Run(); err == nil {
		t.Fatal("child should exit non-zero (killed-holder simulation)")
	}
	// 等子进程确实持过锁。
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child never acquired the lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// 父进程取锁应立即成功。
	handle, err := AcquireFileLock(path)
	if err != nil {
		t.Fatalf("acquire after killed holder: %v", err)
	}
	_ = handle.Unlock()
}
