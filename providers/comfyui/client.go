// client.go implements the four ComfyUI HTTP endpoints plus history polling.
// Endpoint semantics mirror the Python lineage (app/core/integrations/comfyui/client.py):
//
//	POST /prompt        submit a workflow graph          -> {"prompt_id": "..."}
//	GET  /history/{id}  poll execution state and outputs
//	POST /upload/image  multipart image upload           -> {"name": "..."}
//	GET  /view          download an output file
//
// Upload naming matters: uploads default to a shared name with overwrite=true
// (content-addressed decoding, extension is irrelevant), which silently
// overwrites earlier uploads — callers handing in several images (video
// first/last frames) must use UploadImageAs to give each a distinct name.
package comfyui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// submitWorkflow 提交工作流到 POST /prompt，返回 ComfyUI prompt_id。
func (c *Client) SubmitWorkflow(ctx context.Context, workflow map[string]any) (string, error) {
	payload := map[string]any{"prompt": workflow, "client_id": newRequestID()}
	var out struct {
		PromptID string `json:"prompt_id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/prompt", payload, &out); err != nil {
		return "", err
	}
	if out.PromptID == "" {
		return "", fmt.Errorf("comfyui /prompt did not return prompt_id")
	}
	return out.PromptID, nil
}

// GetHistory 查单个 prompt_id 的执行历史，返回 `{prompt_id: {...}}` 中的任务详情；
// 任务尚未出现在历史中时返回 (nil, nil)，由调用方继续轮询。
func (c *Client) GetHistory(ctx context.Context, promptID string) (map[string]any, error) {
	var data map[string]any
	if err := c.doJSON(ctx, http.MethodGet, "/history/"+url.PathEscape(promptID), nil, &data); err != nil {
		return nil, err
	}
	entry, _ := data[promptID].(map[string]any)
	return entry, nil
}

// UploadImage uploads a data-url image under the shared default name
// "upload.png" (overwrite=true). Use UploadImageAs for multiple images.
func (c *Client) UploadImage(ctx context.Context, dataURL string) (string, error) {
	return c.UploadImageAs(ctx, dataURL, "upload.png")
}

// UploadImageAs uploads a data-url image under an explicit ComfyUI-internal
// filename, avoiding same-name overwrites between sequential uploads.
func (c *Client) UploadImageAs(ctx context.Context, dataURL, filename string) (string, error) {
	const prefix = ";base64,"
	idx := strings.Index(dataURL, prefix)
	if !strings.HasPrefix(dataURL, "data:") || idx < 0 {
		return "", fmt.Errorf("comfyui upload: invalid data url")
	}
	content, err := base64.StdEncoding.DecodeString(dataURL[idx+len(prefix):])
	if err != nil {
		return "", fmt.Errorf("comfyui upload: decode data url: %w", err)
	}
	if filename == "" {
		filename = "upload.png"
	}

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("image", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(content); err != nil {
		return "", err
	}
	if err := w.WriteField("overwrite", "true"); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/upload/image", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	var out struct {
		Name string `json:"name"`
	}
	if err := c.do(req, &out); err != nil {
		return "", err
	}
	if out.Name == "" {
		return "", fmt.Errorf("comfyui /upload/image did not return name")
	}
	return out.Name, nil
}

// View downloads an output file (GET /view?filename=&type=&subfolder=).
// Downloads get a wider cap than API calls: video outputs are tens of MB.
func (c *Client) View(ctx context.Context, f OutputFile) ([]byte, error) {
	if f.Type == "" {
		f.Type = "output"
	}
	q := url.Values{"filename": {f.Filename}, "type": {f.Type}}
	if f.Subfolder != "" {
		q.Set("subfolder", f.Subfolder)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/view?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("comfyui /view request: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	if err != nil {
		return nil, fmt.Errorf("comfyui /view read: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("comfyui /view: status=%d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return data, nil
}

// PollOutputs polls /history/{prompt_id} until outputs appear or execution
// fails. status_str=error surfaces the execution_error exception_message
// (the human-readable reason a node crashed); each wait respects ctx cancel.
func (c *Client) PollOutputs(ctx context.Context, promptID string) (map[string]any, error) {
	for attempt := 0; attempt < c.maxAttempts; attempt++ {
		entry, err := c.GetHistory(ctx, promptID)
		if err != nil {
			return nil, err
		}
		if entry != nil {
			if status, ok := entry["status"].(map[string]any); ok {
				if s, _ := status["status_str"].(string); s == "error" {
					return nil, fmt.Errorf("comfyui execution error: %s", extractExecError(status))
				}
			}
			if outputs, ok := entry["outputs"].(map[string]any); ok && len(outputs) > 0 {
				return outputs, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(c.pollInterval):
		}
	}
	return nil, fmt.Errorf("comfyui task %s polling timeout after %d attempts", promptID, c.maxAttempts)
}

// outputKeys order matters: video keys first so mixed graphs do not mistake
// intermediate image nodes for the final render. "images" stays last as a
// compatibility fallback (some video nodes emit into "images").
var outputKeys = []string{"gifs", "videos", "images"}

// FindOutput picks the first downloadable file from completed outputs.
// Two passes: video keys first across all nodes, then "images" — Go map
// iteration is unordered, so a single pass could return an intermediate
// image node before the final video node.
func FindOutput(outputs map[string]any) (OutputFile, error) {
	for _, key := range outputKeys {
		for _, nodeOutput := range outputs {
			node, ok := nodeOutput.(map[string]any)
			if !ok {
				continue
			}
			items, ok := node[key].([]any)
			if !ok || len(items) == 0 {
				continue
			}
			meta, ok := items[0].(map[string]any)
			if !ok {
				continue
			}
			filename, _ := meta["filename"].(string)
			if filename == "" {
				continue
			}
			subfolder, _ := meta["subfolder"].(string)
			typ, _ := meta["type"].(string)
			return OutputFile{Filename: filename, Subfolder: subfolder, Type: typ}, nil
		}
	}
	return OutputFile{}, &ErrNoOutput{Outputs: outputs}
}

// extractExecError pulls exception_message from history status.messages'
// execution_error entry; falls back to the whole status JSON.
func extractExecError(status map[string]any) string {
	if messages, ok := status["messages"].([]any); ok {
		for _, m := range messages {
			pair, ok := m.([]any)
			if !ok || len(pair) < 2 || pair[0] != "execution_error" {
				continue
			}
			if detail, ok := pair[1].(map[string]any); ok {
				if msg, _ := detail["exception_message"].(string); msg != "" {
					return msg
				}
			}
		}
	}
	raw, err := json.Marshal(status)
	if err != nil {
		return "unknown execution error"
	}
	return strings.TrimSpace(string(raw))
}

// doJSON sends/receives JSON; a nil payload sends no request body.
func (c *Client) doJSON(ctx context.Context, method, path string, payload any, out any) error {
	var reader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.do(req, out)
}

// do executes the request and decodes a 2xx JSON response into out
// (a nil out discards the body).
func (c *Client) do(req *http.Request, out any) error {
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("comfyui request %s: %w", req.URL.Path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("comfyui read %s: %w", req.URL.Path, err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("comfyui %s: status=%d: %s", req.URL.Path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("comfyui decode %s: %w", req.URL.Path, err)
	}
	return nil
}

// newRequestID generates a client_id for /prompt submissions.
func newRequestID() string {
	// 时间+纳秒足够标识一次提交；避免引入 uuid 依赖。
	return fmt.Sprintf("pantheon-%d", time.Now().UnixNano())
}

// urlValues is a minimal query-string builder preserving insertion order
// (ViewURL output stability for tests and logs).
type urlValues map[string]string

func (v urlValues) encode() string {
	var b strings.Builder
	first := true
	for _, k := range []string{"filename", "type", "subfolder"} {
		val, ok := v[k]
		if !ok {
			continue
		}
		if !first {
			b.WriteByte('&')
		}
		first = false
		b.WriteString(url.QueryEscape(k))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(val))
	}
	return b.String()
}
