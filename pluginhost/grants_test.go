package pluginhost

import (
	"os"
	"path/filepath"
	"testing"
)

func grantsPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "grants", "grants.json")
}

func TestGrantsConsentPersists(t *testing.T) {
	file := grantsPath(t)
	g := NewGrants(file, false)
	if err := g.Consent("acme/flash", []string{"native", "network:api.example.com"}); err != nil {
		t.Fatalf("consent: %v", err)
	}
	// 新开实例重读文件：决策持久。
	reopened := NewGrants(file, false)
	grant, ok := reopened.Snapshot("acme/flash")
	if !ok {
		t.Fatal("grant missing after reopen")
	}
	if !grant.Enabled || len(grant.Allowed) != 2 {
		t.Fatalf("grant = %+v", grant)
	}
	// 并集去重排序：再次 consent 不产生重复。
	if err := g.Consent("acme/flash", []string{"native"}); err != nil {
		t.Fatalf("consent 2: %v", err)
	}
	grant, _ = g.Snapshot("acme/flash")
	if len(grant.Allowed) != 2 || grant.Allowed[0] != "native" {
		t.Fatalf("allowed after merge = %v", grant.Allowed)
	}
}

func TestGrantsEveryProjectAndForget(t *testing.T) {
	g := NewGrants(grantsPath(t), false)
	if err := g.Consent("acme/flash", []string{"native"}); err != nil {
		t.Fatalf("consent: %v", err)
	}
	if err := g.SetEveryProject("acme/flash", true); err != nil {
		t.Fatalf("everyProject: %v", err)
	}
	grant, _ := g.Snapshot("acme/flash")
	if grant.EveryProject == nil || !*grant.EveryProject || len(grant.Allowed) != 1 {
		t.Fatalf("grant = %+v", grant)
	}
	if err := g.Forget("acme/flash"); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if _, ok := g.Snapshot("acme/flash"); ok {
		t.Fatal("grant must be gone")
	}
	// forget 不存在的插件不报错。
	if err := g.Forget("nope/nope"); err != nil {
		t.Fatalf("forget missing: %v", err)
	}
}

func TestGrantsUpgradeMergesInstalled(t *testing.T) {
	file := grantsPath(t)
	// 手写 schema 1 旧文件触发 upgrade 路径。
	old := `{"schema":1,"plugins":{"acme/flash":{"enabled":false,"allowed":["old.cap"]}}}`
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	g := NewGrants(file, false)
	if err := g.Upgrade(map[string][]string{"acme/flash": {"native", "sessions", "new.cap"}}); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	grant, _ := g.Snapshot("acme/flash")
	// 关停保持 off；sessions 不补；其余并集排序。
	if grant.Enabled {
		t.Fatalf("disabled plugin must stay off: %+v", grant)
	}
	want := []string{"native", "new.cap", "old.cap"}
	if len(grant.Allowed) != len(want) {
		t.Fatalf("allowed = %v", grant.Allowed)
	}
	for i := range want {
		if grant.Allowed[i] != want[i] {
			t.Fatalf("allowed[%d] = %q, want %q", i, grant.Allowed[i], want[i])
		}
	}
}

// Review-fix（终审 Important 1）：瞬时读错误（EIO/权限抖动）不得把健康
// 文件的既有授权读成空态再落盘覆盖——写操作报错中止、内存态保留；文件
// 缺失或 JSON 损坏仍读作空（Node 语义，见 TestGrantsCorruptFileKeepsState）。
func TestGrantsTransientReadErrorKeepsGrants(t *testing.T) {
	file := grantsPath(t)
	g := NewGrants(file, false)
	if err := g.Consent("acme/flash", []string{"native"}); err != nil {
		t.Fatalf("consent: %v", err)
	}
	if err := os.Chmod(file, 0o000); err != nil {
		t.Skipf("chmod unavailable: %v", err)
	}
	if err := g.Consent("other/plugin", []string{"native"}); err == nil {
		t.Fatal("transient read error must abort the write")
	}
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.Snapshot("acme/flash"); !ok {
		t.Fatal("existing grant must survive a transient read error")
	}
}

func TestGrantsCorruptFileKeepsState(t *testing.T) {
	file := grantsPath(t)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	// 先落一份好文件，再写半截。
	g := NewGrants(file, false)
	if err := g.Consent("acme/flash", []string{"native"}); err != nil {
		t.Fatalf("consent: %v", err)
	}
	if err := os.WriteFile(file, []byte(`{"schema":3,"plugins":{"ac`), 0o644); err != nil {
		t.Fatal(err)
	}
	// 坏 JSON 读作空（对齐 Node/源码 load 语义），consent 后重写完整状态。
	reopened := NewGrants(file, false)
	if err := reopened.Consent("other/plugin", []string{"native"}); err != nil {
		t.Fatalf("consent after corrupt: %v", err)
	}
	if _, ok := reopened.Snapshot("acme/flash"); ok {
		t.Fatal("corrupt file must read as empty (documented behavior)")
	}
	if _, ok := reopened.Snapshot("other/plugin"); !ok {
		t.Fatal("new grant must persist")
	}
}

// safeMode 门控在源码里是调用方职责（plugin(id) 返回原始 grant），本包不重
// 造——保真不搬该行为。
