package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// jsonSearchServer answers every tools/call with a fixed MCP result payload
// and records the last request body.
func jsonSearchServer(t *testing.T, result string) (*httptest.Server, *atomic.Int32, *string) {
	t.Helper()
	var calls atomic.Int32
	var lastBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		lastBody = string(buf)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(result))
	}))
	t.Cleanup(ts.Close)
	return ts, &calls, &lastBody
}

func TestMCPCallToolParsesJSONResponse(t *testing.T) {
	ts, _, lastBody := jsonSearchServer(t, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"snippets"}]}}`)
	c := NewMCPClient(ts.Client())

	out, err := c.CallTool(context.Background(), ts.URL, nil, "web_search_exa",
		map[string]any{"query": "q"}, "Exa", false)
	if err != nil {
		t.Fatal(err)
	}
	if out != "snippets" {
		t.Fatalf("out = %q", out)
	}
	var req map[string]any
	if err := json.Unmarshal([]byte(*lastBody), &req); err != nil ||
		req["method"] != "tools/call" || req["jsonrpc"] != "2.0" {
		t.Fatalf("request = %s", *lastBody)
	}
}

func TestMCPCallToolParsesSSEResponse(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"sse hit\"}]}}\n\n")
	}))
	defer ts.Close()
	c := NewMCPClient(ts.Client())

	out, err := c.CallTool(context.Background(), ts.URL, nil, "web_search",
		map[string]any{"objective": "q"}, "Parallel", false)
	if err != nil {
		t.Fatal(err)
	}
	if out != "sse hit" {
		t.Fatalf("out = %q", out)
	}
}

func TestMCPCallToolRPCErrors(t *testing.T) {
	cases := []struct {
		name   string
		result string
		want   string
	}{
		{"rpc error", `{"jsonrpc":"2.0","id":1,"error":{"message":"bad request"}}`, "bad request"},
		{"isError result", `{"jsonrpc":"2.0","id":1,"result":{"isError":true,"content":[{"type":"text","text":"tool says no"}]}}`, "tool says no"},
		{"empty content", `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":""}]}}`, "Exa search returned no content"},
		{"unparseable body", `not json at all`, "Exa search returned no content"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts, _, _ := jsonSearchServer(t, tc.result)
			c := NewMCPClient(ts.Client())
			_, err := c.CallTool(context.Background(), ts.URL, nil, "tool", map[string]any{}, "Exa", false)
			var mcpErr *MCPError
			if !errors.As(err, &mcpErr) {
				t.Fatalf("err type %T, want *MCPError", err)
			}
			if mcpErr.Message != tc.want {
				t.Fatalf("message = %q, want %q", mcpErr.Message, tc.want)
			}
			if mcpErr.Retryable {
				t.Fatal("RPC-level failures must not be retryable")
			}
		})
	}
}

func TestMCPCallToolHTTPStatusRetryability(t *testing.T) {
	cases := []struct {
		status    int
		hasAPIKey bool
		retryable bool
	}{
		{429, false, true},
		{500, false, true},
		{503, true, true},
		{401, false, true}, // keyless auth failure: failover elsewhere may work
		{403, false, true},
		{401, true, false}, // keyed auth failure is a credential problem
		{400, false, false},
	}
	for _, tc := range cases {
		name := fmt.Sprintf("status %d hasKey %v", tc.status, tc.hasAPIKey)
		t.Run(name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer ts.Close()
			c := NewMCPClient(ts.Client())
			_, err := c.CallTool(context.Background(), ts.URL, nil, "tool", map[string]any{}, "Parallel", tc.hasAPIKey)
			var mcpErr *MCPError
			if !errors.As(err, &mcpErr) {
				t.Fatalf("err type %T, want *MCPError", err)
			}
			if mcpErr.Retryable != tc.retryable {
				t.Fatalf("retryable = %v, want %v", mcpErr.Retryable, tc.retryable)
			}
			if mcpErr.Status != tc.status {
				t.Fatalf("status = %d, want %d", mcpErr.Status, tc.status)
			}
		})
	}
}

func TestMCPToolSchemaFindsAndCaches(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"my_search","inputSchema":{"type":"object","properties":{"query":{"type":"string"},"numResults":{"type":"integer","minimum":1,"maximum":10}},"required":["query"]}}]}}`))
	}))
	defer ts.Close()
	c := NewMCPClient(ts.Client())

	schema, err := c.ToolSchema(context.Background(), ts.URL, nil, "my_search", "Custom", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := schema["properties"].(map[string]any); !ok {
		t.Fatalf("schema = %v", schema)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	// Second lookup must hit the cache.
	if _, err := c.ToolSchema(context.Background(), ts.URL, nil, "my_search", "Custom", false); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("schema cache missed: calls = %d, want 1", calls.Load())
	}
}

func TestMCPToolSchemaPaginationAndGuards(t *testing.T) {
	t.Run("follows cursor", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Params map[string]any `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if _, hasCursor := req.Params["cursor"]; !hasCursor {
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[],"nextCursor":"page2"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"late_tool","inputSchema":{"type":"object"}}]}}`))
		}))
		defer ts.Close()
		c := NewMCPClient(ts.Client())
		schema, err := c.ToolSchema(context.Background(), ts.URL, nil, "late_tool", "Custom", false)
		if err != nil {
			t.Fatal(err)
		}
		if schema["type"] != "object" {
			t.Fatalf("schema = %v", schema)
		}
	})

	t.Run("repeated cursor", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[],"nextCursor":"loop"}}`))
		}))
		defer ts.Close()
		c := NewMCPClient(ts.Client())
		_, err := c.ToolSchema(context.Background(), ts.URL, nil, "tool", "Custom", false)
		var mcpErr *MCPError
		if !errors.As(err, &mcpErr) || mcpErr.Message != "Custom web search provider returned a repeated tool list cursor" {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("tool not found", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`))
		}))
		defer ts.Close()
		c := NewMCPClient(ts.Client())
		_, err := c.ToolSchema(context.Background(), ts.URL, nil, "ghost", "Custom", false)
		var mcpErr *MCPError
		if !errors.As(err, &mcpErr) || mcpErr.Message != "Custom MCP tool ghost was not found" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestBuildSchemaArguments(t *testing.T) {
	t.Run("passes query and clamps count", func(t *testing.T) {
		schema := map[string]any{
			"properties": map[string]any{
				"query":      map[string]any{"type": "string"},
				"numResults": map[string]any{"type": "integer", "minimum": 1.0, "maximum": 10.0},
			},
			"required": []any{"query"},
		}
		args, err := BuildSchemaArguments(schema, "hello", 25)
		if err != nil {
			t.Fatal(err)
		}
		if args["query"] != "hello" || args["numResults"] != 10 {
			t.Fatalf("args = %v", args)
		}
	})

	t.Run("max_results fallback", func(t *testing.T) {
		schema := map[string]any{
			"properties": map[string]any{
				"query":       map[string]any{"type": "string"},
				"max_results": map[string]any{"type": "number", "minimum": 2.0},
			},
			"required": []any{"query"},
		}
		args, err := BuildSchemaArguments(schema, "q", 1)
		if err != nil {
			t.Fatal(err)
		}
		if args["max_results"] != 2 {
			t.Fatalf("args = %v", args)
		}
	})

	t.Run("rejects missing query property", func(t *testing.T) {
		if _, err := BuildSchemaArguments(map[string]any{"properties": map[string]any{}}, "q", 5); err == nil {
			t.Fatal("missing query property must fail")
		}
	})

	t.Run("rejects non-string query", func(t *testing.T) {
		schema := map[string]any{"properties": map[string]any{"query": map[string]any{"type": "array"}}}
		if _, err := BuildSchemaArguments(schema, "q", 5); err == nil {
			t.Fatal("non-string query property must fail")
		}
	})

	t.Run("rejects unsupported required parameters", func(t *testing.T) {
		schema := map[string]any{
			"properties": map[string]any{
				"query":  map[string]any{"type": "string"},
				"region": map[string]any{"type": "string"},
			},
			"required": []any{"query", "region"},
		}
		if _, err := BuildSchemaArguments(schema, "q", 5); err == nil {
			t.Fatal("unsupported required parameters must fail")
		}
	})
}

func TestMCPRequestSendsHeaders(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("Accept") != "application/json, text/event-stream" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	defer ts.Close()
	c := NewMCPClient(ts.Client())
	if _, err := c.CallTool(context.Background(), ts.URL,
		map[string]string{"Authorization": "Bearer key"}, "tool", map[string]any{}, "Custom", true); err != nil {
		t.Fatal(err)
	}
}
