package websearch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// withTestEndpoint swaps a provider's endpoint for an httptest URL.
func withTestEndpoint(t *testing.T, id, url string) Provider {
	t.Helper()
	for i, p := range Providers {
		if p.ID == id {
			old := p.Endpoint
			Providers[i].Endpoint = url
			t.Cleanup(func() { Providers[i].Endpoint = old })
			p.Endpoint = url
			return p
		}
	}
	t.Fatalf("provider %s not registered", id)
	return Provider{}
}

func TestSearchTavilySendsBearerAndParsesResults(t *testing.T) {
	var gotAuth, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		gotBody = string(buf)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"T","url":"https://x","content":"c"}]}`))
	}))
	defer ts.Close()
	p := withTestEndpoint(t, "tavily", ts.URL)

	out, count, err := Search(context.Background(), ts.Client(), p,
		map[string]string{"TAVILY_API_KEY": "secret"}, "hello", 1)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer secret" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(gotBody), &body); err != nil ||
		body["query"] != "hello" || body["search_depth"] != "basic" {
		t.Fatalf("request body = %s (err=%v)", gotBody, err)
	}
	if count != 1 {
		t.Fatalf("count = %d, want 1", count)
	}
	var results []map[string]any
	if err := json.Unmarshal([]byte(out), &results); err != nil || results[0]["title"] != "T" {
		t.Fatalf("output = %s (err=%v)", out, err)
	}
}

func TestSearchBraveParsesWebResults(t *testing.T) {
	var gotToken, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Subscription-Token")
		gotQuery = r.URL.Query().Get("q")
		_, _ = w.Write([]byte(`{"web":{"results":[{"title":"B"}]}}`))
	}))
	defer ts.Close()
	p := withTestEndpoint(t, "brave", ts.URL)

	out, count, err := Search(context.Background(), ts.Client(), p,
		map[string]string{"BRAVE_API_KEY": "bt"}, "q1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if gotToken != "bt" || gotQuery != "q1" {
		t.Fatalf("token=%q q=%q", gotToken, gotQuery)
	}
	if count != 1 || out == "" {
		t.Fatalf("count=%d out=%q", count, out)
	}
}

func TestSearchGoogleParsesItems(t *testing.T) {
	var gotKey, gotCx string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.URL.Query().Get("key")
		gotCx = r.URL.Query().Get("cx")
		_, _ = w.Write([]byte(`{"items":[{"title":"G"},{"title":"H"}]}`))
	}))
	defer ts.Close()
	p := withTestEndpoint(t, "google", ts.URL)

	_, count, err := Search(context.Background(), ts.Client(), p,
		map[string]string{"GOOGLE_API_KEY": "gk", "GOOGLE_CSE_ID": "gcx"}, "q", 2)
	if err != nil {
		t.Fatal(err)
	}
	if gotKey != "gk" || gotCx != "gcx" {
		t.Fatalf("key=%q cx=%q", gotKey, gotCx)
	}
	if count != 2 {
		t.Fatalf("count = %d, want 2", count)
	}
}

func TestSearchKimiParsesAnswerText(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mk" {
			t.Errorf("missing bearer, got %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"答案文本"}}]}`))
	}))
	defer ts.Close()
	p := withTestEndpoint(t, "kimi", ts.URL)

	out, count, err := Search(context.Background(), ts.Client(), p,
		map[string]string{"MOONSHOT_API_KEY": "mk"}, "q", 1)
	if err != nil {
		t.Fatal(err)
	}
	if out != "答案文本" || count != 1 {
		t.Fatalf("out=%q count=%d", out, count)
	}
}

func TestSearchHTTPErrorTyping(t *testing.T) {
	cases := []struct {
		status int
		want   ErrorType
	}{
		{401, ErrAuth},
		{403, ErrAuth},
		{429, ErrAuth},
		{500, ErrNetwork},
		{400, ErrUnknown},
	}
	for _, tc := range cases {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"detail":"nope"}`))
		}))
		p := withTestEndpoint(t, "tavily", ts.URL)
		_, _, err := Search(context.Background(), ts.Client(), p,
			map[string]string{"TAVILY_API_KEY": "k"}, "q", 1)
		ts.Close()
		probeErr, ok := err.(*Error)
		if !ok {
			t.Fatalf("status %d: err type %T, want *Error", tc.status, err)
		}
		if probeErr.Type != tc.want {
			t.Fatalf("status %d: error_type = %s, want %s", tc.status, probeErr.Type, tc.want)
		}
	}
}

func TestSearchTimeoutClassified(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer ts.Close()
	p := withTestEndpoint(t, "tavily", ts.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, _, err := Search(ctx, ts.Client(), p, map[string]string{"TAVILY_API_KEY": "k"}, "q", 1)
	probeErr, ok := err.(*Error)
	if !ok || probeErr.Type != ErrTimeout {
		t.Fatalf("timeout must classify as ErrTimeout, got %v", err)
	}
}

func TestSearchEmptyResults(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer ts.Close()
	p := withTestEndpoint(t, "tavily", ts.URL)

	_, count, err := Search(context.Background(), ts.Client(), p,
		map[string]string{"TAVILY_API_KEY": "k"}, "q", 1)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("empty results: count = %d", count)
	}
}

// Kimi Code (membership coding plan) keys cannot search: say so before the
// request instead of letting the user guess at a bare 401.
func TestSearchKimiRejectsKimiCodeKey(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer ts.Close()
	p := withTestEndpoint(t, "kimi", ts.URL)

	_, _, err := Search(context.Background(), ts.Client(), p,
		map[string]string{"MOONSHOT_API_KEY": "sk-kimi-abcdefghijklmnopqrstuvwxyz"}, "q", 1)
	probeErr, ok := err.(*Error)
	if !ok {
		t.Fatalf("err type %T, want *Error", err)
	}
	if probeErr.Type != ErrAuth {
		t.Fatalf("error_type = %s, want %s", probeErr.Type, ErrAuth)
	}
	if calls != 0 {
		t.Fatalf("a Kimi Code key must be rejected before the request, got %d call(s)", calls)
	}
}

// International-site key scenario: after MOONSHOT_BASE_URL the request must
// hit the new site, and the model is overridable.
func TestSearchKimiHonoursBaseURLAndModelOverrides(t *testing.T) {
	var path, model string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ = body["model"].(string)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"国际站答案"}}]}`))
	}))
	defer ts.Close()

	p, ok := Lookup("kimi")
	if !ok || p.Endpoint != kimiDefaultChatURL {
		t.Fatalf("kimi provider endpoint changed: %q", p.Endpoint)
	}
	out, count, err := Search(context.Background(), ts.Client(), p, map[string]string{
		"MOONSHOT_API_KEY":      "mk",
		"MOONSHOT_BASE_URL":     ts.URL + "/v1",
		"MOONSHOT_SEARCH_MODEL": "kimi-k3",
	}, "q", 3)
	if err != nil {
		t.Fatal(err)
	}
	if out != "国际站答案" || count != 1 {
		t.Fatalf("out=%q count=%d", out, count)
	}
	if path != "/v1/chat/completions" {
		t.Fatalf("path = %s, want /v1/chat/completions", path)
	}
	if model != "kimi-k3" {
		t.Fatalf("model = %s, want kimi-k3", model)
	}
}

// Empty kimi content must not read as success: a probe would show a
// misleading "0 results" and hide the real cause.
func TestSearchKimiEmptyContentIsAnError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"   ","tool_calls":[{"id":"c1"}]}}]}`))
	}))
	defer ts.Close()
	p := withTestEndpoint(t, "kimi", ts.URL)

	if _, _, err := Search(context.Background(), ts.Client(), p,
		map[string]string{"MOONSHOT_API_KEY": "mk"}, "q", 1); err == nil {
		t.Fatal("empty content must be reported as an error")
	}
}
