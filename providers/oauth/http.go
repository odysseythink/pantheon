package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PostOAuthJSON POST JSON 并解析非 2xx 为错误（30s 超时）。
func PostOAuthJSON(client *http.Client, endpoint string, body any, parent context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	return DoRequest(client, request, endpoint)
}

// PostOAuthForm POST 表单并解析 JSON 响应。
func PostOAuthForm(client *http.Client, endpoint string, form url.Values, parent context.Context) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	raw, err := DoRequest(client, request, endpoint)
	if err != nil {
		return nil, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("token response returned invalid JSON: %w", err)
	}
	return parsed, nil
}

// DoRequest 执行请求。令牌/注册端点在公网：client 须来自 netproxy
// （受限网络里才换得回令牌）；非 2xx → 错误含 status 与响应体。
func DoRequest(client *http.Client, request *http.Request, endpoint string) ([]byte, error) {
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed. url=%s; details=%v", endpoint, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP request failed. status=%d; url=%s; body=%s", response.StatusCode, endpoint, string(raw))
	}
	return raw, nil
}
