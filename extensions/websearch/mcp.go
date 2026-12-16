package websearch

// MCP family: web search through remote MCP (Model Context Protocol) HTTP
// endpoints. Every call is one JSON-RPC 2.0 POST and the response may arrive
// as plain JSON or as SSE (data: frames) — both are handled. Endpoint choice,
// argument shapes, and failover policy stay with the caller; this file only
// owns the transport and the schema-driven argument builder.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// MCPDefaultTimeout bounds one MCP request when the caller's context
	// carries no earlier deadline.
	MCPDefaultTimeout = 25 * time.Second

	mcpMaxBodyBytes = 8 << 20
	mcpSchemaTTL    = 5 * time.Minute
)

// Well-known remote MCP search endpoints.
const (
	ExaMCPEndpoint      = "https://mcp.exa.ai/mcp"
	ParallelMCPEndpoint = "https://search.parallel.ai/mcp"
)

// MCPError is a failed MCP call. Retryable tells the caller's failover policy
// whether switching to another provider could succeed: 429/5xx always are,
// and a keyless 401/403 means the provider's anonymous quota is exhausted (a
// keyed or alternate provider may still work).
type MCPError struct {
	Message   string
	Retryable bool
	Status    int
}

func (e *MCPError) Error() string { return e.Message }

// MCPClient executes MCP search calls. The optional schema cache remembers
// custom tool input schemas discovered via tools/list so schema-driven
// (custom) endpoints pay the discovery cost at most once per TTL.
type MCPClient struct {
	HTTPClient *http.Client

	mu     sync.Mutex
	schema *mcpSchemaCache
}

type mcpSchemaCache struct {
	key     string
	schema  map[string]any
	expires time.Time
}

// NewMCPClient wraps httpClient (a default is installed when nil).
func NewMCPClient(httpClient *http.Client) *MCPClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: MCPDefaultTimeout}
	}
	return &MCPClient{HTTPClient: httpClient}
}

// CallTool invokes toolName on the endpoint with the given arguments and
// returns the concatenated content[].text of the result. providerName labels
// error messages; hasAPIKey refines retryability of auth failures (see
// MCPError).
func (c *MCPClient) CallTool(ctx context.Context, endpoint string, headers map[string]string, toolName string, arguments map[string]any, providerName string, hasAPIKey bool) (string, error) {
	body, err := c.request(ctx, endpoint, headers, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": arguments,
	}, providerName, hasAPIKey)
	if err != nil {
		return "", err
	}
	result, err := parseMCPResult(body)
	if err != nil {
		return "", err
	}
	content := ""
	if result != nil {
		content = mcpContentText(result["content"])
	}
	if content == "" {
		return "", &MCPError{Message: providerName + " search returned no content"}
	}
	return content, nil
}

// ToolSchema discovers the inputSchema of toolName via tools/list, following
// cursor pagination, and caches it briefly per (endpoint, tool, auth).
func (c *MCPClient) ToolSchema(ctx context.Context, endpoint string, headers map[string]string, toolName string, providerName string, hasAPIKey bool) (map[string]any, error) {
	key := endpoint + "\x00" + toolName + "\x00" + headers["Authorization"]
	c.mu.Lock()
	cached := c.schema
	c.mu.Unlock()
	if cached != nil && cached.key == key && cached.expires.After(time.Now()) {
		return cached.schema, nil
	}
	cursor := ""
	seen := map[string]bool{}
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		body, err := c.request(ctx, endpoint, headers, "tools/list", params, providerName, hasAPIKey)
		if err != nil {
			return nil, err
		}
		result, err := parseMCPResult(body)
		if err != nil {
			return nil, err
		}
		tools, _ := result["tools"].([]any)
		for _, item := range tools {
			tool, ok := item.(map[string]any)
			if !ok || tool["name"] != toolName {
				continue
			}
			schema, ok := tool["inputSchema"].(map[string]any)
			if !ok {
				return nil, &MCPError{Message: fmt.Sprintf("Custom MCP tool %s has no input schema", toolName)}
			}
			c.mu.Lock()
			c.schema = &mcpSchemaCache{key: key, schema: schema, expires: time.Now().Add(mcpSchemaTTL)}
			c.mu.Unlock()
			return schema, nil
		}
		next := ""
		if value, ok := result["nextCursor"].(string); ok {
			next = value
		}
		if next == "" {
			break
		}
		if seen[next] {
			return nil, &MCPError{Message: "Custom web search provider returned a repeated tool list cursor"}
		}
		seen[next] = true
		cursor = next
	}
	return nil, &MCPError{Message: fmt.Sprintf("Custom MCP tool %s was not found", toolName)}
}

// BuildSchemaArguments maps (query, numResults) onto a tool inputSchema
// discovered by ToolSchema: the schema must declare a string "query"
// property; the first integer/number property named numResults or max_results
// receives the count, clamped to the declared minimum/maximum. Required
// properties outside that set are unsupported.
func BuildSchemaArguments(schema map[string]any, query string, numResults int) (map[string]any, error) {
	properties, _ := schema["properties"].(map[string]any)
	queryProperty, ok := properties["query"].(map[string]any)
	if !ok {
		return nil, &MCPError{Message: "Custom MCP search tool must declare a string query parameter"}
	}
	if value, ok := queryProperty["type"]; ok && value != "string" {
		return nil, &MCPError{Message: "Custom MCP search tool must declare a string query parameter"}
	}
	args := map[string]any{"query": query}
	for _, key := range []string{"numResults", "max_results"} {
		property, ok := properties[key].(map[string]any)
		if !ok {
			continue
		}
		typeName, _ := property["type"].(string)
		if typeName != "integer" && typeName != "number" {
			continue
		}
		count := numResults
		if minimum, ok := property["minimum"].(float64); ok && int(minimum) > count {
			count = int(minimum)
		}
		if maximum, ok := property["maximum"].(float64); ok && int(maximum) < count {
			count = int(maximum)
		}
		args[key] = count
		break
	}
	if required, ok := schema["required"].([]any); ok {
		missing := make([]string, 0)
		for _, item := range required {
			name, ok := item.(string)
			if !ok {
				continue
			}
			if _, present := args[name]; !present {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			return nil, &MCPError{Message: "Custom MCP search tool requires unsupported parameters: " + strings.Join(missing, ", ")}
		}
	}
	return args, nil
}

// request performs one JSON-RPC POST and returns the raw response body. HTTP
// failures and transport errors become *MCPError with Retryable set.
func (c *MCPClient) request(ctx context.Context, endpoint string, headers map[string]string, method string, params map[string]any, providerName string, hasAPIKey bool) (string, error) {
	payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return "", err
	}
	deadline, cancel := context.WithTimeout(ctx, MCPDefaultTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(deadline, http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		if key == "" || value == "" {
			continue
		}
		request.Header.Set(key, value)
	}
	response, err := c.HTTPClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &MCPError{Message: providerName + " search failed", Retryable: true}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, mcpMaxBodyBytes))
	if err != nil {
		return "", &MCPError{Message: providerName + " search response could not be read", Retryable: true}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		authFailure := (response.StatusCode == 401 || response.StatusCode == 403) && !hasAPIKey
		return "", &MCPError{
			Message:   fmt.Sprintf("%s search returned HTTP %d", providerName, response.StatusCode),
			Retryable: response.StatusCode == 429 || response.StatusCode >= 500 || authFailure,
			Status:    response.StatusCode,
		}
	}
	return string(body), nil
}

// parseMCPResult returns the result object of a JSON-RPC response, accepting
// either a plain JSON body or an SSE stream whose first data: payload carries
// it. RPC-level and isError results surface as *MCPError.
func parseMCPResult(body string) (map[string]any, error) {
	direct, err := parseMCPPayload(strings.TrimSpace(body))
	if err != nil {
		return nil, err
	}
	if direct != nil {
		return direct, nil
	}
	cleaned := strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	for _, event := range strings.Split(cleaned, "\n\n") {
		lines := make([]string, 0)
		for _, line := range strings.Split(event, "\n") {
			if strings.HasPrefix(line, "data:") {
				lines = append(lines, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
		if len(lines) == 0 {
			continue
		}
		payload, err := parseMCPPayload(strings.TrimSpace(strings.Join(lines, "\n")))
		if err != nil {
			return nil, err
		}
		if payload != nil {
			return payload, nil
		}
	}
	return nil, nil
}

func parseMCPPayload(payload string) (map[string]any, error) {
	if !strings.HasPrefix(payload, "{") {
		return nil, nil
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(payload), &value); err != nil {
		return nil, nil
	}
	if errValue, ok := value["error"].(map[string]any); ok {
		message, _ := errValue["message"].(string)
		if message == "" {
			message = "MCP search failed"
		}
		return nil, &MCPError{Message: message}
	}
	result, ok := value["result"].(map[string]any)
	if !ok {
		return nil, nil
	}
	if isError, _ := result["isError"].(bool); isError {
		message := mcpContentText(result["content"])
		if message == "" {
			message = "MCP search failed"
		}
		return nil, &MCPError{Message: message}
	}
	return result, nil
}

func mcpContentText(value any) string {
	items, ok := value.([]any)
	if !ok {
		return ""
	}
	texts := make([]string, 0, len(items))
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok || record["type"] != "text" {
			continue
		}
		if text, ok := record["text"].(string); ok && text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n\n")
}
