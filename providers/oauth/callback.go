package oauth

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// --- loopback 回调服务器 ---

// CallbackResult 经 Results 通道投递一次回调的查询串或失败原因。
type CallbackResult struct {
	Query url.Values
	Error error
}

// Callback 是 pi 的 startOAuthCallbackServer 移植：绑 loopback 端口、收
// 授权回调、重复回调回 409、parent ctx 取消即关闭。
type Callback struct {
	provider    string
	state       string
	redirectURI string
	result      chan CallbackResult
	server      *http.Server

	mu       sync.Mutex
	claimed  bool   // 已成功收到一次回调（重复回调回 409）
	lastCode string // 最近一次成功回调的 code
	lastQ    url.Values
}

// NewCallback 在 host:port 起 loopback 回调服务器（port 0 = 随机端口），
// redirectHost 决定 redirect_uri 里写的主机名（anthropic 恒 localhost）。
func NewCallback(provider, state, host string, port int, path, redirectHost string, parent context.Context) (*Callback, error) {
	listener, err := net.Listen("tcp", net.JoinHostPort(host, fmt.Sprint(port)))
	if err != nil {
		return nil, err
	}
	actualPort := listener.Addr().(*net.TCPAddr).Port
	cb := &Callback{
		provider:    provider,
		state:       state,
		redirectURI: fmt.Sprintf("http://%s:%d%s", redirectHost, actualPort, path),
		result:      make(chan CallbackResult, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(path, cb.handle)
	cb.server = &http.Server{Handler: mux}
	go func() {
		if err := cb.server.Serve(listener); err != nil && err != http.ErrServerClosed {
			cb.deliver(CallbackResult{Error: err})
		}
	}()
	go func() {
		<-parent.Done()
		cb.Close()
	}()
	return cb, nil
}

// RedirectURI 返回实际生效的回调地址（端口取 listener 实测值）。
func (cb *Callback) RedirectURI() string { return cb.redirectURI }

// Results 返回回调结果通道（缓冲 1，只投一次）。调用方在「等回调」与
// 「等用户手工粘贴」间 select 本通道。
func (cb *Callback) Results() <-chan CallbackResult { return cb.result }

// TakeCode / TakeQuery 给「先 select 到 result 再读细节」的竞态兜底。
func (cb *Callback) TakeCode() string {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	return cb.lastCode
}

func (cb *Callback) TakeQuery() url.Values {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	return cb.lastQ
}

func (cb *Callback) deliver(result CallbackResult) {
	select {
	case cb.result <- result:
	default:
	}
}

// Close 关掉回调服务器并投递关闭错误（幂等）。
func (cb *Callback) Close() error {
	cb.deliver(CallbackResult{Error: fmt.Errorf("OAuth callback server closed")})
	return cb.server.Close()
}

func (cb *Callback) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteCallbackPage(w, http.StatusNotFound, "Callback route not found.")
		return
	}
	query := r.URL.Query()
	// 严格 state 校验：缺失与不匹配同等拒绝（PKCE 兜底不作为省略校验的理由）。
	if query.Get("state") != cb.state {
		WriteCallbackPage(w, http.StatusBadRequest, "State mismatch.")
		return
	}
	cb.mu.Lock()
	claimed := cb.claimed
	cb.mu.Unlock()
	if claimed {
		WriteCallbackPage(w, http.StatusConflict, "This sign-in has already been handled.")
		return
	}
	if errParam := query.Get("error"); errParam != "" {
		description := query.Get("error_description")
		if description == "" {
			description = errParam
		}
		WriteCallbackPage(w, http.StatusBadRequest, fmt.Sprintf("%s authorization failed.", cb.provider), description)
		cb.deliver(CallbackResult{Error: fmt.Errorf("%s authorization failed: %s", cb.provider, description)})
		return
	}
	if query.Get("code") == "" {
		WriteCallbackPage(w, http.StatusBadRequest, "Missing authorization code.")
		return
	}
	WriteCallbackPage(w, http.StatusOK, fmt.Sprintf("Signed in to %s. You may now close this page.", cb.provider))
	cb.mu.Lock()
	cb.claimed = true
	cb.lastCode = query.Get("code")
	cb.lastQ = query
	cb.mu.Unlock()
	cb.deliver(CallbackResult{Query: query})
}

// WriteCallbackPage 是 Node oauthSuccessHtml/oauthErrorHtml 的极简替身——
// 前端不解析内容，只是浏览器里给用户看的收尾页。
func WriteCallbackPage(w http.ResponseWriter, status int, message string, detail ...string) {
	body := fmt.Sprintf(`<html><body style="font-family:system-ui;max-width:32rem;margin:4rem auto"><h2>%s</h2><p>%s</p></body></html>`,
		message, strings.Join(detail, " "))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
