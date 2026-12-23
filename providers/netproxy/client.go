package netproxy

// client.go — daemon 出网客户端的唯一工厂。

import (
	"net/http"
	"time"
)

// NewClient 是 daemon 侧出网 HTTP 客户端的唯一构造点：Transport 固定为共享的
// Transport()（手动覆盖 → 环境变量 → 系统代理三级决策），timeout <= 0 表示不设
// 客户端级超时，由调用方 ctx 控制（音频流式生成这类长任务需要）。
//
// 别再写 `&http.Client{...}` 或 http.DefaultClient：默认 Transport 只认进程环境
// 变量，Electron 拉起的后端通常没有 HTTPS_PROXY，受限网络下会静默直连失败，
// 症状是「服务商挂了」，实际是本机没走代理（见包注释）。
//
// 需要 CheckRedirect 这类请求策略时，改返回值的字段（策略是调用方语义），
// 但不要替换 Transport 本身。
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{Transport: Transport(), Timeout: timeout}
}
