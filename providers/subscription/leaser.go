package subscription

import (
	"context"
	"errors"
)

// Lease 是一次派发的租约：token 只在此处拿；Done 在租约被失效（epoch/
// revision 变更、后台开关关闭、断开订阅）时关闭——在途流以它中止；
// Release 在调用结束时归还登记。
type Lease struct {
	AccessToken string
	Done        <-chan struct{}
	Release     func()
}

// Leaser 租约契约（Mentorion 设计 §3）：机制在本包，语义（准入裁决、
// admission scope 登记、后台开关、按 scope 失效）由 backend subsgateway
// 实现（§4 计划）。
type Leaser interface {
	// Lease 返回可用凭据与准入裁决；拒绝（后台开关关闭、无可用凭据）时
	// 返回错误，包装器原样上抛、不发 HTTP。
	Lease(ctx context.Context, provider, model, purpose string) (*Lease, error)
}

// ErrBackgroundDisabled：provider 的后台使用开关关闭（后台派发被准入拒绝
// 的标准原因；用户文案映射在 backend）。
var ErrBackgroundDisabled = errors.New("subscription: background use disabled")
