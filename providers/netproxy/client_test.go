package netproxy

// NewClient 是 daemon 出网客户端的唯一工厂；这里钉住它的两条约定：
// Transport 必须是共享代理 Transport，超时语义（0 = 由 ctx 决定）不能漂。

import (
	"testing"
	"time"
)

// TestNewClientUsesSharedProxyTransport 工厂必须把 Transport 接到共享代理决策上，
// 否则调用方换成 NewClient 后仍会直连（受限网络下就是「连不上」）。
func TestNewClientUsesSharedProxyTransport(t *testing.T) {
	client := NewClient(15 * time.Second)
	if client.Transport != Transport() {
		t.Fatalf("client transport = %v, want the shared proxy transport", client.Transport)
	}
	if client.Timeout != 15*time.Second {
		t.Fatalf("timeout = %v", client.Timeout)
	}
	if client.CheckRedirect != nil {
		t.Fatalf("factory must not impose a redirect policy: it is caller semantics")
	}
}

// TestNewClientZeroTimeoutMeansContextOnly 长任务（流式 TTS、轮询式 3D）用 0：
// 客户端级超时会把还在出帧的响应掐断，时限该由调用方 ctx 给。
func TestNewClientZeroTimeoutMeansContextOnly(t *testing.T) {
	if timeout := NewClient(0).Timeout; timeout != 0 {
		t.Fatalf("timeout = %v, want 0 (no client-level deadline)", timeout)
	}
}
