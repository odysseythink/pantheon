// Package sources adapts the public model directories (models.dev, pi.dev,
// Catwalk) and vendor model discovery to the modelcatalog.Source interface.
// Credentials only exist inside a vendor request's execution scope; they
// never enter observations or errors.
package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

const maxSourceBody = 32 << 20

// decodeJSON bounds and strictly decodes one JSON body.
func decodeJSON[T any](body io.Reader, maxBytes int64) (T, error) {
	var out T
	raw, err := io.ReadAll(io.LimitReader(body, maxBytes))
	if err != nil {
		return out, fmt.Errorf("read body: %w", err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("decode: %w", err)
	}
	return out, nil
}

// checkStatus maps non-2xx responses to errors.
func checkStatus(resp *http.Response) error {
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func newRequest(ctx context.Context, method, url string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	return req, nil
}
