package sources

// vendor.go — 厂商 /models 发现适配器。凭据仅存在于请求执行范围：API key
// 只进 Authorization 头，不进观测、错误或日志。来源 scope 用本站点 ID。

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/odysseythink/pantheon/modelcatalog"
)

// VendorTarget 是一次厂商探测的执行目标。凭据字段只被请求执行读取。
type VendorTarget struct {
	// Endpoint 是完整的厂商模型列表端点（如 https://api.x.com/v1/models）。
	Endpoint string
	// APIKey 为空时匿名尝试。
	APIKey string
	// Protocol 保留协议族（openai/anthropic/...）；首版统一按 openai
	// {data:[{id}]} 形状解析。
	Protocol string
}

type vendorSource struct {
	client modelcatalog.Doer
	// resolve 把站点 scope 解析成执行目标；返回 false = 该站点未配置探测。
	resolve func(context.Context, string) (VendorTarget, bool)
}

// NewVendor builds the vendor discovery adapter.
func NewVendor(client modelcatalog.Doer, resolve func(context.Context, string) (VendorTarget, bool)) modelcatalog.Source {
	return &vendorSource{client: client, resolve: resolve}
}

func (s *vendorSource) ID() modelcatalog.SourceID { return modelcatalog.SourceVendor }

func (s *vendorSource) Fetch(ctx context.Context, targets []modelcatalog.Target) ([]modelcatalog.Result, error) {
	var (
		results []modelcatalog.Result
		errs    []string
	)
	now := time.Now()
	for _, target := range targets {
		vt, ok := s.resolve(ctx, target.Scope)
		if !ok {
			continue // 未配置探测的站点缺席
		}
		models, err := s.fetchOne(ctx, vt)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", target.Scope, err))
			continue
		}
		results = append(results, modelcatalog.Result{Observation: modelcatalog.Observation{
			Key:         modelcatalog.Key{Source: modelcatalog.SourceVendor, Scope: target.Scope},
			Models:      models,
			ConfirmedAt: now,
			CheckedAt:   now,
		}})
	}
	if len(errs) > 0 {
		return results, fmt.Errorf("vendor probe: %s", strings.Join(errs, "; "))
	}
	return results, nil
}

func (s *vendorSource) fetchOne(ctx context.Context, vt VendorTarget) ([]modelcatalog.Model, error) {
	req, err := newRequest(ctx, "GET", vt.Endpoint)
	if err != nil {
		return nil, err
	}
	if vt.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+vt.APIKey)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		// 网络错误可能回显 URL；Endpoint 不含凭据（凭据只在头里）。
		return nil, err
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
		return nil, err
	}
	payload, err := decodeJSON[struct {
		Data []map[string]any `json:"data"`
	}](resp.Body, maxSourceBody)
	if err != nil {
		return nil, err
	}
	var out []modelcatalog.Model
	for _, entry := range payload.Data {
		id, _ := entry["id"].(string)
		if strings.TrimSpace(id) == "" {
			continue
		}
		m := modelcatalog.Model{ID: id}
		// 思考元数据（kimi coding-plan 形状，见 ParseReasoningMeta）：
		// 有声明就带上，无声明保持零值。
		if reasoning, cfg, _ := modelcatalog.ParseReasoningMeta(entry); reasoning {
			m.Reasoning = modelcatalog.Value[bool]{Data: true, Present: true}
			m.ReasoningConfig = modelcatalog.Value[modelcatalog.ReasoningConfig]{Data: cfg, Present: true}
		}
		out = append(out, m)
	}
	return out, nil
}
