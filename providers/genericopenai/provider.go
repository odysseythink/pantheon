package genericopenai

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/odysseythink/pantheon/core"
	"github.com/odysseythink/pantheon/extensions/embed"
	"github.com/odysseythink/pantheon/providers/openaicompat"
	"github.com/odysseythink/pantheon/utils/catwalk"
)

const defaultBaseURL = ""

type Provider struct {
	client *openaicompat.Client
}

// New creates a new GenericOpenAI provider with the given API key.
func New(apiKey string, opts ...Option) (core.Provider, error) {
	p := &Provider{
		client: openaicompat.NewClient(defaultBaseURL, apiKey),
	}
	for _, o := range opts {
		o(p)
	}
	if p.client.BaseURL == "" {
		return nil, fmt.Errorf("genericopenai: base URL is required, use WithBaseURL")
	}
	// 版本段陷阱：默认请求路径是 /v1/chat/completions，base URL 路径里
	// 已带版本段时（.../coding/v1、.../paas/v4、.../v1beta/openai 这类厂
	// 商约定）再拼默认路径会产生 .../v1/v1/chat/completions，上游一律 404
	// resource_not_found（2026-12-15 api.kimi.com/coding 真机踩过）。探测
	// 到版本段且调用方未显式覆盖路径时，改用 /chat/completions。
	if p.client.ChatCompletionPath == "" && baseURLHasVersionSegment(p.client.BaseURL) {
		p.client.ChatCompletionPath = "/chat/completions"
	}
	return p, nil
}

// baseURLHasVersionSegment 报告 URL 路径里是否含版本段（v1/v1beta/v3/v4…）。
func baseURLHasVersionSegment(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if len(segment) >= 2 && segment[0] == 'v' && segment[1] >= '0' && segment[1] <= '9' {
			return true
		}
	}
	return false
}

// Option configures the GenericOpenAI provider.
type Option func(*Provider)

// WithBaseURL sets a custom API base URL.
func WithBaseURL(url string) Option {
	return func(p *Provider) {
		p.client.BaseURL = url
	}
}

// WithChatCompletionPath overrides the chat completions request path.
// Defaults to "/v1/chat/completions". Set to "/chat/completions" when the
// base URL already includes the version segment (e.g. "https://host/v1").
func WithChatCompletionPath(path string) Option {
	return func(p *Provider) {
		p.client.ChatCompletionPath = path
	}
}

// WithHeaders sets extra HTTP headers sent with every request.
func WithHeaders(headers map[string]string) Option {
	return func(p *Provider) {
		for k, v := range headers {
			p.client.Headers[k] = v
		}
	}
}

// WithHTTPClient sets a custom HTTP client.
func WithHTTPClient(client *http.Client) Option {
	return func(p *Provider) {
		p.client.HTTPClient = client
	}
}

// Name returns the provider name.
func (p *Provider) Name() string {
	return "genericopenai"
}

// Models returns a list of available models from the GenericOpenAI API.
func (p *Provider) Models(ctx context.Context) ([]core.Model, error) {
	return catwalk.ListModels(ctx, p.Name(), p.client.APIKey, p.client.BaseURL)
}

// LanguageModel creates a new GenericOpenAI language model for the given model ID.
func (p *Provider) LanguageModel(ctx context.Context, modelID string) (core.LanguageModel, error) {
	return &LanguageModel{
		provider: p,
		client:   p.client,
		model:    modelID,
	}, nil
}

// EmbeddingModel creates a new GenericOpenAI embedding model for the given model ID.
func (p *Provider) EmbeddingModel(ctx context.Context, modelID string) (embed.EmbeddingModel, error) {
	return &EmbeddingModel{
		provider: p,
		client:   p.client,
		model:    modelID,
	}, nil
}

// ProviderOptions holds GenericOpenAI-specific request options.
type ProviderOptions struct{}

// ProviderName returns the provider name for these options.
func (ProviderOptions) ProviderName() string { return "genericopenai" }
