package registry

// builtin.go — 内置 provider 构造表。由 providers/registry 维护，新增一家
// 同构 provider 只需在下面的表里加一条（连同它自己的 provider 包）。
//
// 未登记的是构造形状不同的包（不满足 apiKey + 可选 baseURL + 模型 id 的
// 统一入口），它们各有产品语义，由调用方自行装配：
//   - azure: New(apiKey, resourceName, deployment string, opts ...Option)
//   - bedrock: New(accessKeyID, secretKey, region string, opts ...Option)
//   - localonnx: 本地 ONNX 运行时，非 apiKey 构造
//   - native: New(modelDir, modelName string)
//   - openaicompat: OpenAI 兼容底层（含路径覆盖选项），由 genericopenai 装配

import (
	"context"

	"github.com/odysseythink/pantheon/core"

	anthropic "github.com/odysseythink/pantheon/providers/anthropic"
	apipie "github.com/odysseythink/pantheon/providers/apipie"
	cohere "github.com/odysseythink/pantheon/providers/cohere"
	cometapi "github.com/odysseythink/pantheon/providers/cometapi"
	deepseek "github.com/odysseythink/pantheon/providers/deepseek"
	dellproaistudio "github.com/odysseythink/pantheon/providers/dellproaistudio"
	dockermodelrunner "github.com/odysseythink/pantheon/providers/dockermodelrunner"
	fireworks "github.com/odysseythink/pantheon/providers/fireworks"
	foundry "github.com/odysseythink/pantheon/providers/foundry"
	genericopenai "github.com/odysseythink/pantheon/providers/genericopenai"
	giteeai "github.com/odysseythink/pantheon/providers/giteeai"
	google "github.com/odysseythink/pantheon/providers/google"
	groq "github.com/odysseythink/pantheon/providers/groq"
	huggingface "github.com/odysseythink/pantheon/providers/huggingface"
	kimi "github.com/odysseythink/pantheon/providers/kimi"
	koboldcpp "github.com/odysseythink/pantheon/providers/koboldcpp"
	lemonade "github.com/odysseythink/pantheon/providers/lemonade"
	litellm "github.com/odysseythink/pantheon/providers/litellm"
	lmstudio "github.com/odysseythink/pantheon/providers/lmstudio"
	localai "github.com/odysseythink/pantheon/providers/localai"
	minimax "github.com/odysseythink/pantheon/providers/minimax"
	mistral "github.com/odysseythink/pantheon/providers/mistral"
	novita "github.com/odysseythink/pantheon/providers/novita"
	nvidianim "github.com/odysseythink/pantheon/providers/nvidianim"
	ollama "github.com/odysseythink/pantheon/providers/ollama"
	openai "github.com/odysseythink/pantheon/providers/openai"
	openrouter "github.com/odysseythink/pantheon/providers/openrouter"
	perplexity "github.com/odysseythink/pantheon/providers/perplexity"
	ppio "github.com/odysseythink/pantheon/providers/ppio"
	privatemode "github.com/odysseythink/pantheon/providers/privatemode"
	qwen "github.com/odysseythink/pantheon/providers/qwen"
	sambanova "github.com/odysseythink/pantheon/providers/sambanova"
	textgenwebui "github.com/odysseythink/pantheon/providers/textgenwebui"
	together "github.com/odysseythink/pantheon/providers/together"
	vercel "github.com/odysseythink/pantheon/providers/vercel"
	voyage "github.com/odysseythink/pantheon/providers/voyage"
	wenxin "github.com/odysseythink/pantheon/providers/wenxin"
	xai "github.com/odysseythink/pantheon/providers/xai"
	zai "github.com/odysseythink/pantheon/providers/zai"
	zhipu "github.com/odysseythink/pantheon/providers/zhipu"
)

// baseBuiltin 是手写的内置 provider；odyBox 的预设变体在 preset_entries.go，
// 由 odyBox/backend/internal/api/provider_presets.json 生成。
var baseBuiltin = []Entry{
	{
		ID: "anthropic",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []anthropic.Option
			if baseURL != "" {
				opts = append(opts, anthropic.WithBaseURL(baseURL))
			}
			provider, err := anthropic.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "apipie",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []apipie.Option
			if baseURL != "" {
				opts = append(opts, apipie.WithBaseURL(baseURL))
			}
			provider, err := apipie.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "cohere",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []cohere.Option
			if baseURL != "" {
				opts = append(opts, cohere.WithBaseURL(baseURL))
			}
			provider, err := cohere.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "cometapi",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []cometapi.Option
			if baseURL != "" {
				opts = append(opts, cometapi.WithBaseURL(baseURL))
			}
			provider, err := cometapi.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "deepseek",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []deepseek.Option
			if baseURL != "" {
				opts = append(opts, deepseek.WithBaseURL(baseURL))
			}
			provider, err := deepseek.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "dellproaistudio",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []dellproaistudio.Option
			if baseURL != "" {
				opts = append(opts, dellproaistudio.WithBaseURL(baseURL))
			}
			provider, err := dellproaistudio.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "dockermodelrunner",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []dockermodelrunner.Option
			if baseURL != "" {
				opts = append(opts, dockermodelrunner.WithBaseURL(baseURL))
			}
			provider, err := dockermodelrunner.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "fireworks",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []fireworks.Option
			if baseURL != "" {
				opts = append(opts, fireworks.WithBaseURL(baseURL))
			}
			provider, err := fireworks.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "foundry",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []foundry.Option
			if baseURL != "" {
				opts = append(opts, foundry.WithBaseURL(baseURL))
			}
			provider, err := foundry.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "genericopenai",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []genericopenai.Option
			if baseURL != "" {
				opts = append(opts, genericopenai.WithBaseURL(baseURL))
			}
			provider, err := genericopenai.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "giteeai",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []giteeai.Option
			if baseURL != "" {
				opts = append(opts, giteeai.WithBaseURL(baseURL))
			}
			provider, err := giteeai.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "google",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []google.Option
			if baseURL != "" {
				opts = append(opts, google.WithBaseURL(baseURL))
			}
			provider, err := google.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "groq",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []groq.Option
			if baseURL != "" {
				opts = append(opts, groq.WithBaseURL(baseURL))
			}
			provider, err := groq.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "huggingface",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []huggingface.Option
			if baseURL != "" {
				opts = append(opts, huggingface.WithBaseURL(baseURL))
			}
			provider, err := huggingface.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "kimi",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []kimi.Option
			if baseURL != "" {
				opts = append(opts, kimi.WithBaseURL(baseURL))
			}
			provider, err := kimi.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "koboldcpp",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []koboldcpp.Option
			if baseURL != "" {
				opts = append(opts, koboldcpp.WithBaseURL(baseURL))
			}
			provider, err := koboldcpp.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "lemonade",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []lemonade.Option
			if baseURL != "" {
				opts = append(opts, lemonade.WithBaseURL(baseURL))
			}
			provider, err := lemonade.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "litellm",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []litellm.Option
			if baseURL != "" {
				opts = append(opts, litellm.WithBaseURL(baseURL))
			}
			provider, err := litellm.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "lmstudio",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []lmstudio.Option
			if baseURL != "" {
				opts = append(opts, lmstudio.WithBaseURL(baseURL))
			}
			provider, err := lmstudio.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "localai",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []localai.Option
			if baseURL != "" {
				opts = append(opts, localai.WithBaseURL(baseURL))
			}
			provider, err := localai.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "minimax",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []minimax.Option
			if baseURL != "" {
				opts = append(opts, minimax.WithBaseURL(baseURL))
			}
			provider, err := minimax.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "mistral",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []mistral.Option
			if baseURL != "" {
				opts = append(opts, mistral.WithBaseURL(baseURL))
			}
			provider, err := mistral.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "novita",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []novita.Option
			if baseURL != "" {
				opts = append(opts, novita.WithBaseURL(baseURL))
			}
			provider, err := novita.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "nvidianim",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []nvidianim.Option
			if baseURL != "" {
				opts = append(opts, nvidianim.WithBaseURL(baseURL))
			}
			provider, err := nvidianim.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "ollama",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []ollama.Option
			if baseURL != "" {
				opts = append(opts, ollama.WithBaseURL(baseURL))
			}
			provider, err := ollama.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "openai",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []openai.Option
			if baseURL != "" {
				opts = append(opts, openai.WithBaseURL(baseURL))
			}
			provider, err := openai.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "openrouter",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []openrouter.Option
			if baseURL != "" {
				opts = append(opts, openrouter.WithBaseURL(baseURL))
			}
			provider, err := openrouter.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "perplexity",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []perplexity.Option
			if baseURL != "" {
				opts = append(opts, perplexity.WithBaseURL(baseURL))
			}
			provider, err := perplexity.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "ppio",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []ppio.Option
			if baseURL != "" {
				opts = append(opts, ppio.WithBaseURL(baseURL))
			}
			provider, err := ppio.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "privatemode",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []privatemode.Option
			if baseURL != "" {
				opts = append(opts, privatemode.WithBaseURL(baseURL))
			}
			provider, err := privatemode.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "qwen",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []qwen.Option
			if baseURL != "" {
				opts = append(opts, qwen.WithBaseURL(baseURL))
			}
			provider, err := qwen.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "sambanova",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []sambanova.Option
			if baseURL != "" {
				opts = append(opts, sambanova.WithBaseURL(baseURL))
			}
			provider, err := sambanova.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "textgenwebui",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []textgenwebui.Option
			if baseURL != "" {
				opts = append(opts, textgenwebui.WithBaseURL(baseURL))
			}
			provider, err := textgenwebui.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "together",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []together.Option
			if baseURL != "" {
				opts = append(opts, together.WithBaseURL(baseURL))
			}
			provider, err := together.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "vercel",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []vercel.Option
			if baseURL != "" {
				opts = append(opts, vercel.WithBaseURL(baseURL))
			}
			provider, err := vercel.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "voyage",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []voyage.Option
			if baseURL != "" {
				opts = append(opts, voyage.WithBaseURL(baseURL))
			}
			provider, err := voyage.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "wenxin",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []wenxin.Option
			if baseURL != "" {
				opts = append(opts, wenxin.WithBaseURL(baseURL))
			}
			provider, err := wenxin.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "xai",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []xai.Option
			if baseURL != "" {
				opts = append(opts, xai.WithBaseURL(baseURL))
			}
			provider, err := xai.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "zai",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []zai.Option
			if baseURL != "" {
				opts = append(opts, zai.WithBaseURL(baseURL))
			}
			provider, err := zai.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
	{
		ID: "zhipu",
		New: func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error) {
			var opts []zhipu.Option
			if baseURL != "" {
				opts = append(opts, zhipu.WithBaseURL(baseURL))
			}
			provider, err := zhipu.New(apiKey, opts...)
			if err != nil {
				return nil, err
			}
			return provider.LanguageModel(ctx, modelID)
		},
	},
}

// builtin 是 provider id → 构造器的单一清单；byID 在包初始化时从这里建索引。
var builtin = append(baseBuiltin, presetBuiltinEntries()...)
