package oauth

import (
	"net/http"
	"net/url"
	"testing"
)

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return parsed.Query()
}

func decodeForm(r *http.Request, into *map[string]any) error {
	if err := r.ParseForm(); err != nil {
		return err
	}
	out := map[string]any{}
	for k, v := range r.PostForm {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	*into = out
	return nil
}
