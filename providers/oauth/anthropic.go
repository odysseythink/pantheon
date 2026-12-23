package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"
)

// Anthropic (Claude Pro/Max) 流程描述符。对齐 pi-ai auth/oauth/anthropic.js。

const (
	// AnthropicClientID 与 pi-ai 的 atob 同值。
	AnthropicClientID          = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	AnthropicAuthorizeEndpoint = "https://claude.ai/oauth/authorize"
	AnthropicCallbackPort      = 53692
	AnthropicCallbackPath      = "/callback"
	AnthropicScopes            = "org:create_api_key user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload"
	AnthropicCopyCodeURI       = "https://platform.claude.com/oauth/code/callback"
)

// AnthropicAuthorizeURL 构造授权跳转 URL（PKCE S256）。
func AnthropicAuthorizeURL(redirectURI, challenge, state string) string {
	params := url.Values{
		"code":                  {"true"},
		"client_id":             {AnthropicClientID},
		"response_type":         {"code"},
		"redirect_uri":          {redirectURI},
		"scope":                 {AnthropicScopes},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {state},
	}
	return AnthropicAuthorizeEndpoint + "?" + params.Encode()
}

// ExchangeAnthropicCode 用授权码换凭据（5 分钟过期提前量）。
func (f *Flows) ExchangeAnthropicCode(code, state, verifier, redirectURI string, parent context.Context) (Credential, error) {
	tokenURL := f.anthropicTokenURL()
	raw, err := PostOAuthJSON(f.http(), tokenURL, map[string]any{
		"grant_type":    "authorization_code",
		"client_id":     AnthropicClientID,
		"code":          code,
		"state":         state,
		"redirect_uri":  redirectURI,
		"code_verifier": verifier,
	}, parent)
	if err != nil {
		if reauth := classifyTokenError(err); errors.Is(reauth, ErrReauthRequired) {
			return Credential{}, reauth
		}
		return Credential{}, fmt.Errorf("Token exchange request failed. url=%s; redirect_uri=%s; details=%v", tokenURL, redirectURI, err)
	}
	var tokens map[string]any
	if err := json.Unmarshal(raw, &tokens); err != nil {
		return Credential{}, fmt.Errorf("Token exchange returned invalid JSON. url=%s; body=%s", tokenURL, string(raw))
	}
	if err := grantError(tokens); err != nil {
		return Credential{}, err
	}
	return CredentialFromToken(tokens, 5*time.Minute)
}

// RefreshAnthropicToken 刷新 Claude 订阅 token。
func (f *Flows) RefreshAnthropicToken(refreshToken string, parent context.Context) (Credential, error) {
	tokenURL := f.anthropicTokenURL()
	raw, err := PostOAuthJSON(f.http(), tokenURL, map[string]any{
		"grant_type":    "refresh_token",
		"client_id":     AnthropicClientID,
		"refresh_token": refreshToken,
	}, parent)
	if err != nil {
		if reauth := classifyTokenError(err); errors.Is(reauth, ErrReauthRequired) {
			return Credential{}, reauth
		}
		return Credential{}, fmt.Errorf("Anthropic token refresh request failed. url=%s; details=%v", tokenURL, err)
	}
	var tokens map[string]any
	if err := json.Unmarshal(raw, &tokens); err != nil {
		return Credential{}, fmt.Errorf("Anthropic token refresh returned invalid JSON. url=%s; body=%s", tokenURL, string(raw))
	}
	if err := grantError(tokens); err != nil {
		return Credential{}, err
	}
	return CredentialFromToken(tokens, 5*time.Minute)
}

func (f *Flows) anthropicTokenURL() string {
	if f.AnthropicTokenURL != "" {
		return f.AnthropicTokenURL
	}
	return "https://platform.claude.com/v1/oauth/token"
}
