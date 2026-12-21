package sources

// modelsdev.go — models.dev api.json 适配器：全量索引一次拉取，按目标
// provider scope 拆成独立观测。models 键缺失或 null 是"未知语义"（该
// scope 未确认，缺席结果）；显式空对象是权威空目录（Unavailable 观测）。

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/odysseythink/pantheon/modelcatalog"
)

// devReasoningOptions 接受上游数组与旧观测里的对象；可用 effort 档位优先于
// toggle（与 odyBox providersync 的既有语义一致）。
type devReasoningOptions struct {
	Type   string   `json:"type"`
	Values []string `json:"values"`
}

func (opts *devReasoningOptions) UnmarshalJSON(data []byte) error {
	type option devReasoningOptions
	data = trimJSONSpace(data)
	*opts = devReasoningOptions{}
	entries := []json.RawMessage{data}
	if len(data) > 0 && data[0] == '[' {
		if err := json.Unmarshal(data, &entries); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		var candidate option
		if json.Unmarshal(entry, &candidate) != nil {
			continue
		}
		switch candidate.Type {
		case "effort":
			for _, value := range candidate.Values {
				if value != "" {
					*opts = devReasoningOptions(candidate)
					return nil
				}
			}
		case "toggle":
			opts.Type = "toggle"
		}
	}
	return nil
}

func trimJSONSpace(data []byte) []byte {
	start, end := 0, len(data)
	for start < end && (data[start] == ' ' || data[start] == '\t' || data[start] == '\n' || data[start] == '\r') {
		start++
	}
	for end > start && (data[end-1] == ' ' || data[end-1] == '\t' || data[end-1] == '\n' || data[end-1] == '\r') {
		end--
	}
	return data[start:end]
}

type devModel struct {
	Name       string `json:"name"`
	Modalities struct {
		Input []string `json:"input"`
	} `json:"modalities"`
	Limit struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
	Reasoning        *bool               `json:"reasoning"`
	ReasoningOptions devReasoningOptions `json:"reasoning_options"`
}

type devProvider struct {
	// Models 为 nil = 键缺失或 null（未确认）；非 nil（可为空）= 已确认。
	Models map[string]devModel `json:"models"`
}

type modelsDevSource struct {
	client   modelcatalog.Doer
	endpoint string
}

// NewModelsDev builds the models.dev adapter. endpoint is the full api.json
// URL (injectable for tests).
func NewModelsDev(client modelcatalog.Doer, endpoint string) modelcatalog.Source {
	return &modelsDevSource{client: client, endpoint: endpoint}
}

func (s *modelsDevSource) ID() modelcatalog.SourceID { return modelcatalog.SourceModelsDev }

func (s *modelsDevSource) Fetch(ctx context.Context, targets []modelcatalog.Target) ([]modelcatalog.Result, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	req, err := newRequest(ctx, "GET", s.endpoint)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("models.dev: %w", err)
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return nil, fmt.Errorf("models.dev: %w", err)
	}
	index, err := decodeJSON[map[string]devProvider](resp.Body, maxSourceBody)
	if err != nil {
		return nil, fmt.Errorf("models.dev %w", err)
	}

	now := time.Now()
	results := make([]modelcatalog.Result, 0, len(targets))
	for _, target := range targets {
		entry, ok := index[target.Scope]
		if !ok || entry.Models == nil {
			continue // 未确认 scope 缺席
		}
		obs := modelcatalog.Observation{
			Key:         modelcatalog.Key{Source: modelcatalog.SourceModelsDev, Scope: target.Scope},
			ConfirmedAt: now,
			CheckedAt:   now,
		}
		if len(entry.Models) == 0 {
			obs.Unavailable = true // 显式空对象：权威空目录
			results = append(results, modelcatalog.Result{Observation: obs})
			continue
		}
		for _, id := range slices.Sorted(maps.Keys(entry.Models)) {
			obs.Models = append(obs.Models, devToModel(id, entry.Models[id]))
		}
		results = append(results, modelcatalog.Result{Observation: obs})
	}
	return results, nil
}

func devToModel(id string, dm devModel) modelcatalog.Model {
	m := modelcatalog.Model{ID: id}
	if dm.Name != "" {
		m.Name = modelcatalog.Value[string]{Data: dm.Name, Present: true}
	}
	if dm.Limit.Context >= 4096 && dm.Limit.Context < 8<<20 {
		m.ContextWindow = modelcatalog.Value[int]{Data: dm.Limit.Context, Present: true}
	}
	if dm.Limit.Output > 0 && dm.Limit.Output < 8<<20 && (dm.Limit.Context == 0 || dm.Limit.Output < dm.Limit.Context) {
		m.MaxOutputTokens = modelcatalog.Value[int]{Data: dm.Limit.Output, Present: true}
	}
	if len(dm.Modalities.Input) > 0 {
		m.Input = modelcatalog.Value[[]string]{Data: append([]string(nil), dm.Modalities.Input...), Present: true}
	}
	if dm.Reasoning != nil {
		m.Reasoning = modelcatalog.Value[bool]{Data: *dm.Reasoning, Present: true}
	}
	opts := dm.ReasoningOptions
	switch {
	case opts.Type == "effort" && len(opts.Values) > 0:
		m.ReasoningConfig = modelcatalog.Value[modelcatalog.ReasoningConfig]{
			Data:    modelcatalog.ReasoningConfig{Efforts: append([]string(nil), opts.Values...)},
			Present: true,
		}
	case opts.Type == "toggle":
		m.ReasoningConfig = modelcatalog.Value[modelcatalog.ReasoningConfig]{
			Data:    modelcatalog.ReasoningConfig{ToggleOnly: true},
			Present: true,
		}
	}
	if !m.Reasoning.Present && m.ReasoningConfig.Present {
		m.Reasoning = modelcatalog.Value[bool]{Data: true, Present: true}
	}
	if raw, err := json.Marshal(dm); err == nil {
		m.Raw = raw
	}
	return m
}
