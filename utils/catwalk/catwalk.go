package catwalk

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/odysseythink/pantheon/core"
)

var catwalkBaseURL = "https://catwalk.charm.land"

// GetBaseURL returns the current catwalk base URL.
func GetBaseURL() string { return catwalkBaseURL }

// SetBaseURL sets the catwalk base URL. Returns the previous value.
func SetBaseURL(url string) string {
	prev := catwalkBaseURL
	catwalkBaseURL = url
	return prev
}

var (
	cacheData   []providerEntry
	cacheExpiry time.Time
	cacheMu     sync.RWMutex
	cacheTTL    = 5 * time.Minute
)

type providerEntry struct {
	ID     string       `json:"id"`
	Models []core.Model `json:"models"`
}

var providerIDMapping = map[string]string{
	"google": "gemini",
	"kimi":   "kimi-coding",
}

// ListModels returns the list of models for the given provider.
// When baseURL is non-empty the vendor API is queried directly; this avoids
// catwalk returning the vendor's official model list when the user has
// configured a custom endpoint (self-hosted, proxy, etc.).
// When baseURL is empty it tries catwalk first (with caching), then falls
// back to the vendor API.
func ListModels(ctx context.Context, providerName, apiKey, baseURL string) ([]core.Model, error) {
	if baseURL != "" {
		return fallbackToProvider(ctx, providerName, apiKey, baseURL)
	}
	models, err := listFromCatwalk(ctx, providerName)
	if err == nil && len(models) > 0 {
		return models, nil
	}
	return fallbackToProvider(ctx, providerName, apiKey, baseURL)
}

func listFromCatwalk(ctx context.Context, providerName string) ([]core.Model, error) {
	cacheMu.RLock()
	if time.Now().Before(cacheExpiry) && len(cacheData) > 0 {
		defer cacheMu.RUnlock()
		return matchProvider(cacheData, providerName)
	}
	cacheMu.RUnlock()

	cacheMu.Lock()
	defer cacheMu.Unlock()

	if time.Now().Before(cacheExpiry) && len(cacheData) > 0 {
		return matchProvider(cacheData, providerName)
	}

	entries, err := fetchCatwalk(ctx)
	if err != nil {
		return nil, err
	}
	cacheData = entries
	cacheExpiry = time.Now().Add(cacheTTL)

	return matchProvider(cacheData, providerName)
}

// ListRemoteModels 仅拉取 Catwalk 的公开 /v2/providers 目录（无缓存、无
// 回退），返回 provider id → 模型列表，供目录库的 Catwalk 来源适配器批量
// 复用。旧的 ListModels 继续使用缓存与厂商回退行为。
func ListRemoteModels(ctx context.Context, client interface {
	Do(*http.Request) (*http.Response, error)
}, baseURL string) (map[string][]core.Model, error) {
	url := strings.TrimRight(baseURL, "/") + "/v2/providers"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("catwalk: %w", ErrCatwalkUnavailable)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("catwalk: HTTP %d: %w", resp.StatusCode, ErrCatwalkUnavailable)
	}
	var entries []providerEntry
	dec := json.NewDecoder(io.LimitReader(resp.Body, 8<<20))
	if err := dec.Decode(&entries); err != nil {
		return nil, fmt.Errorf("catwalk decode: %w", err)
	}
	out := make(map[string][]core.Model, len(entries))
	for _, entry := range entries {
		out[entry.ID] = entry.Models
	}
	return out, nil
}

func fetchCatwalk(ctx context.Context) ([]providerEntry, error) {
	url := catwalkBaseURL + "/v2/providers"
	entries, err := core.HttpClientCall[[]providerEntry](ctx, http.MethodGet, url, nil, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("catwalk: %w", ErrCatwalkUnavailable)
	}
	return entries, nil
}

func matchProvider(entries []providerEntry, providerName string) ([]core.Model, error) {
	catwalkID, ok := providerIDMapping[providerName]
	if !ok {
		catwalkID = providerName
	}
	for _, entry := range entries {
		if entry.ID == catwalkID {
			if len(entry.Models) > 0 {
				return entry.Models, nil
			}
			return nil, ErrProviderNotFound
		}
	}
	return nil, ErrProviderNotFound
}
