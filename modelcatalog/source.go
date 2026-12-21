package modelcatalog

import (
	"context"
	"net/http"
)

// Source is one catalog upstream: it turns a batch of scope targets into
// per-scope observations. Fetch returns one Result per successfully confirmed
// scope; unconfirmed scopes are absent from the results. A batch-level error
// may coexist with already-successful scopes.
type Source interface {
	ID() SourceID
	Fetch(ctx context.Context, targets []Target) ([]Result, error)
}

// Target is one scope to refresh. Cached carries the committed observation
// for conditional requests (validators); nil means no cache.
type Target struct {
	Scope  string
	Cached *Observation
}

// Result carries the fresh observation for one scope.
type Result struct {
	Observation Observation
}

// Doer is the injectable HTTP executor (matches *http.Client).
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}
