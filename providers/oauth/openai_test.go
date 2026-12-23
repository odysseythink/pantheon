package oauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestOpenAIAuthorizeURLFor：agent_name_hint、ext_agent_host_id（小写
// deviceID）、nonce、PKCE 参数齐全。
func TestOpenAIAuthorizeURLFor(t *testing.T) {
	raw, err := OpenAIAuthorizeURLFor("http://127.0.0.1:1455/auth/callback", "challenge-x", "state-x", "AABBCCDD-1122-3344-5566-778899AABBCC")
	if err != nil {
		t.Fatalf("authorize url: %v", err)
	}
	if !strings.HasPrefix(raw, OpenAIAuthorizeEndpoint+"?") {
		t.Fatalf("url = %s", raw)
	}
	parsed := mustQuery(t, raw)
	if parsed.Get("client_id") != OpenAIAuthClientID {
		t.Fatalf("client_id = %q", parsed.Get("client_id"))
	}
	if parsed.Get("agent_name_hint") != "Pi" {
		t.Fatalf("agent_name_hint = %q", parsed.Get("agent_name_hint"))
	}
	if parsed.Get("ext_agent_host_id") != "urn:uuid:aabbccdd-1122-3344-5566-778899aabbcc" {
		t.Fatalf("ext_agent_host_id = %q", parsed.Get("ext_agent_host_id"))
	}
	if parsed.Get("nonce") == "" {
		t.Fatal("nonce missing")
	}
	if parsed.Get("code_challenge_method") != "S256" || parsed.Get("code_challenge") != "challenge-x" {
		t.Fatalf("pkce params = %+v", parsed)
	}
	if parsed.Get("scope") != OpenAIScope || parsed.Get("resource") != OpenAIResource {
		t.Fatalf("scope/resource = %q / %q", parsed.Get("scope"), parsed.Get("resource"))
	}
}

// TestOpenAIExchangeAndRefresh：表单断言、scope/id_token 校验、空 ClientID
// 拒绝刷新、401 → ErrReauthRequired。
func TestOpenAIExchangeAndRefresh(t *testing.T) {
	var lastForm map[string]any
	mode := "ok"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "unauthorized":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		case "invalid_grant":
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"token rotated"}`))
			return
		}
		if err := decodeForm(r, &lastForm); err != nil {
			t.Errorf("bad form: %v", err)
		}
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600,"scope":"openid profile email offline_access resource.invoke chatgpt.tokens.use.direct","id_token":"idt"}`))
	}))
	defer server.Close()

	flows := &Flows{OpenAITokenURL: server.URL, HTTP: server.Client()}

	cred, err := flows.ExchangeOpenAICode("code1", "verifier1", "issued-9", context.Background())
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if lastForm["grant_type"] != "authorization_code" || lastForm["client_id"] != "issued-9" ||
		lastForm["code"] != "code1" || lastForm["code_verifier"] != "verifier1" ||
		lastForm["redirect_uri"] != "http://127.0.0.1:1455/auth/callback" ||
		lastForm["resource"] != OpenAIResource {
		t.Fatalf("exchange form = %+v", lastForm)
	}
	if cred.ClientID != "issued-9" || len(cred.Scopes) == 0 {
		t.Fatalf("cred = %+v", cred)
	}
	want := time.Now().Add(time.Hour - 3*time.Minute).UnixMilli()
	if diff := cred.Expires - want; diff < -2000 || diff > 2000 {
		t.Fatalf("expires %d not ~%d", cred.Expires, want)
	}

	cred, err = flows.RefreshOpenAIToken(cred, context.Background())
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if lastForm["grant_type"] != "refresh_token" || lastForm["client_id"] != "issued-9" {
		t.Fatalf("refresh form = %+v", lastForm)
	}

	if _, err := flows.RefreshOpenAIToken(Credential{Refresh: "rt"}, context.Background()); err == nil ||
		!strings.Contains(err.Error(), "client ID") {
		t.Fatalf("empty clientID refresh err = %v", err)
	}

	unauth := &Flows{OpenAITokenURL: server.URL, HTTP: server.Client()}
	mode = "unauthorized"
	if _, err := unauth.RefreshOpenAIToken(Credential{Refresh: "rt", ClientID: "c"}, context.Background()); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("401 refresh err = %v, want ErrReauthRequired", err)
	}

	mode = "invalid_grant"
	if _, err := unauth.RefreshOpenAIToken(Credential{Refresh: "rt", ClientID: "c"}, context.Background()); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("invalid_grant refresh err = %v, want ErrReauthRequired", err)
	}
}

// TestOpenAICredentialScopeValidation：grant 缺 direct scope 或缺 id_token
// 都必须拒收（拿不到订阅 token 语义的凭据不能落盘）。
func TestOpenAICredentialScopeValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600,"scope":"openid profile","id_token":"idt"}`))
	}))
	defer server.Close()
	flows := &Flows{OpenAITokenURL: server.URL, HTTP: server.Client()}
	if _, err := flows.ExchangeOpenAICode("c", "v", "cl", context.Background()); err == nil ||
		!strings.Contains(err.Error(), OpenAIDirectTokenScope) {
		t.Fatalf("missing direct scope err = %v", err)
	}

	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600,"scope":"openid chatgpt.tokens.use.direct"}`))
	}))
	defer server2.Close()
	flows2 := &Flows{OpenAITokenURL: server2.URL, HTTP: server2.Client()}
	if _, err := flows2.ExchangeOpenAICode("c", "v", "cl", context.Background()); err == nil ||
		!strings.Contains(err.Error(), "ID token") {
		t.Fatalf("missing id_token err = %v", err)
	}
}

// Review-minor 1/2：exchange 的 401/403 同样归 ErrReauthRequired；
// HTTPError 文案保留 url=（409 用户文案可见端点）。
func TestOpenAIExchangeReauthAndURLInError(t *testing.T) {
	mode := "unauthorized"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/wrongpath") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"bad_request"}`))
			return
		}
		if mode == "unauthorized" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600,"scope":"openid chatgpt.tokens.use.direct","id_token":"idt"}`))
	}))
	defer server.Close()
	flows := &Flows{OpenAITokenURL: server.URL, HTTP: server.Client()}
	if _, err := flows.ExchangeOpenAICode("c", "v", "cl", context.Background()); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("exchange 401 err = %v, want ErrReauthRequired", err)
	}

	mode = "ok"
	flows2 := &Flows{OpenAITokenURL: server.URL + "/wrongpath", HTTP: server.Client()}
	_, err := flows2.ExchangeOpenAICode("c", "v", "cl", context.Background())
	if err == nil || !strings.Contains(err.Error(), "url=") || !strings.Contains(err.Error(), "/wrongpath") {
		t.Fatalf("err = %v, want url= in message", err)
	}
}
