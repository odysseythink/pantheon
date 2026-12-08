// Package comfyui is a provider for ComfyUI, the local node-based
// diffusion frontend. It speaks ComfyUI's native protocol — POST /prompt to
// submit a workflow graph, GET /history/{id} to poll, POST /upload/image for
// reference images, GET /view to fetch outputs — and wraps three semantic
// capabilities on top of it:
//
//	GenerateImage  t2i / i2i (noctqa-style Qwen-Image workflows)
//	GenerateVideo  i2v (first/last frame) / r2v (character reference, MiniMax-H3)
//	RemoveBackground  BiRefNet-style matting workflows
//
// plus a generic RunWorkflow escape hatch for any template the caller
// renders itself.
//
// Workflows are JSON templates with {{KEY}} placeholders, embedded via
// go:embed (see workflows/). Template selection follows the slug convention
// shared with the Jellyfish/odyBox lineage: NormalizeModelSlug turns a
// display name ("MiniMax H3") into a file prefix ("minimax_h3"), then
// "{slug}_{suffix}.json" is picked by capability and reference shape.
//
// Not registered in providers/registry: like localocr/sherpaasr, a ComfyUI
// endpoint is constructed from a base URL rather than an apiKey, and there
// is no single LanguageModel-shaped entry point to expose.
package comfyui

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Defaults for polling and timeouts, tuned for video generation: a
// MiniMax-H3 4-step turbo run takes minutes, not seconds.
const (
	DefaultPollInterval = 5 * time.Second
	DefaultMaxAttempts  = 720 // 720 * 5s = 60min, matching the Python lineage
	DefaultHTTPTimeout  = 120 * time.Second
)

// DefaultNegativePrompt is the shared negative prompt used when a request
// does not carry its own. Matches the Python lineage's
// workflows._DEFAULT_NEGATIVE_PROMPT.
const DefaultNegativePrompt = "低质量，模糊，变形，畸形，多余手指，缺手指，水印，文字，签名，照片，写实风格， nsfw"

// Client is a stateless ComfyUI HTTP client. All methods carry ctx for
// cooperative cancellation; safe for concurrent use across goroutines.
type Client struct {
	baseURL string
	http    *http.Client

	pollInterval time.Duration
	maxAttempts  int
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient overrides the transport (inject timeouts / proxy / mock).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithPolling overrides the /history poll cadence (tests inject short values).
func WithPolling(interval time.Duration, maxAttempts int) Option {
	return func(c *Client) { c.pollInterval, c.maxAttempts = interval, maxAttempts }
}

// New builds a client for a ComfyUI root address, e.g.
// http://192.168.11.150:8188. Trailing slashes are trimmed.
func New(baseURL string, opts ...Option) *Client {
	c := &Client{
		baseURL:      strings.TrimRight(baseURL, "/"),
		http:         &http.Client{Timeout: DefaultHTTPTimeout},
		pollInterval: DefaultPollInterval,
		maxAttempts:  DefaultMaxAttempts,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// BaseURL returns the trimmed root address.
func (c *Client) BaseURL() string { return c.baseURL }

// OutputFile is one file produced by a completed workflow, as reported by
// /history outputs.
type OutputFile struct {
	Filename  string
	Subfolder string
	Type      string // "output", "temp", ...
}

// ViewURL builds the download URL for an output file. Subfolder must be
// carried through or /view 404s for prefixed filename_prefix outputs —
// this has bitten before (Python lineage get_video).
func (c *Client) ViewURL(f OutputFile) string {
	q := urlValues{"filename": f.Filename, "type": f.Type}
	if f.Subfolder != "" {
		q["subfolder"] = f.Subfolder
	}
	return c.baseURL + "/view?" + q.encode()
}

// RunWorkflow submits a fully-rendered workflow, polls until it completes,
// and returns the first output file (videos preferred over images, so
// mixed graphs do not mistake intermediate frames for the final render).
func (c *Client) RunWorkflow(ctx context.Context, workflow map[string]any) (OutputFile, error) {
	promptID, err := c.SubmitWorkflow(ctx, workflow)
	if err != nil {
		return OutputFile{}, err
	}
	outputs, err := c.PollOutputs(ctx, promptID)
	if err != nil {
		return OutputFile{}, err
	}
	f, err := FindOutput(outputs)
	if err != nil {
		return OutputFile{}, err
	}
	return f, nil
}

// ErrNoOutput is returned when a completed history has no usable file entry.
type ErrNoOutput struct{ Outputs map[string]any }

func (e *ErrNoOutput) Error() string {
	return fmt.Sprintf("comfyui outputs contain no file: %v", e.Outputs)
}
