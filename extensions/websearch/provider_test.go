package websearch

import "testing"

func TestSelectPrefersConfiguredThirdParty(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"no keys falls back to searchfree", map[string]string{}, "searchfree"},
		{"tavily key selects tavily", map[string]string{"TAVILY_API_KEY": "k"}, "tavily"},
		{"blank key does not count", map[string]string{"TAVILY_API_KEY": "  "}, "searchfree"},
		{"tavily beats brave", map[string]string{"TAVILY_API_KEY": "k", "BRAVE_API_KEY": "b"}, "tavily"},
		{"google needs both keys", map[string]string{"GOOGLE_API_KEY": "k"}, "searchfree"},
		{"google with both keys", map[string]string{"GOOGLE_API_KEY": "k", "GOOGLE_CSE_ID": "cx"}, "google"},
		{"kimi key selects kimi", map[string]string{"MOONSHOT_API_KEY": "m"}, "kimi"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Select(tc.env).ID; got != tc.want {
				t.Fatalf("Select(%v) = %s, want %s", tc.env, got, tc.want)
			}
		})
	}
}

// SelectPreferred: an explicit choice beats the automatic priority, but only
// while its credentials are complete — revoking the key must fall back, not
// break search outright (an unexpected consequence when the user revokes
// authorization).
func TestSelectPreferred(t *testing.T) {
	both := map[string]string{"TAVILY_API_KEY": "k", "BRAVE_API_KEY": "b"}
	cases := []struct {
		name      string
		env       map[string]string
		preferred string
		want      string
	}{
		{"empty preference keeps auto order", both, "", "tavily"},
		{"preference overrides auto order", both, "brave", "brave"},
		{"preference is trimmed", both, "  brave  ", "brave"},
		{"unconfigured preference falls back", map[string]string{"TAVILY_API_KEY": "k"}, "brave", "tavily"},
		{"unknown preference falls back", both, "duckduckgo", "tavily"},
		{"builtin id is not a choice", both, "searchfree", "tavily"},
		{"no keys ignores preference", map[string]string{}, "brave", "searchfree"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SelectPreferred(tc.env, tc.preferred).ID; got != tc.want {
				t.Fatalf("SelectPreferred(%v, %q) = %s, want %s", tc.env, tc.preferred, got, tc.want)
			}
		})
	}
}

// SelectableProviders feeds the settings UI options: builtin fallback has no
// credential to configure and must not appear in the "pick a source" list.
func TestSelectableProvidersExcludesBuiltin(t *testing.T) {
	list := SelectableProviders()
	if len(list) != len(Providers)-1 {
		t.Fatalf("selectable = %d providers, want %d (builtin excluded)", len(list), len(Providers)-1)
	}
	for _, p := range list {
		if p.ID == BuiltinProviderID {
			t.Fatal("builtin fallback must not be selectable")
		}
	}
}

func TestLookupUnknownProvider(t *testing.T) {
	if _, ok := Lookup("duckduckgo"); ok {
		t.Fatal("unknown provider must not resolve")
	}
	if _, ok := Lookup("tavily"); !ok {
		t.Fatal("tavily must resolve")
	}
}

// Kimi search defaults to the CN endpoint; MOONSHOT_BASE_URL switches sites
// for international keys.
func TestKimiChatURL(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"default is the CN endpoint", map[string]string{}, "https://api.moonshot.cn/v1/chat/completions"},
		{"base url without trailing slash", map[string]string{"MOONSHOT_BASE_URL": "https://api.moonshot.ai/v1"}, "https://api.moonshot.ai/v1/chat/completions"},
		{"base url with trailing slash", map[string]string{"MOONSHOT_BASE_URL": "https://api.moonshot.ai/v1/"}, "https://api.moonshot.ai/v1/chat/completions"},
		{"full endpoint passes through", map[string]string{"MOONSHOT_BASE_URL": "https://gw.example.com/v1/chat/completions"}, "https://gw.example.com/v1/chat/completions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := KimiChatURL(tc.env); got != tc.want {
				t.Fatalf("KimiChatURL(%v) = %s, want %s", tc.env, got, tc.want)
			}
		})
	}
}
