package oauth

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/odysseythink/pantheon/providers/netproxy"
)

// ErrReauthRequired：凭据被上游拒绝（401/403 或 invalid_grant/invalid_client）
// ——本地值已失效（典型：上游轮换了 refresh token），调用方应提示重新授权，
// 而不是重试。errors.Is 判定。
var ErrReauthRequired = errors.New("oauth: re-authorization required")

// HTTPError 是 token 端点非 2xx 的结构化错误，供 flows 做重授权分类。
type HTTPError struct {
	Status int
	URL    string
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("HTTP request failed. status=%d; url=%s; body=%s", e.Status, e.URL, e.Body)
}

// Flows 承载 provider 流程的可替换接缝：token 端点 URL（httptest 用）与
// HTTP client（默认 netproxy，令牌端点在公网受限网络下必须走代理工厂）。
// 生产方用 DefaultFlows()；编排层（AuthManager 等）持有 *Flows。
type Flows struct {
	AnthropicTokenURL string
	OpenAITokenURL    string
	HTTP              *http.Client
}

// DefaultFlows 返回生产配置（真实 token 端点 + netproxy client）。
func DefaultFlows() *Flows {
	return &Flows{
		AnthropicTokenURL: "https://platform.claude.com/v1/oauth/token",
		OpenAITokenURL:    "https://auth.openai.com/api/accounts/oauth/token",
		HTTP:              netproxy.NewClient(0),
	}
}

func (f *Flows) http() *http.Client {
	if f.HTTP != nil {
		return f.HTTP
	}
	return netproxy.NewClient(0)
}

// classifyTokenError 把 token 端点失败归一为 ErrReauthRequired（上游明确
// 拒绝凭据）或原样错误（网络等——不哄骗重试语义）。
func classifyTokenError(err error) error {
	var he *HTTPError
	if errors.As(err, &he) && (he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden) {
		return fmt.Errorf("%w: %v", ErrReauthRequired, err)
	}
	return err
}

// grantError 检查 200 响应体里的 OAuth error 字段（RFC 6749 §5.2——
// invalid_grant/invalid_client 也可能配 200，按凭据失效归类）。
func grantError(tokens map[string]any) error {
	if code, _ := tokens["error"].(string); code == "invalid_grant" || code == "invalid_client" {
		return fmt.Errorf("%w: %s", ErrReauthRequired, strings.TrimSpace(code))
	}
	return nil
}
