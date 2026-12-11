package registry

// preset_entries.go — odyBox provider presets, generated from
// odyBox/backend/internal/api/provider_presets.json. IDs already registered in
// builtin.go (openai, deepseek, …) are intentionally absent.

import (
	"context"

	"github.com/odysseythink/pantheon/core"
	anthropic "github.com/odysseythink/pantheon/providers/anthropic"
	genericopenai "github.com/odysseythink/pantheon/providers/genericopenai"
)

func presetBuiltinEntries() []Entry {
	return []Entry{
		{
			ID: "openai-codex",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://chatgpt.com/backend-api/codex"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "tencent-coding-plan",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.lkeap.cloud.tencent.com/coding/v3"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "tencent-token-plan",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.lkeap.cloud.tencent.com/plan/v3"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "tencent-token-plan-enterprise-cn",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://tokenhub.tencentmaas.com/plan/v3"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "tencent-hy-token-plan",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.lkeap.cloud.tencent.com/plan/v3"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "tencent-hai",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.model.haihub.cn/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "mimo",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.xiaomimimo.com/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "modelscope",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api-inference.modelscope.cn/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "gemini",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://generativelanguage.googleapis.com/v1beta/openai"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "onnx",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := ""
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "kimi-cn",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.moonshot.cn/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "kimi-intl",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.moonshot.ai/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "kimi-codingplan",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.kimi.com/coding/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "minimax-cn",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.minimaxi.com/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "minimax-intl",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.minimax.io/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "zhipu-cn",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://open.bigmodel.cn/api/paas/v4"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "zhipu-intl",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.z.ai/api/paas/v4"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "zhipu-cn-codingplan",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://open.bigmodel.cn/api/coding/paas/v4"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "zhipu-intl-codingplan",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.z.ai/api/coding/paas/v4"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "dashscope",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://dashscope.aliyuncs.com/compatible-mode/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "dashscope-intl",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "dashscope-us",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://dashscope-us.aliyuncs.com/compatible-mode/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "aliyun-codingplan-cn",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://coding.dashscope.aliyuncs.com/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "aliyun-codingplan-intl",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://coding-intl.dashscope.aliyuncs.com/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "aliyun-tokenplan",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "aliyun-tokenplan-intl",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "volcengine-cn",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://ark.cn-beijing.volces.com/api/v3"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "volcengine-cn-codingplan",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://ark.cn-beijing.volces.com/api/coding/v3"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "volcengine-cn-agentplan",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://ark.cn-beijing.volces.com/api/plan/v3"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "siliconflow-cn",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.siliconflow.cn/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "siliconflow-intl",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://api.siliconflow.com/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "opencode-zen-openai",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://opencode.ai/zen/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "opencode-zen-anthropic",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://opencode.ai/zen"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := anthropic.New(apiKey, anthropic.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "opencode-go-openai",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://opencode.ai/zen/go/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "opencode-go-anthropic",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://opencode.ai/zen/go"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := anthropic.New(apiKey, anthropic.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
		{
			ID: "nvidia-nim",
			New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
				endpoint := "https://integrate.api.nvidia.com/v1"
				if baseURL != "" {
					endpoint = baseURL
				}
				provider, err := genericopenai.New(apiKey, genericopenai.WithBaseURL(endpoint))
				if err != nil {
					return nil, err
				}
				return provider.LanguageModel(ctx, modelID)
			},
		},
	}
}
