// Package authjson — pi 兼容 auth.json 的 revision 信封协议（Mentorion 设计
// §9-B，2026-12-23 定稿）：
//
//	{"revision": N, "updated_at": "...", "providers": {"<id>": credential}}
//
// 互斥用 <file>.lock + AcquireFileLock（flock / LockFileEx），锁住「读→刷新
// →写」全程；写走 WriteEnvelopeAtomic（fsync + 0o600 + rename + 目录
// fsync）。一期单写者（backend 直连文件），flock+revision 为多写者预留。
package authjson

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/odysseythink/pantheon/providers/oauth"
)

// Credential 复用 oauth 包的 wire 形态（JSON tags 逐字一致）。
type Credential = oauth.Credential

// Envelope 是 auth.json 的磁盘信封。Revision 由 WriteEnvelopeAtomic 自增。
type Envelope struct {
	Revision  int64                 `json:"revision"`
	UpdatedAt string                `json:"updated_at"`
	Providers map[string]Credential `json:"providers"`
}

// ReadEnvelope 读信封。旧格式（扁平 map 或 legacy wrapped {version,
// providers}）继续可读，就地包成 Revision=1 的内存信封；磁盘不动（迁移写
// 回走 MigrateLegacyFile，读侧不偷偷写盘）。
func ReadEnvelope(path string) (*Envelope, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var probe struct {
		Revision  *int64                     `json:"revision"`
		Version   json.Number                `json:"version"`
		Providers map[string]Credential      `json:"providers"`
		Flat      map[string]json.RawMessage `json:"-"`
	}
	probe.Flat = map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &probe.Flat); err != nil {
		return nil, fmt.Errorf("auth.json: %w", err)
	}
	// 新信封：带 revision 头。
	if probe.Flat["revision"] != nil {
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, fmt.Errorf("auth.json envelope: %w", err)
		}
		if env.Providers == nil {
			env.Providers = map[string]Credential{}
		}
		return &env, nil
	}
	// legacy wrapped：{"version": N, "providers": {...}}。
	if probe.Flat["providers"] != nil {
		var wrapped struct {
			Providers map[string]Credential `json:"providers"`
		}
		if err := json.Unmarshal(raw, &wrapped); err != nil {
			return nil, fmt.Errorf("auth.json legacy wrapped: %w", err)
		}
		return &Envelope{Revision: 1, Providers: orEmpty(wrapped.Providers)}, nil
	}
	// 旧扁平：{"<providerID>": credential, ...}。
	flat := map[string]Credential{}
	for id, item := range probe.Flat {
		var cred Credential
		if err := json.Unmarshal(item, &cred); err != nil {
			return nil, fmt.Errorf("auth.json provider %s: %w", id, err)
		}
		flat[id] = cred
	}
	return &Envelope{Revision: 1, Providers: flat}, nil
}

// MigrateLegacyFile 把旧格式 auth.json 包装成 Revision=1 信封并原子写回；
// 已是信封的文件幂等跳过。
func MigrateLegacyFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var probe struct {
		Revision *int64 `json:"revision"`
	}
	if err := json.Unmarshal(raw, &probe); err == nil && probe.Revision != nil {
		return nil // 已是信封
	}
	env, err := ReadEnvelope(path)
	if err != nil {
		return err
	}
	// §9-B-6：首次包装落 revision=1（WriteEnvelopeAtomic 自增，先归零）。
	env.Revision = 0
	return WriteEnvelopeAtomic(path, env)
}

// WriteEnvelopeAtomic 自增 revision、盖时间戳，然后 fsync + 0o600 + rename +
// 目录 fsync（修旧 writeFileAtomic 的 0o644/无 fsync——半截文件与权限过宽
// 都是凭据事故面）。崩溃窗口接受重试（§9-B-5）：原子改名保证要么旧文件要么
// 完整新文件。
func WriteEnvelopeAtomic(path string, env *Envelope) error {
	env.Revision++
	env.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	dir := filepath.Dir(path)
	temp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(raw); err != nil {
		file.Close()
		os.Remove(temp)
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		os.Remove(temp)
		return err
	}
	if err := file.Close(); err != nil {
		os.Remove(temp)
		return err
	}
	if err := os.Chmod(temp, 0o600); err != nil {
		os.Remove(temp)
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		os.Remove(temp)
		return err
	}
	syncDir(dir)
	return nil
}

func orEmpty(m map[string]Credential) map[string]Credential {
	if m == nil {
		return map[string]Credential{}
	}
	return m
}
