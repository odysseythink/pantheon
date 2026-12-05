package registry

// 注册表的契约：id 唯一、覆盖 odyBox 目录里的十家、构造入口可用、
// 未登记的异构 provider 明确不可查。

import (
	"context"
	"testing"
)

// TestIDsAreUnique 重复 id 会让 Lookup 静默返回先登记的那条。
func TestIDsAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, id := range IDs() {
		if seen[id] {
			t.Fatalf("duplicate provider id %q", id)
		}
		seen[id] = true
	}
	if len(seen) < 30 {
		t.Fatalf("registry covers only %d providers", len(seen))
	}
}

// TestLookupCoversOdyGameCatalog odyGame 模型目录里的十家必须都能查到：
// 目录把它们列出来，构造器丢了就是「能选不能聊」。
func TestLookupCoversOdyGameCatalog(t *testing.T) {
	for _, id := range []string{
		"anthropic", "openai", "google", "deepseek", "kimi",
		"qwen", "zhipu", "xai", "groq", "openrouter",
	} {
		entry, ok := Lookup(id)
		if !ok || entry.New == nil {
			t.Fatalf("provider %q is not registered", id)
		}
		if entry.ID != id {
			t.Fatalf("entry id = %q for lookup %q", entry.ID, id)
		}
	}
}

// TestLookupRejectsUnregistered 异构构造（azure/bedrock/native…）不登记，
// 查询必须明确失败，而不是回落到某个默认 provider。
func TestLookupRejectsUnregistered(t *testing.T) {
	for _, id := range []string{"", "azure", "bedrock", "native", "localonnx", "openaicompat", "nope"} {
		if entry, ok := Lookup(id); ok {
			t.Fatalf("unexpected entry for %q: %+v", id, entry)
		}
	}
}

// TestFactoryBuildsLanguageModel 构造入口要真的产出模型，且 baseURL 覆盖
// 不能报错（自建网关是主要使用场景）。构造本身不出网。
func TestFactoryBuildsLanguageModel(t *testing.T) {
	entry, ok := Lookup("openai")
	if !ok {
		t.Fatal("openai is not registered")
	}
	model, err := entry.New(context.Background(), "test-key", "http://127.0.0.1:1/v1", "gpt-4.1")
	if err != nil {
		t.Fatalf("construct: %v", err)
	}
	if model == nil {
		t.Fatal("factory returned a nil model")
	}
}
