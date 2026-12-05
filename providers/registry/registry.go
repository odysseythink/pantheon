// Package registry 是 pantheon provider 构造的单一来源：provider id（与
// providers/ 下的包名、odyBox 模型目录的 provider id 都是同一个字符串）→
// 「apiKey + 可选 baseURL 覆盖 + 模型 id」→ core.LanguageModel。
//
// 为什么单列成包：provider 的构造入口此前在每个消费方各写一份——odyBox 的
// odyGame 模型目录自带十家构造闭包，chat 侧另有一份按 kind 的 switch。每加
// 一家 provider 就要在两处同步改，漏一处是「模型列表里有、选它却 404」的
// 静默故障。收敛后新增 provider = 加 provider 包 + 在 builtin.go 加一条。
//
// 登记的是同构入口（New(apiKey string, opts ...Option) + WithBaseURL）；
// 构造形状不同、带产品语义的包（azure/bedrock/native/localonnx/
// openaicompat）不在此列，见 builtin.go 头注。
package registry

import (
	"context"

	"github.com/odysseythink/pantheon/core"
)

// Factory 构造一个 provider 的 LanguageModel。baseURL 非空时覆盖该 provider
// 的默认端点（自建网关/中转）；modelID 是 provider 自己的模型 id。
type Factory func(ctx context.Context, apiKey, baseURL, modelID string) (core.LanguageModel, error)

// Entry 是一家内置 provider 的注册项。
type Entry struct {
	ID  string
	New Factory
}

// byID 是 builtin 的索引；注册表在包初始化时建一次，查询无锁。
var byID = func() map[string]Entry {
	index := make(map[string]Entry, len(builtin))
	for _, entry := range builtin {
		index[entry.ID] = entry
	}
	return index
}()

// Lookup 按 provider id 找构造器（id 即 pantheon 的 provider 包名）。
func Lookup(id string) (Entry, bool) {
	entry, ok := byID[id]
	return entry, ok
}

// Entries 按登记顺序返回全部内置 provider（目录/诊断用）。
func Entries() []Entry { return builtin }

// IDs 返回全部内置 provider 的 id（测试与诊断用）。
func IDs() []string {
	ids := make([]string, 0, len(builtin))
	for _, entry := range builtin {
		ids = append(ids, entry.ID)
	}
	return ids
}
