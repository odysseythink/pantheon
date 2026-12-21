package modelcatalog_test

// 扩展性证明：第三方调用方用自定义 SourceID、独立内存 Repository 和公开
// 接口注册测试来源，无需修改合并器与服务即可产生可查询的站点记录。

import (
	"context"
	"testing"
	"time"

	"github.com/odysseythink/pantheon/modelcatalog"
)

type fixtureSource struct{}

func (fixtureSource) ID() modelcatalog.SourceID { return modelcatalog.SourceID("fixture") }

func (fixtureSource) Fetch(_ context.Context, targets []modelcatalog.Target) ([]modelcatalog.Result, error) {
	var results []modelcatalog.Result
	for _, target := range targets {
		results = append(results, modelcatalog.Result{Observation: modelcatalog.Observation{
			Key: modelcatalog.Key{
				Source: modelcatalog.SourceID("fixture"),
				Scope:  target.Scope,
			},
			ConfirmedAt: time.Now(),
			Models: []modelcatalog.Model{{
				ID:            "fixture-model",
				Name:          modelcatalog.Value[string]{Data: "Fixture Model", Present: true},
				ContextWindow: modelcatalog.Value[int]{Data: 64000, Present: true},
			}},
		}})
	}
	return results, nil
}

type memRepo struct {
	state modelcatalog.State
	found bool
}

func (r *memRepo) Load(context.Context) (modelcatalog.State, bool, error) {
	return r.state, r.found, nil
}

func (r *memRepo) Commit(_ context.Context, state modelcatalog.State) error {
	r.state = state
	r.found = true
	return nil
}

func TestCustomSourceAndRepository(t *testing.T) {
	seed := modelcatalog.Seed{
		Version:  "ext-seed",
		Snapshot: modelcatalog.Snapshot{Sites: []modelcatalog.Site{{ID: "fixture-site"}}},
	}
	policy := modelcatalog.Policy{
		Version: modelcatalog.CatalogRulesVersion,
		Sites: map[string]modelcatalog.SitePolicy{
			"fixture-site": {Bindings: []modelcatalog.Binding{
				{Key: modelcatalog.Key{Source: modelcatalog.SourceID("fixture"), Scope: "fixture-provider"}, AllowAdd: true},
			}},
		},
	}
	repo := &memRepo{}
	svc, err := modelcatalog.Open(context.Background(), modelcatalog.Config{
		Repository: repo,
		Seed:       seed,
		Policy:     policy,
		Sources:    []modelcatalog.Source{fixtureSource{}},
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	report, err := svc.Refresh(context.Background(), modelcatalog.RefreshRequest{
		Keys: []modelcatalog.Key{{Source: modelcatalog.SourceID("fixture"), Scope: "fixture-provider"}},
	})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if !report.Published {
		t.Fatal("custom source refresh must publish")
	}
	models := svc.Snapshot().Models("fixture-site")
	if len(models) != 1 || models[0].ID != "fixture-model" {
		t.Fatalf("fixture-site models = %+v, want fixture-model", models)
	}
	if models[0].ContextWindow.Data != 64000 {
		t.Fatalf("context = %d, want 64000", models[0].ContextWindow.Data)
	}
	// 提交进入独立内存 Repository（不依赖任何内置实现）。
	if !repo.found || repo.state.SeedVersion != "ext-seed" {
		t.Fatalf("custom repository must hold the committed state: found=%v state=%+v", repo.found, repo.state.SeedVersion)
	}
	if _, ok := repo.state.Observations[modelcatalog.Key{Source: modelcatalog.SourceID("fixture"), Scope: "fixture-provider"}]; !ok {
		t.Fatal("custom source observation must be committed")
	}
}
