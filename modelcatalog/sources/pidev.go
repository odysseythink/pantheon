package sources

// pidev.go — pi.dev 远程目录适配器：GET {base}/api/models/providers/<id>
// ?types=chat,image,classifier，ETag / Last-Modified 协商缓存。只有缓存体
// 真的背书 validator 时才发条件头；304 保留内容并只推进检查时间，不伪造
// validator；404/501 记权威"无目录"；有效 200 即使缺 Last-Modified 也可用。
// 原始模型条目保留（未知字段不丢，pi CLI 回读不受影响）。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/odysseythink/pantheon/modelcatalog"
)

type piDevSource struct {
	client  modelcatalog.Doer
	baseURL string
}

// NewPiDev builds the pi.dev adapter. baseURL is injectable for tests.
func NewPiDev(client modelcatalog.Doer, baseURL string) modelcatalog.Source {
	return &piDevSource{client: client, baseURL: strings.TrimRight(baseURL, "/")}
}

func (s *piDevSource) ID() modelcatalog.SourceID { return modelcatalog.SourcePiDev }

type piModel struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Reasoning       *bool    `json:"reasoning"`
	ContextWindow   int      `json:"context_window"`
	ContextCamel    int      `json:"contextWindow"`
	ReasoningLevels []string `json:"reasoning_levels"`
	LevelsCamel     []string `json:"reasoningLevels"`
}

func (s *piDevSource) Fetch(ctx context.Context, targets []modelcatalog.Target) ([]modelcatalog.Result, error) {
	var (
		results []modelcatalog.Result
		errs    []string
	)
	now := time.Now()
	for _, target := range targets {
		obs, err := s.fetchOne(ctx, target, now)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", target.Scope, err))
			continue
		}
		results = append(results, modelcatalog.Result{Observation: obs})
	}
	if len(errs) > 0 {
		return results, fmt.Errorf("pi.dev: %s", strings.Join(errs, "; "))
	}
	return results, nil
}

func (s *piDevSource) fetchOne(ctx context.Context, target modelcatalog.Target, now time.Time) (modelcatalog.Observation, error) {
	cached := target.Cached
	hasBody := cached != nil && (len(cached.Models) > 0 || len(cached.RawModels) > 0)
	url := fmt.Sprintf("%s/api/models/providers/%s?types=chat,image,classifier", s.baseURL, target.Scope)
	req, err := newRequest(ctx, "GET", url)
	if err != nil {
		return modelcatalog.Observation{}, err
	}
	req.Header.Set("User-Agent", "pantheon-modelcatalog")
	if hasBody && cached.ETag != "" {
		req.Header.Set("If-None-Match", cached.ETag)
	}
	if hasBody && cached != nil && !cached.LastModified.IsZero() {
		req.Header.Set("If-Modified-Since", cached.LastModified.UTC().Format(http.TimeFormat))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return modelcatalog.Observation{}, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	key := modelcatalog.Key{Source: modelcatalog.SourcePiDev, Scope: target.Scope}
	switch {
	case resp.StatusCode == http.StatusNotModified && hasBody:
		// 304 且缓存可用：保留内容与原确认时间，只推进检查时间，不伪造
		// validator（沿用缓存自己的）。
		obs := modelcatalog.Observation{
			Key:          key,
			Models:       cached.Models,
			RawModels:    cached.RawModels,
			ConfirmedAt:  cached.ConfirmedAt,
			CheckedAt:    now,
			LastModified: cached.LastModified,
			ETag:         cached.ETag,
		}
		return obs, nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNotImplemented:
		// pi.dev 没有这个 provider 的目录：记权威"无"。
		return modelcatalog.Observation{
			Key:         key,
			ConfirmedAt: now,
			CheckedAt:   now,
			Unavailable: true,
		}, nil
	}
	if err := checkStatus(resp); err != nil {
		return modelcatalog.Observation{}, err
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSourceBody))
	if err != nil {
		return modelcatalog.Observation{}, fmt.Errorf("read body: %w", err)
	}
	entries, err := parsePiBody(raw)
	if err != nil {
		return modelcatalog.Observation{}, err
	}
	obs := modelcatalog.Observation{
		Key:         key,
		ConfirmedAt: now,
		CheckedAt:   now,
		RawModels:   entries,
	}
	if etag := resp.Header.Get("ETag"); etag != "" {
		obs.ETag = etag
	}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		if parsed, err := http.ParseTime(lm); err == nil {
			obs.LastModified = parsed
		}
	}
	for _, entry := range entries {
		if model, ok := DecodePiModel(entry); ok {
			obs.Models = append(obs.Models, model)
		}
	}
	return obs, nil
}

// DecodePiModel normalizes one chat entry from pi.dev or its CLI cache.
func DecodePiModel(entry json.RawMessage) (modelcatalog.Model, bool) {
	var probe piModel
	if json.Unmarshal(entry, &probe) != nil || probe.ID == "" {
		return modelcatalog.Model{}, false
	}
	// 只消费 chat 模型（image/classifier 是其他域的形状）。
	if probe.Type != "" && probe.Type != "chat" {
		return modelcatalog.Model{}, false
	}
	m := modelcatalog.Model{ID: probe.ID}
	name := probe.Name
	if name == "" {
		name = probe.ID
	}
	m.Name = modelcatalog.Value[string]{Data: name, Present: true}
	if probe.Reasoning != nil {
		m.Reasoning = modelcatalog.Value[bool]{Data: *probe.Reasoning, Present: true}
	}
	efforts := probe.ReasoningLevels
	if len(efforts) == 0 {
		efforts = probe.LevelsCamel
	}
	if len(efforts) > 0 {
		if !m.Reasoning.Present {
			m.Reasoning = modelcatalog.Value[bool]{Data: true, Present: true}
		}
		m.ReasoningConfig = modelcatalog.Value[modelcatalog.ReasoningConfig]{
			Data:    modelcatalog.ReasoningConfig{Efforts: append([]string(nil), efforts...)},
			Present: true,
		}
	}
	ctxWindow := probe.ContextWindow
	if ctxWindow <= 0 {
		ctxWindow = probe.ContextCamel
	}
	if ctxWindow > 0 {
		m.ContextWindow = modelcatalog.Value[int]{Data: ctxWindow, Present: true}
	}
	m.Raw = append(json.RawMessage(nil), entry...)
	return m, true
}

// parsePiBody 解析 pi.dev 的三种形状：数组 / {models:[...]} / 对象映射。
func parsePiBody(raw []byte) ([]json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("empty model catalog body")
	}
	switch trimmed[0] {
	case '[':
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("invalid model catalog: %w", err)
		}
		return entries, nil
	case '{':
		var parsed map[string]json.RawMessage
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, fmt.Errorf("invalid model catalog: %w", err)
		}
		if models, ok := parsed["models"]; ok {
			var entries []json.RawMessage
			if json.Unmarshal(models, &entries) != nil || entries == nil {
				return nil, fmt.Errorf("invalid model catalog models array")
			}
			return entries, nil
		}
		entries := make([]json.RawMessage, 0, len(parsed))
		for _, key := range slices.Sorted(maps.Keys(parsed)) {
			entries = append(entries, parsed[key])
		}
		return entries, nil
	default:
		return nil, fmt.Errorf("invalid model catalog body")
	}
}
