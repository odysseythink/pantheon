package oauth

import (
	"context"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestParseAuthorizationInput 四种输入形态：完整回调 URL / `code#state` /
// 裸 code / `code=...&state=...` query 串。
func TestParseAuthorizationInput(t *testing.T) {
	cases := []struct {
		name  string
		input string
		code  string
		state string
	}{
		{"full callback url", "https://platform.claude.com/oauth/code/callback?code=abc123&state=st9", "abc123", "st9"},
		{"code#state", "abc123#st9", "abc123", "st9"},
		{"bare code", "abc123", "abc123", ""},
		{"query string", "code=abc123&state=st9", "abc123", "st9"},
		{"blank", "  ", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, state := ParseAuthorizationInput(tc.input)
			if code != tc.code || state != tc.state {
				t.Fatalf("got (%q, %q), want (%q, %q)", code, state, tc.code, tc.state)
			}
		})
	}
}

// TestOpenAIManualCallback 校验手工粘贴必须是 origin/path 匹配的完整回调 URL，
// 且带回落 client_id；state 不匹配报错（Review Focus 2 的解析半边）。
func TestOpenAIManualCallback(t *testing.T) {
	const redirectURI = "http://localhost:1455/auth/callback"
	mk := func(query string) string { return redirectURI + "?" + query }

	code, clientID, err := OpenAIManualCallback(mk("code=c1&state=s1&client_id=issued-9"), redirectURI, "s1")
	if err != nil {
		t.Fatalf("valid paste: %v", err)
	}
	if code != "c1" || clientID != "issued-9" {
		t.Fatalf("got (%q, %q)", code, clientID)
	}

	if _, _, err := OpenAIManualCallback("http://evil.example/auth/callback?code=c&state=s&client_id=x", redirectURI, "s1"); err == nil || !strings.Contains(err.Error(), "must start with") {
		t.Fatalf("origin mismatch: err=%v", err)
	}
	if _, _, err := OpenAIManualCallback(mk("code=c1&state=WRONG&client_id=x"), redirectURI, "s1"); err == nil || !strings.Contains(err.Error(), "state mismatch") {
		t.Fatalf("state mismatch: err=%v", err)
	}
	if _, _, err := OpenAIManualCallback(mk("code=c1&state=s1"), redirectURI, "s1"); err == nil || !strings.Contains(err.Error(), "client ID") {
		t.Fatalf("missing client_id: err=%v", err)
	}
	if _, _, err := OpenAIManualCallback(mk("state=s1&client_id=x"), redirectURI, "s1"); err == nil || !strings.Contains(err.Error(), "Missing authorization code") {
		t.Fatalf("missing code: err=%v", err)
	}
	if _, _, err := OpenAIManualCallback(mk("code=c1&state=s1&client_id=x&error=access_denied"), redirectURI, "s1"); err == nil || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("error param: err=%v", err)
	}
}

// TestCallbackLifecycle：正确 state 投递 code、错 state 回 400 且不投递、
// 重复携带 code 回 409、Close 释放端口并投递错误。
func TestCallbackLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cb, err := NewCallback("anthropic", "st9", "127.0.0.1", 0, "/callback", "localhost", ctx)
	if err != nil {
		t.Fatalf("NewCallback: %v", err)
	}
	defer func() { _ = cb.Close() }()

	target, err := url.Parse(cb.RedirectURI())
	if err != nil {
		t.Fatalf("RedirectURI: %v", err)
	}
	if target.Scheme != "http" || target.Path != "/callback" {
		t.Fatalf("redirect uri = %s", cb.RedirectURI())
	}

	// 错 state：400 页面，不投递结果。
	res := httptest.NewRequest("GET", cb.RedirectURI()+"?code=x&state=WRONG", nil)
	rec := httptest.NewRecorder()
	cb.handle(rec, res)
	if rec.Code != 400 {
		t.Fatalf("state mismatch status = %d, want 400", rec.Code)
	}
	select {
	case r := <-cb.Results():
		t.Fatalf("state mismatch delivered %+v", r)
	default:
	}

	// 正确回调：200 + 投递 code。
	res = httptest.NewRequest("GET", cb.RedirectURI()+"?code=good&state=st9", nil)
	rec = httptest.NewRecorder()
	cb.handle(rec, res)
	if rec.Code != 200 {
		t.Fatalf("valid callback status = %d, want 200", rec.Code)
	}
	select {
	case r := <-cb.Results():
		if r.Error != nil {
			t.Fatalf("valid callback delivered error %v", r.Error)
		}
		if r.Query.Get("code") != "good" {
			t.Fatalf("delivered code %q", r.Query.Get("code"))
		}
	default:
		t.Fatal("valid callback not delivered")
	}
	if cb.TakeCode() != "good" {
		t.Fatalf("TakeCode = %q", cb.TakeCode())
	}

	// 重复携带 code：409。
	res = httptest.NewRequest("GET", cb.RedirectURI()+"?code=again&state=st9", nil)
	rec = httptest.NewRecorder()
	cb.handle(rec, res)
	if rec.Code != 409 {
		t.Fatalf("duplicate claim status = %d, want 409", rec.Code)
	}

	// Close：端口释放（重新绑定同端口可行——用 0 端口实例另外验证释放语义）。
	if err := cb.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case r := <-cb.Results():
		if r.Error == nil {
			t.Fatal("Close should deliver an error result")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not deliver")
	}

	// 端口释放：绑定 Close 前的同一端口应成功（OS 释放有毫秒级延迟，轮询）。
	closed, err := url.Parse(cb.RedirectURI())
	if err != nil {
		t.Fatal(err)
	}
	port := 0
	if _, err := fmt.Sscanf(closed.Port(), "%d", &port); err != nil {
		t.Fatalf("port parse: %v", err)
	}
	var probe *Callback
	deadline := time.Now().Add(2 * time.Second)
	for {
		probe, err = NewCallback("x", "s", "127.0.0.1", port, "/callback", "localhost", context.Background())
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("port not released after Close: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = probe.Close()
}

// TestCallbackErrorParam：provider 报错回调（error 参数）投递结构化错误。
func TestCallbackErrorParam(t *testing.T) {
	cb, err := NewCallback("anthropic", "s", "127.0.0.1", 0, "/callback", "localhost", context.Background())
	if err != nil {
		t.Fatalf("NewCallback: %v", err)
	}
	defer func() { _ = cb.Close() }()

	res := httptest.NewRequest("GET", cb.RedirectURI()+"?error=access_denied&error_description=nope&state=s", nil)
	rec := httptest.NewRecorder()
	cb.handle(rec, res)
	select {
	case r := <-cb.Results():
		// description 非空时错误文案用 error_description（"nope"）。
		if r.Error == nil || !strings.Contains(r.Error.Error(), "authorization failed") {
			t.Fatalf("delivered %+v, want authorization-failed error", r)
		}
	case <-time.After(time.Second):
		t.Fatal("error callback not delivered")
	}
}

// TestCredentialFromToken：缺字段报错；expires 预扣 margin。
func TestCredentialFromToken(t *testing.T) {
	if _, err := CredentialFromToken(map[string]any{"access_token": "a", "refresh_token": "r"}, time.Minute); err == nil {
		t.Fatal("missing expires_in should fail")
	}
	cred, err := CredentialFromToken(map[string]any{
		"access_token": "a", "refresh_token": "r", "expires_in": float64(3600),
	}, 5*time.Minute)
	if err != nil {
		t.Fatalf("valid token: %v", err)
	}
	if cred.Type != "oauth" || cred.Access != "a" || cred.Refresh != "r" {
		t.Fatalf("cred = %+v", cred)
	}
	want := time.Now().Add(time.Hour - 5*time.Minute).UnixMilli()
	if diff := cred.Expires - want; diff < -2000 || diff > 2000 {
		t.Fatalf("expires %d not ~%d (margin not deducted)", cred.Expires, want)
	}
}

// Review-minor 5：缺 state 参数的回调一律拒绝（严格 state 校验，PKCE 兜底
// 不作为省略校验的理由）。
func TestCallbackMissingStateRejected(t *testing.T) {
	cb, err := NewCallback("anthropic", "st9", "127.0.0.1", 0, "/callback", "localhost", context.Background())
	if err != nil {
		t.Fatalf("NewCallback: %v", err)
	}
	defer func() { _ = cb.Close() }()
	res := httptest.NewRequest("GET", cb.RedirectURI()+"?code=x", nil)
	rec := httptest.NewRecorder()
	cb.handle(rec, res)
	if rec.Code != 400 {
		t.Fatalf("missing state status = %d, want 400", rec.Code)
	}
	select {
	case r := <-cb.Results():
		t.Fatalf("missing state delivered %+v", r)
	default:
	}
}
