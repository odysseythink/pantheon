package oauth

import "context"

// CredentialStore 是订阅凭据存储的契约（Mentorion 设计 §3 + §9-B）。接口
// 在 pantheon，语义由 backend 实现（SQLite + auth.json，一期单写者）。
//
// 一致性协议（§9-B）：auth.json 是 revision 信封（providers/oauth/authjson
// 提供协议件）；实现方在首次接管存储时必须显式调 authjson.MigrateLegacyFile
// （读侧不偷偷写盘是既定语义，旧格式不会自行落盘迁移）；RefreshExclusive 用文件锁包住「读→刷新→写」全程，是刷新
// 的唯一入口——并发刷新恰好一个发网络请求、轮换后旧 refresh token 不覆盖
// 新 access、revision 单调，这三条判据在 backend 实现的表驱动测试里钉死。
type CredentialStore interface {
	Save(ctx context.Context, providerID string, cred Credential) error
	Load(ctx context.Context, providerID string) (Credential, bool, error)
	List(ctx context.Context) (map[string]Credential, error)
	Delete(ctx context.Context, providerID string) error

	// RefreshExclusive 在排它锁内执行 fn；fn 经 CredentialTx 读旧凭据、
	// 写回新凭据（写回自增 revision）。锁中途崩溃无恢复路径：原子写保证
	// 不出现半截文件，下次调用重试；refresh token 被上游轮换且本地持旧值
	// 时刷新失败走重新授权（已知限制，§9-B-5 明示）。
	RefreshExclusive(ctx context.Context, fn func(tx CredentialTx) error) error
}

// CredentialTx 是 RefreshExclusive 锁内的事务视图。
type CredentialTx interface {
	Get(providerID string) (Credential, bool, error)
	Put(providerID string, cred Credential) error
}
