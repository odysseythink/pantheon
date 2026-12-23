package authjson

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquireFileLockBusySentinel(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "auth.json.lock")
	h1, err := AcquireFileLock(lockPath)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer func() { _ = h1.Unlock() }()

	_, err2 := AcquireFileLock(lockPath)
	if err2 == nil {
		t.Fatal("second acquire while held must fail")
	}
	if !errors.Is(err2, ErrLockBusy) {
		t.Fatalf("errors.Is(err2, ErrLockBusy) = false, err2 = %v", err2)
	}
	if !strings.HasPrefix(err2.Error(), "auth lock busy:") {
		t.Fatalf("busy message changed: %q", err2.Error())
	}

	if err := h1.Unlock(); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	h3, err := AcquireFileLock(lockPath)
	if err != nil {
		t.Fatalf("acquire after unlock: %v", err)
	}
	defer func() { _ = h3.Unlock() }()
	if errors.Is(err, ErrLockBusy) {
		t.Fatal("successful acquire must not report ErrLockBusy")
	}
}
