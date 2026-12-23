package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestAnthropicAuthorizeURL：授权 URL 参数齐全（S256、code=true）。
func TestAnthropicAuthorizeURL(t *testing.T) {
	raw := AnthropicAuthorizeURL("http://localhost:53692/callback", "challenge-x", "state-x")
	if !strings.HasPrefix(raw, AnthropicAuthorizeEndpoint+"?") {
		t.Fatalf("url = %s", raw)
	}
	parsed := mustQuery(t, raw)
	for key, want := range map[string]string{
		"code":                  "true",
		"client_id":             AnthropicClientID,
		"response_type":         "code",
		"redirect_uri":          "http://localhost:53692/callback",
		"code_challenge":        "challenge-x",
		"code_challenge_method": "S256",
		"state":                 "state-x",
	} {
		if got := parsed.Get(key); got != want {
			t.Fatalf("param %s = %q, want %q", key, got, want)
		}
	}
}

// TestAnthropicExchangeAndRefresh：httptest token 端点断言请求体与凭据组装；
// 401 → ErrReauthRequired（Review Focus 3：上游轮换后旧 refresh token 不进
// 重试循环，直接判重新授权）。
func TestAnthropicExchangeAndRefresh(t *testing.T) {
	var lastForm map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/expired" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&lastForm); err != nil {
			t.Errorf("bad form: %v", err)
		}
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600}`))
	}))
	defer server.Close()

	flows := &Flows{AnthropicTokenURL: server.URL, HTTP: server.Client()}

	cred, err := flows.ExchangeAnthropicCode("code1", "state1", "verifier1", "http://localhost:53692/callback", context.Background())
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if lastForm["grant_type"] != "authorization_code" || lastForm["code"] != "code1" ||
		lastForm["state"] != "state1" || lastForm["code_verifier"] != "verifier1" ||
		lastForm["redirect_uri"] != "http://localhost:53692/callback" ||
		lastForm["client_id"] != AnthropicClientID {
		t.Fatalf("exchange form = %+v", lastForm)
	}
	if cred.Access != "at" || cred.Refresh != "rt" {
		t.Fatalf("cred = %+v", cred)
	}
	want := time.Now().Add(time.Hour - 5*time.Minute).UnixMilli()
	if diff := cred.Expires - want; diff < -2000 || diff > 2000 {
		t.Fatalf("expires %d not ~%d", cred.Expires, want)
	}

	cred, err = flows.RefreshAnthropicToken("rt-old", context.Background())
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if lastForm["grant_type"] != "refresh_token" || lastForm["refresh_token"] != "rt-old" ||
		lastForm["client_id"] != AnthropicClientID {
		t.Fatalf("refresh form = %+v", lastForm)
	}

	if _, err := flows.RefreshAnthropicToken("rt-old", context.Background()); err == nil {
		// 复用 server：打 /expired 路径的便捷句柄
		_ = err
	}
	expired := &Flows{AnthropicTokenURL: server.URL + "/expired", HTTP: server.Client()}
	_, err = expired.RefreshAnthropicToken("rt-old", context.Background())
	if !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("401 refresh err = %v, want ErrReauthRequired", err)
	}
}

// TestNewCallbackPortInUse：端口占用时报错（Review Focus 1 的机制半边；
// 用户文案点名 Codex CLI 属编排层，Task 4 保留）。
func TestNewCallbackPortInUse(t *testing.T) {
	first, err := NewCallback("x", "s", "127.0.0.1", 0, "/callback", "localhost", context.Background())
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	defer func() { _ = first.Close() }()

	parsed, err := url.Parse(first.RedirectURI())
	if err != nil {
		t.Fatalf("redirect uri: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("port parse: %v", err)
	}
	if _, err := NewCallback("x", "s", "127.0.0.1", port, "/callback", "localhost", context.Background()); err == nil {
		t.Fatal("second bind on occupied port should fail")
	}
}
