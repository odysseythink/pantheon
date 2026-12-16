package websearch

// REST search execution: one Search entry point that builds a per-provider
// request, classifies HTTP failures, and normalizes each provider's response
// into (output, count) where output is a JSON array string of result items
// (kimi returns the synthesized answer text instead).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Search runs one query against p using credentials from env. It returns the
// result payload as a JSON array string (kimi returns the synthesized answer
// text instead) plus the result count.
func Search(ctx context.Context, client *http.Client, p Provider, env map[string]string, query string, maxResults int) (string, int, error) {
	if maxResults <= 0 {
		maxResults = 5
	}
	if err := validate(p, env); err != nil {
		return "", 0, err
	}
	req, err := buildRequest(ctx, p, env, query, maxResults)
	if err != nil {
		return "", 0, &Error{Type: ErrUnknown, Msg: err.Error()}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", 0, &Error{Type: ErrTimeout, Msg: "probe timed out"}
		}
		return "", 0, &Error{Type: ErrNetwork, Msg: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		detail := strings.TrimSpace(string(body))
		if len(detail) > 300 {
			detail = detail[:300]
		}
		msg := fmt.Sprintf("HTTP %d: %s", resp.StatusCode, detail)
		if p.ID == "kimi" && (resp.StatusCode == 401 || resp.StatusCode == 403) {
			// Cross-site keys are the #1 cause of Kimi 401s; name the
			// endpoint currently in use so the error is actionable.
			msg += fmt.Sprintf("（当前端点 %s；国内站 key 只能打 api.moonshot.cn，国际站 key 只能打 api.moonshot.ai，"+
				"可用环境变量 MOONSHOT_BASE_URL 切换）", kimiEndpoint(p, env))
		}
		switch {
		case resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 429:
			return "", 0, &Error{Type: ErrAuth, Msg: msg}
		case resp.StatusCode >= 500:
			return "", 0, &Error{Type: ErrNetwork, Msg: msg}
		default:
			return "", 0, &Error{Type: ErrUnknown, Msg: msg}
		}
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", 0, &Error{Type: ErrUnknown, Msg: "invalid JSON response"}
	}
	return extractResults(p.ID, payload)
}

func buildRequest(ctx context.Context, p Provider, env map[string]string, query string, maxResults int) (*http.Request, error) {
	key := func(k string) string { return strings.TrimSpace(env[k]) }
	switch p.ID {
	case "tavily":
		body, _ := json.Marshal(map[string]any{
			"query":        query,
			"max_results":  maxResults,
			"search_depth": "basic",
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key("TAVILY_API_KEY"))
		return req, nil
	case "brave":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.Endpoint, nil)
		if err != nil {
			return nil, err
		}
		q := req.URL.Query()
		q.Set("q", query)
		q.Set("count", fmt.Sprint(maxResults))
		req.URL.RawQuery = q.Encode()
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Subscription-Token", key("BRAVE_API_KEY"))
		return req, nil
	case "google":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.Endpoint, nil)
		if err != nil {
			return nil, err
		}
		q := req.URL.Query()
		q.Set("key", key("GOOGLE_API_KEY"))
		q.Set("cx", key("GOOGLE_CSE_ID"))
		q.Set("q", query)
		q.Set("num", fmt.Sprint(maxResults))
		req.URL.RawQuery = q.Encode()
		return req, nil
	case "kimi":
		// Moonshot's native web_search extension to chat completions.
		body, _ := json.Marshal(map[string]any{
			"model":       kimiModel(env),
			"messages":    []map[string]string{{"role": "user", "content": query}},
			"tools":       []map[string]string{{"type": "web_search"}},
			"temperature": 0.3,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, kimiEndpoint(p, env), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key("MOONSHOT_API_KEY"))
		return req, nil
	default: // searchfree
		body, _ := json.Marshal(map[string]any{
			"query":        query,
			"max_results":  maxResults,
			"search_depth": "advanced",
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	}
}

// extractResults normalizes each provider's response into (output, count).
// Search providers yield their result list as a JSON array string; kimi
// yields the synthesized answer text.
func extractResults(id string, payload map[string]any) (string, int, error) {
	switch id {
	case "brave":
		web, _ := payload["web"].(map[string]any)
		return marshalList(web["results"])
	case "google":
		return marshalList(payload["items"])
	case "kimi":
		content := ""
		if choices, ok := payload["choices"].([]any); ok && len(choices) > 0 {
			if choice, ok := choices[0].(map[string]any); ok {
				if message, ok := choice["message"].(map[string]any); ok {
					content, _ = message["content"].(string)
				}
			}
		}
		if strings.TrimSpace(content) == "" {
			// Empty content is not "0 results": either the endpoint has no
			// web_search enabled, or the model only emitted a tool call.
			// Treating it as success would show a misleading 0-count probe.
			return "", 0, &Error{Type: ErrUnknown, Msg: "Kimi 返回了空的 message.content" +
				"（该端点可能没有启用 web_search，或模型只返回了工具调用）"}
		}
		return content, 1, nil
	default: // tavily, searchfree
		return marshalList(payload["results"])
	}
}

func marshalList(v any) (string, int, error) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return "", 0, nil
	}
	out, err := json.Marshal(list)
	if err != nil {
		return "", 0, &Error{Type: ErrUnknown, Msg: err.Error()}
	}
	return string(out), len(list), nil
}
