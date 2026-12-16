package websearch

// REST provider family: a provider registry keyed on env vars (TAVILY_API_KEY,
// BRAVE_API_KEY, GOOGLE_API_KEY+GOOGLE_CSE_ID, MOONSHOT_API_KEY) with the
// zero-config searchfree fallback. The same provider implementations back the
// runtime web_search tool and the one-shot probe behind
// POST /api/search/{provider}/test (search_probe parity).

import (
	"strings"
)

// ErrorType classifies provider failures so UIs can key their messaging off a
// small stable enum instead of matching strings: auth_error | timeout |
// network_error | invalid_config | unknown.
type ErrorType string

const (
	ErrAuth          ErrorType = "auth_error"
	ErrTimeout       ErrorType = "timeout"
	ErrNetwork       ErrorType = "network_error"
	ErrInvalidConfig ErrorType = "invalid_config"
	ErrUnknown       ErrorType = "unknown"
)

// Error is a classified provider failure.
type Error struct {
	Type ErrorType
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

// Provider describes one REST web-search backend. Endpoint is a struct field
// (not a constant) so tests can point a provider at an httptest server.
type Provider struct {
	ID           string
	Name         string
	RequiredKeys []string
	Endpoint     string
}

// Providers is the canonical REST registry, in priority order: Select picks
// the first entry whose env keys are all present; searchfree has none and is
// the always-available fallback. Tests may rewrite Endpoint entries
// (save/restore).
var Providers = []Provider{
	{ID: "tavily", Name: "Tavily", RequiredKeys: []string{"TAVILY_API_KEY"}, Endpoint: "https://api.tavily.com/search"},
	{ID: "brave", Name: "Brave", RequiredKeys: []string{"BRAVE_API_KEY"}, Endpoint: "https://api.search.brave.com/res/v1/web/search"},
	{ID: "google", Name: "Google", RequiredKeys: []string{"GOOGLE_API_KEY", "GOOGLE_CSE_ID"}, Endpoint: "https://www.googleapis.com/customsearch/v1"},
	{ID: "kimi", Name: "Kimi", RequiredKeys: []string{"MOONSHOT_API_KEY"}, Endpoint: "https://api.moonshot.cn/v1/chat/completions"},
	{ID: "searchfree", Name: "SearchFree", RequiredKeys: nil, Endpoint: "https://searchfree.site/api/search"},
}

// Kimi search talks to the Moonshot chat-completions endpoint. The open
// platform splits CN and international sites and keys are site-bound: a
// platform.kimi.com key only works against api.moonshot.cn, a
// platform.kimi.ai key only against api.moonshot.ai, cross-site calls fail
// 401 Invalid Authentication. Default is the CN site; MOONSHOT_BASE_URL
// overrides (international: https://api.moonshot.ai/v1).
const kimiDefaultChatURL = "https://api.moonshot.cn/v1/chat/completions"

// kimiDefaultModel is the search default; MOONSHOT_SEARCH_MODEL overrides.
const kimiDefaultModel = "moonshot-v1-128k"

// kimiCodeKeyPrefix marks Kimi Code (membership coding plan) keys. They only
// work on api.kimi.com/coding, which does not expose the open platform's web
// search, so probing them inevitably returns 401 — better to say so up front
// than to surface a bare auth error.
const kimiCodeKeyPrefix = "sk-kimi-"

// KimiChatURL resolves the chat-completions address Kimi search should hit.
func KimiChatURL(env map[string]string) string {
	base := strings.TrimRight(strings.TrimSpace(env["MOONSHOT_BASE_URL"]), "/")
	if base == "" {
		return kimiDefaultChatURL
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

func kimiModel(env map[string]string) string {
	if m := strings.TrimSpace(env["MOONSHOT_SEARCH_MODEL"]); m != "" {
		return m
	}
	return kimiDefaultModel
}

// kimiEndpoint resolves who sets the address: tests and self-hosted gateways
// rewrite Provider.Endpoint and that explicit override wins; everything else
// resolves from env (CN site by default, MOONSHOT_BASE_URL to switch).
func kimiEndpoint(p Provider, env map[string]string) string {
	if p.Endpoint != "" && p.Endpoint != kimiDefaultChatURL {
		return p.Endpoint
	}
	return KimiChatURL(env)
}

// validate blocks "obviously misconfigured" errors before the request, saving
// a round trip and giving the user an actionable message.
func validate(p Provider, env map[string]string) error {
	if p.ID != "kimi" {
		return nil
	}
	if strings.HasPrefix(strings.TrimSpace(env["MOONSHOT_API_KEY"]), kimiCodeKeyPrefix) {
		return &Error{Type: ErrAuth, Msg: "这是 Kimi Code（会员编程套餐）的 key（sk-kimi- 开头），" +
			"只能在 https://api.kimi.com/coding 上调用模型，不能用于联网搜索。" +
			"搜索要走开放平台：国内站 platform.kimi.com（端点 api.moonshot.cn）或" +
			"国际站 platform.kimi.ai（端点 api.moonshot.ai），两边的 key 与余额互不通用。"}
	}
	return nil
}

// Lookup returns the canonical REST provider by id.
func Lookup(id string) (Provider, bool) {
	for _, p := range Providers {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}

// Missing lists the provider's required env keys absent from env.
func Missing(env map[string]string, p Provider) []string {
	var out []string
	for _, k := range p.RequiredKeys {
		if strings.TrimSpace(env[k]) == "" {
			out = append(out, k)
		}
	}
	return out
}

// PreferredSettingKey is the settings key storing the user's "preferred search
// source" (a provider id like "tavily"). Referenced by both the API (write
// validation) and the runtime tool (read on every web_search call) via this
// one constant so the two cannot drift.
const PreferredSettingKey = "web_search_provider"

// BuiltinProviderID is the zero-config fallback search id. It is not a choice
// (there is no credential to configure); it only appears when no third-party
// source is available.
const BuiltinProviderID = "searchfree"

// Select picks the provider for the runtime web_search tool: the first
// third-party provider whose env keys are all configured, else searchfree
// (a configured third-party replaces the builtin zero-config search).
func Select(env map[string]string) Provider {
	return SelectPreferred(env, "")
}

// SelectPreferred layers an explicit user preference on top of the automatic
// priority: the preferred provider wins when it exists and its credentials
// are complete, otherwise selection falls back.
//
// Falling back instead of erroring is deliberate — a user who picked Tavily
// and later revoked its key should land on the next configured source (or the
// builtin search), not lose search outright. An expired preference must not
// read as a feature outage.
func SelectPreferred(env map[string]string, preferred string) Provider {
	if preferred = strings.TrimSpace(preferred); preferred != "" && preferred != BuiltinProviderID {
		if p, ok := Lookup(preferred); ok && len(Missing(env, p)) == 0 {
			return p
		}
	}
	for _, p := range Providers {
		if p.ID == BuiltinProviderID {
			continue
		}
		if len(Missing(env, p)) == 0 {
			return p
		}
	}
	p, _ := Lookup(BuiltinProviderID)
	return p
}

// SelectableProviders returns the third-party providers a user can explicitly
// pick (builtin fallback excluded), in automatic-priority order; feeds the
// settings UI options.
func SelectableProviders() []Provider {
	out := make([]Provider, 0, len(Providers))
	for _, p := range Providers {
		if p.ID == BuiltinProviderID {
			continue
		}
		out = append(out, p)
	}
	return out
}
