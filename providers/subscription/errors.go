// Package subscription — 订阅模型（ChatGPT plan 等）的 provider 层机制：
// stateless OpenAI Responses 客户端（payload 特化、30MB 图片预算、SSE 解析）
// 与实现 harness model.ToolCallingChatModel 的订阅 ChatModel 包装器。
//
// 协议事实抄自 learnharness 0.9.3 src/agent/chatgpt-stream.ts（AGPL 项目，
// 只参照协议不改代码——odyBox AGPL 边界，Mentorion 设计 §9-D）：端点
// https://api.openai.com/v1/responses（Bearer = ChatGPT 订阅 access token）、
// payload {model, store:false, stream, instructions, input(system→developer
// 语义), tools:[{type:"namespace",...}]}、图片预算 30MB newest-first 裁剪、
// 一次派发禁重试、Authorization 覆盖禁止。
//
// 错误分类（错误文案映射在 backend gateway，§4 计划）：本包所有错误经
// extensions/errors.Classify 必须判为不可重试——订阅请求一经派发禁止重试。
package subscription

import (
	"fmt"
	"net"
	"net/url"
)

// ErrorKind 是订阅请求失败的分类（用户文案映射的输入）。
type ErrorKind string

const (
	KindAuthExpired ErrorKind = "auth_expired"    // 401/403/expired：凭据失效，需重登
	KindQuota       ErrorKind = "quota"           // 429/quota：订阅额度
	KindInvalidReq  ErrorKind = "invalid_request" // 400/413/422 与其余请求级错误
	KindNetwork     ErrorKind = "network"         // 显式包装——*url.Error 不逃逸成 retryable 分类
	KindAborted     ErrorKind = "aborted"         // ctx 取消 / 租约失效中止
	KindIncomplete  ErrorKind = "incomplete"      // 流未到 response.completed 即终止
)

// Error 是本包所有失败的结构化形态。类型本身不实现 Retryable 语义；
// extensions/errors.Classify 对 unknown 类型判不可重试，KindNetwork 经显式
// 包装避免内里 *url.Error 被上游按网络错误重试。
type Error struct {
	Kind   ErrorKind
	Status int    // HTTP 状态码（0 = 非HTTP）
	Code   string // provider 错误码（request_too_large 等）
	Body   string
	Err    error
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("subscription %s: %s (status=%d)", e.Kind, e.Code, e.Status)
	}
	return fmt.Sprintf("subscription %s (status=%d): %v", e.Kind, e.Status, orNil(e.Err))
}

func (e *Error) Unwrap() error { return e.Err }

func orNil(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// wrapNetwork 显式折断错误链到 *url.Error / net.OpError（Classify 按类型
// 判网络错误可重试——这里只保留文案，丢弃类型）。
func wrapNetwork(err error) *Error {
	reason := ""
	if uerr, ok := err.(*url.Error); ok {
		reason = uerr.Error()
	} else {
		reason = err.Error()
	}
	var _ net.Error // 类型引用仅为注释意图；分类在 Classify 侧
	return &Error{Kind: KindNetwork, Err: fmt.Errorf("connection failed: %s", reason)}
}
