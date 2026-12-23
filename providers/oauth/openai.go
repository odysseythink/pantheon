package oauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// OpenAI (Sign in with ChatGPT) 流程描述符。对齐 pi-ai openai-chatgpt.js：
// 动态客户端（授权回调带回落 client_id，必须存进凭据——刷新时要用）。

const (
	OpenAIAuthClientID      = "dynamic_agent_client"
	OpenAIAuthorizeEndpoint = "https://auth.openai.com/api/accounts/authorize"
	OpenAICallbackPort      = 1455
	OpenAICallbackPath      = "/auth/callback"
	OpenAIResource          = "https://api.openai.com/v1"
	OpenAIDirectTokenScope  = "chatgpt.tokens.use.direct"
	OpenAIScope             = "openid profile email offline_access resource.invoke " + OpenAIDirectTokenScope
)

// OpenAIAuthorizeURLFor 构造授权跳转 URL。deviceID 由调用方提供（与 pi CLI
// 共用 <agentDir>/settings.json 的 deviceId 是存储语义，不进本包）；nonce
// 在此生成。ext_agent_host_id 上报 urn:uuid:<小写 deviceID>。
func OpenAIAuthorizeURLFor(redirectURI, challenge, state, deviceID string) (string, error) {
	nonceRaw := make([]byte, 24)
	if _, err := rand.Read(nonceRaw); err != nil {
		// nonce 不可复用常量（重放面）——系统熵源故障直接让登录失败。
		return "", fmt.Errorf("generate oauth nonce: %w", err)
	}
	params := url.Values{
		"client_id":             {OpenAIAuthClientID},
		"agent_name_hint":       {"Pi"},
		"ext_agent_host_id":     {"urn:uuid:" + strings.ToLower(deviceID)},
		"response_type":         {"code"},
		"redirect_uri":          {redirectURI},
		"resource":              {OpenAIResource},
		"scope":                 {OpenAIScope},
		"state":                 {state},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"nonce":                 {base64.RawURLEncoding.EncodeToString(nonceRaw)},
	}
	return OpenAIAuthorizeEndpoint + "?" + params.Encode(), nil
}

// ExchangeOpenAICode 交换授权码。回调 redirect_uri 固定 1455 端口（openai
// 注册流程不给端口回退）。
func (f *Flows) ExchangeOpenAICode(code, verifier, clientID string, parent context.Context) (Credential, error) {
	tokens, err := PostOAuthForm(f.http(), f.openAITokenURL(), url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {fmt.Sprintf("http://127.0.0.1:%d%s", OpenAICallbackPort, OpenAICallbackPath)},
		"resource":      {OpenAIResource},
	}, parent)
	if err != nil {
		if reauth := classifyTokenError(err); errors.Is(reauth, ErrReauthRequired) {
			return Credential{}, reauth
		}
		return Credential{}, err
	}
	if err := grantError(tokens); err != nil {
		return Credential{}, err
	}
	return openAICredentialFromToken(tokens, clientID)
}

// RefreshOpenAIToken 刷新 ChatGPT 订阅 token；凭据必须携带回落 client_id。
func (f *Flows) RefreshOpenAIToken(credential Credential, parent context.Context) (Credential, error) {
	if credential.ClientID == "" {
		return Credential{}, fmt.Errorf("Stored OpenAI OAuth credential does not contain an issued client ID; reconnect ChatGPT")
	}
	tokens, err := PostOAuthForm(f.http(), f.openAITokenURL(), url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {credential.ClientID},
		"refresh_token": {credential.Refresh},
		"resource":      {OpenAIResource},
	}, parent)
	if err != nil {
		return Credential{}, classifyTokenError(err)
	}
	if err := grantError(tokens); err != nil {
		return Credential{}, err
	}
	return openAICredentialFromToken(tokens, credential.ClientID)
}

func openAICredentialFromToken(tokens map[string]any, clientID string) (Credential, error) {
	credential, err := CredentialFromToken(tokens, 3*time.Minute)
	if err != nil {
		return Credential{}, err
	}
	scope, _ := tokens["scope"].(string)
	if !strings.Contains(scope, OpenAIDirectTokenScope) {
		return Credential{}, fmt.Errorf("OpenAI OAuth grant did not include %s", OpenAIDirectTokenScope)
	}
	// 不读 id_token 内容，但把它的存在当作 token 响应契约的一部分。
	if idToken, _ := tokens["id_token"].(string); strings.TrimSpace(idToken) == "" {
		return Credential{}, fmt.Errorf("OpenAI OAuth token response did not contain an ID token")
	}
	credential.ClientID = clientID
	credential.Scopes = strings.Fields(scope)
	return credential, nil
}

func (f *Flows) openAITokenURL() string {
	if f.OpenAITokenURL != "" {
		return f.OpenAITokenURL
	}
	return "https://auth.openai.com/api/accounts/oauth/token"
}
