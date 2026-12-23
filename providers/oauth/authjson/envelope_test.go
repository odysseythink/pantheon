package authjson

import (
	"os"
	"path/filepath"
	"testing"
)

const legacyFlat = `{
  "anthropic": {"type": "oauth", "access": "a1", "refresh": "r1", "expires": 1700000000000},
  "openai": {"type": "oauth", "access": "a2", "refresh": "r2", "expires": 1700000000000, "clientId": "c2"}
}`

// TestMigrateLegacyFlatFile：旧扁平 auth.json → revision=1 信封原子写回，
// providers 完整、旧格式继续可读（Review Focus 4 / §9-B-6）。
func TestMigrateLegacyFlatFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte(legacyFlat), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacyFile(path); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	env, err := ReadEnvelope(path)
	if err != nil {
		t.Fatalf("read migrated: %v", err)
	}
	if env.Revision != 1 {
		t.Fatalf("revision = %d, want 1", env.Revision)
	}
	if len(env.Providers) != 2 || env.Providers["anthropic"].Access != "a1" || env.Providers["openai"].ClientID != "c2" {
		t.Fatalf("providers = %+v", env.Providers)
	}
	// 已是信封的文件迁移为幂等。
	if err := MigrateLegacyFile(path); err != nil {
		t.Fatalf("migrate twice: %v", err)
	}
	env2, err := ReadEnvelope(path)
	if err != nil || env2.Revision != 1 {
		t.Fatalf("after idempotent migrate: rev=%d err=%v", env2.Revision, err)
	}
}

// TestMigrateLegacyWrappedFile：legacy wrapped {version, providers} 同样可迁。
func TestMigrateLegacyWrappedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	wrapped := `{"version": 1, "providers": {"anthropic": {"type": "oauth", "access": "a", "refresh": "r", "expires": 1}}}`
	if err := os.WriteFile(path, []byte(wrapped), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacyFile(path); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	env, err := ReadEnvelope(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if env.Revision != 1 || env.Providers["anthropic"].Refresh != "r" {
		t.Fatalf("env = %+v", env)
	}
}

// TestRevisionMonotonic：连续写 revision 单调递增。
func TestRevisionMonotonic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := MigrateLegacyFile(path); err != nil {
		if werr := os.WriteFile(path, []byte("{}"), 0o644); werr != nil {
			t.Fatal(werr)
		}
		if err := MigrateLegacyFile(path); err != nil {
			t.Fatalf("migrate empty: %v", err)
		}
	}
	env, err := ReadEnvelope(path)
	if err != nil {
		t.Fatal(err)
	}
	env.Providers["openai"] = testCred("x")
	if err := WriteEnvelopeAtomic(path, env); err != nil {
		t.Fatalf("write1: %v", err)
	}
	env, err = ReadEnvelope(path)
	if err != nil {
		t.Fatal(err)
	}
	env.Providers["openai"] = testCred("y")
	if err := WriteEnvelopeAtomic(path, env); err != nil {
		t.Fatalf("write2: %v", err)
	}
	env, err = ReadEnvelope(path)
	if err != nil {
		t.Fatal(err)
	}
	if env.Revision < 3 {
		t.Fatalf("revision = %d, want monotonic >= 3 after migrate + 2 writes", env.Revision)
	}
	if env.Providers["openai"].Access != "y" {
		t.Fatalf("access = %q", env.Providers["openai"].Access)
	}
}

// TestWriteAtomicPermissionsAndDurability：0o600 + 无半截文件（§9-B-4）。
func TestWriteAtomicPermissionsAndDurability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte(`{"revision":5,"updated_at":"","providers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := ReadEnvelope(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvelopeAtomic(path, env); err != nil {
		t.Fatalf("write: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("perm = %o, want 600", perm)
	}
	// 目录里没有残留 temp 文件。
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

// TestReadEnvelopeMigrationOnRead：无 revision 头的文件 ReadEnvelope 就地
// 报告 migrated（迁移写回由 MigrateLegacyFile 完成，读侧不偷偷写盘）。
func TestReadEnvelopeMigrationOnRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte(legacyFlat), 0o644); err != nil {
		t.Fatal(err)
	}
	env, err := ReadEnvelope(path)
	if err != nil {
		t.Fatalf("read legacy: %v", err)
	}
	if env == nil || env.Revision != 1 || len(env.Providers) != 2 {
		t.Fatalf("env = %+v", env)
	}
}

func testCred(access string) Credential {
	return Credential{Type: "oauth", Access: access, Refresh: "r", Expires: 1}
}
