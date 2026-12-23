package oauth

import (
	"fmt"
	"time"
)

// ProviderID：内置 provider 标识（对齐 pi-ai 的 oauth provider 命名）。
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
)

// Credential 是落盘凭据的 wire 形态。JSON tags 必须逐字保持——auth.json
// 与 pi CLI 共享（type=oauth, access, refresh, expires[, clientId, scopes]）。
type Credential struct {
	Type     string   `json:"type"`               // api_key | oauth
	Key      string   `json:"key,omitempty"`
	Access   string   `json:"access,omitempty"`
	Refresh  string   `json:"refresh,omitempty"`
	Expires  int64    `json:"expires,omitempty"`  // UnixMilli，已扣提前量
	ClientID string   `json:"clientId,omitempty"` // openai 动态客户端（刷新必需）
	Scopes   []string `json:"scopes,omitempty"`
}

// CredentialFromToken 组装 OAuth 凭据。expires 预扣提前量 margin
// （anthropic 5 分钟、openai 3 分钟）——请求永远不拿快到期的 token 起跑。
func CredentialFromToken(tokens map[string]any, margin time.Duration) (Credential, error) {
	access, _ := tokens["access_token"].(string)
	refresh, _ := tokens["refresh_token"].(string)
	expiresIn, _ := tokens["expires_in"].(float64)
	if access == "" || refresh == "" || expiresIn <= 0 {
		return Credential{}, fmt.Errorf("token response missing access_token/refresh_token/expires_in")
	}
	return Credential{
		Type:    "oauth",
		Access:  access,
		Refresh: refresh,
		Expires: time.Now().Add(time.Duration(expiresIn*float64(time.Second)) - margin).UnixMilli(),
	}, nil
}
