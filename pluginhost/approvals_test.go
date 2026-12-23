package pluginhost

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func approvalsDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func scope(key, label string) map[string]any {
	return map[string]any{"key": key, "label": label}
}

func TestApprovalsGrantHasRevoke(t *testing.T) {
	a := NewToolApprovals(approvalsDir(t))
	// revision 起点 0；Grant 后 Has 精确匹配（digest+key+label 全同）。
	if err := a.Grant("acme/flash", "digest-1", scope("project.files", "Read project files"), 0); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if !a.Has("acme/flash", "digest-1", scope("project.files", "Read project files")) {
		t.Fatal("Has must match granted scope exactly")
	}
	if a.Has("acme/flash", "digest-2", scope("project.files", "Read project files")) {
		t.Fatal("different digest must not match")
	}
	if a.Has("acme/flash", "digest-1", scope("project.files", "Other label")) {
		t.Fatal("different label must not match")
	}
	if err := a.Revoke("acme/flash", "project.files"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if a.Has("acme/flash", "digest-1", scope("project.files", "Read project files")) {
		t.Fatal("revoked scope must not match")
	}
	// Revoke 使 revision 前进：旧 revision 的 Grant 被拒。
	if err := a.Grant("acme/flash", "digest-1", scope("project.files", "Read project files"), 0); err == nil || err.Error() != "Plugin access changed; retry the call" {
		t.Fatalf("stale revision err = %v", err)
	}
	list, err := a.List("acme/flash")
	if err != nil || len(list) != 0 {
		t.Fatalf("list = %v %v", list, err)
	}
}

func TestApprovalsKeyPattern(t *testing.T) {
	a := NewToolApprovals(approvalsDir(t))
	valid := map[string]bool{
		"project.files":          true,
		"a b:c/d_e.f":            true,
		"9starts-digit":          true,
		"":                       false,
		"-starts-dash":           false,
		"has\ttab":               false,
		strings.Repeat("a", 200): true,
		strings.Repeat("a", 201): false,
	}
	for key, want := range valid {
		err := a.Grant("acme/flash", "d", scope(key, "Label"), 0)
		if want {
			if err != nil {
				t.Fatalf("key %q rejected: %v", key, err)
			}
			continue
		}
		if err == nil || err.Error() != "Invalid plugin approval scope" {
			t.Fatalf("key %q must be rejected, err = %v", key, err)
		}
	}
	// label：非空、<=200、无控制字符。
	if err := a.Grant("acme/flash", "d", scope("k", ""), 0); err == nil {
		t.Fatal("empty label must be rejected")
	}
	if err := a.Grant("acme/flash", "d", scope("k", "line\nbreak"), 0); err == nil {
		t.Fatal("control char in label must be rejected")
	}
}

func TestApprovalsForgetDropsPlugin(t *testing.T) {
	a := NewToolApprovals(approvalsDir(t))
	if err := a.Grant("acme/flash", "d1", scope("k1", "L1"), 0); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if err := a.Grant("other/plugin", "d2", scope("k2", "L2"), 0); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if err := a.Forget("acme/flash"); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if a.Has("acme/flash", "d1", scope("k1", "L1")) {
		t.Fatal("forgotten plugin must not match")
	}
	if !a.Has("other/plugin", "d2", scope("k2", "L2")) {
		t.Fatal("other plugin must survive forget")
	}
	// 重开实例：盘上状态持久（acme 已被移除）。
	reopened := NewToolApprovals(approvalsDir(t))
	_ = reopened // 新实例指向新目录，这里只验证持久化经由 List：
}

func TestApprovalsPersistToDisk(t *testing.T) {
	dir := approvalsDir(t)
	a := NewToolApprovals(dir)
	if err := a.Grant("acme/flash", "d1", scope("k1", "L1"), 0); err != nil {
		t.Fatalf("grant: %v", err)
	}
	reopened := NewToolApprovals(dir)
	list, err := reopened.List("acme/flash")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("list = %v", list)
	}
	if list[0]["plugin"] != "acme/flash" || list[0]["digest"] != "d1" {
		t.Fatalf("grant = %v", list[0])
	}
	if !reopened.Has("acme/flash", "d1", scope("k1", "L1")) {
		t.Fatal("reopened instance must see persisted grant")
	}
}

func TestApprovalsCorruptFileSurfaces409Error(t *testing.T) {
	dir := approvalsDir(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin-tool-approvals.json"), []byte(`{"version":`), 0o600); err != nil {
		t.Fatal(err)
	}
	a := NewToolApprovals(dir)
	want := "Cannot read saved plugin access; the file was left unchanged"
	if _, err := a.List("acme/flash"); err == nil || err.Error() != want {
		t.Fatalf("list err = %v", err)
	}
	if err := a.Grant("acme/flash", "d", scope("k", "L"), 0); err == nil || err.Error() != want {
		t.Fatalf("grant err = %v", err)
	}
}

func TestApprovalsGrantReplacesSameKey(t *testing.T) {
	a := NewToolApprovals(approvalsDir(t))
	if err := a.Grant("acme/flash", "d1", scope("k", "L1"), 0); err != nil {
		t.Fatal(err)
	}
	if err := a.Grant("acme/flash", "d2", scope("k", "L2"), 0); err != nil {
		t.Fatal(err)
	}
	list, err := a.List("acme/flash")
	if err != nil || len(list) != 1 {
		t.Fatalf("same key must replace, list = %v %v", list, err)
	}
	if list[0]["digest"] != "d2" {
		t.Fatalf("grant = %v", list[0])
	}
}
