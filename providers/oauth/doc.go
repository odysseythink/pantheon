// Package oauth — OAuth 流程引擎：PKCE、loopback 回调服务器、手工粘贴
// 兜底、token exchange/refresh 与 provider 描述符（anthropic Claude
// Pro/Max、openai Sign in with ChatGPT）。
//
// 自 odyBox backend/internal/odygame/auth_oauth.go 下沉（Mentorion 设计
// §3，2026-12-23）。编排（登录操作状态机、SSE 事件、凭据落盘）属调用方
// ——本包只提供机制与 provider 流程描述符，不碰任何存储。
//
// 网络出口统一走 providers/netproxy（Flows 默认 HTTP client）。
package oauth
