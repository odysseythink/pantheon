package sources

// catwalk.go — Catwalk v2/providers 目录适配器：全量响应一次拉取，供多个
// 映射 scope 复用。只读公开源；缺失的 scope 缺席结果。

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/odysseythink/pantheon/core"
	"github.com/odysseythink/pantheon/modelcatalog"
	"github.com/odysseythink/pantheon/utils/catwalk"
)

type catwalkSource struct {
	client  modelcatalog.Doer
	baseURL string
}

// NewCatwalk builds the Catwalk adapter. baseURL is injectable for tests.
func NewCatwalk(client modelcatalog.Doer, baseURL string) modelcatalog.Source {
	return &catwalkSource{client: client, baseURL: baseURL}
}

func (s *catwalkSource) ID() modelcatalog.SourceID { return modelcatalog.SourceCatwalk }

func (s *catwalkSource) Fetch(ctx context.Context, targets []modelcatalog.Target) ([]modelcatalog.Result, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	entries, err := catwalk.ListRemoteModels(ctx, s.client, s.baseURL)
	if err != nil {
		return nil, fmt.Errorf("catwalk: %w", err)
	}
	now := time.Now()
	results := make([]modelcatalog.Result, 0, len(targets))
	for _, target := range targets {
		models, ok := entries[target.Scope]
		if !ok {
			continue // scope 在 catwalk 无目录：缺席（不是权威空）
		}
		obs := modelcatalog.Observation{
			Key:         modelcatalog.Key{Source: modelcatalog.SourceCatwalk, Scope: target.Scope},
			ConfirmedAt: now,
			CheckedAt:   now,
		}
		for _, cm := range models {
			obs.Models = append(obs.Models, catwalkToModel(cm))
		}
		results = append(results, modelcatalog.Result{Observation: obs})
	}
	return results, nil
}

func catwalkToModel(cm core.Model) modelcatalog.Model {
	m := modelcatalog.Model{ID: cm.ID}
	if cm.Name != "" {
		m.Name = modelcatalog.Value[string]{Data: cm.Name, Present: true}
	}
	if cm.ContextWindow > 0 {
		m.ContextWindow = modelcatalog.Value[int]{Data: int(cm.ContextWindow), Present: true}
	}
	if cm.DefaultMaxTokens > 0 {
		m.MaxOutputTokens = modelcatalog.Value[int]{Data: int(cm.DefaultMaxTokens), Present: true}
	}
	m.Reasoning = modelcatalog.Value[bool]{Data: cm.CanReason, Present: true}
	if len(cm.ReasoningLevels) > 0 {
		efforts := append([]string(nil), cm.ReasoningLevels...)
		m.ReasoningConfig = modelcatalog.Value[modelcatalog.ReasoningConfig]{
			Data:    modelcatalog.ReasoningConfig{Efforts: efforts, DefaultEffort: cm.DefaultReasoningEffort},
			Present: true,
		}
	}
	if raw, err := json.Marshal(cm); err == nil {
		m.Raw = raw
	}
	return m
}
