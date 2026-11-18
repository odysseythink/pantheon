/*
 * Copyright 2026 CloudWeGo Authors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package loopdetection

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/odysseythink/pantheon/harness/adk"
	"github.com/odysseythink/pantheon/harness/compose"
	"github.com/odysseythink/pantheon/harness/components/model"
	"github.com/odysseythink/pantheon/harness/components/tool"
	"github.com/odysseythink/pantheon/harness/schema"
)

const (
	warnMarker = "[LOOP DETECTED]"
	stopMarker = "[FORCED STOP]"
)

// ---- test helpers ----

func newMW(t *testing.T, cfg *Config) *TypedMiddleware[*schema.Message] {
	t.Helper()
	m, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	typed, ok := m.(*TypedMiddleware[*schema.Message])
	if !ok {
		t.Fatalf("New() returned %T, want *TypedMiddleware[*schema.Message]", m)
	}
	return typed
}

// scopeCtx runs BeforeAgent to stamp a fresh run scope into ctx, mirroring
// how the framework stamps one per agent run.
func scopeCtx(t *testing.T, m adk.ChatModelAgentMiddleware) context.Context {
	t.Helper()
	ctx, _, err := m.BeforeAgent(context.Background(), &adk.ChatModelAgentContext{})
	if err != nil {
		t.Fatalf("BeforeAgent() error: %v", err)
	}
	return ctx
}

func toolCallMsg(id string) *schema.Message {
	return schema.AssistantMessage("", []schema.ToolCall{{
		ID:   id,
		Type: "function",
		Function: schema.FunctionCall{
			Name:      "echo",
			Arguments: `"x"`,
		},
	}})
}

// hookState builds a state whose last message is the model response carrying
// tool calls, preceded by a user message (mirrors a real turn).
func hookState() *adk.ChatModelAgentState {
	return &adk.ChatModelAgentState{
		Messages: []*schema.Message{
			schema.UserMessage("go"),
			toolCallMsg("c1"),
		},
	}
}

// modelResponseState re-derives a state with a fresh model response appended,
// simulating successive model iterations.
func modelResponseState(history []*schema.Message, id string) *adk.ChatModelAgentState {
	msgs := make([]*schema.Message, 0, len(history)+1)
	msgs = append(msgs, history...)
	msgs = append(msgs, toolCallMsg(id))
	return &adk.ChatModelAgentState{Messages: msgs}
}

// ---- ① warn threshold: warning queued, injected at next model call ----

func TestWarnThresholdQueuesWarningForNextModelCall(t *testing.T) {
	m := newMW(t, nil) // defaults: warn=3, hard=5, window=20
	ctx := scopeCtx(t, m)

	// Three identical model responses carrying the same tool call set.
	for i := 0; i < 3; i++ {
		var err error
		ctx, _, err = m.AfterModelRewriteState(ctx, hookState(), &adk.ModelContext{})
		if err != nil {
			t.Fatalf("AfterModelRewriteState #%d error: %v", i, err)
		}
	}

	// The next model call's message list ends with ToolMessage responses for
	// the previous assistant tool_calls (pairing already complete).
	state := &adk.ChatModelAgentState{
		Messages: []*schema.Message{
			schema.UserMessage("go"),
			toolCallMsg("c1"),
			schema.ToolMessage("echo result", "c1"),
		},
	}
	ctx, after, err := m.BeforeModelRewriteState(ctx, state, &adk.ModelContext{})
	if err != nil {
		t.Fatalf("BeforeModelRewriteState error: %v", err)
	}

	last := after.Messages[len(after.Messages)-1]
	if last.Role != schema.User {
		t.Fatalf("injected warning role = %q, want user", last.Role)
	}
	if !strings.Contains(last.Content, warnMarker) {
		t.Fatalf("injected warning content %q missing marker %q", last.Content, warnMarker)
	}
	// Pairing intact: the ToolMessage response must still directly precede
	// the appended warning, and no existing message may be mutated.
	if n := len(after.Messages); n != 4 {
		t.Fatalf("messages length = %d, want 4 (3 original + 1 warning)", n)
	}
	if after.Messages[2].Role != schema.Tool || after.Messages[2].ToolCallID != "c1" {
		t.Fatalf("tool response at [2] disturbed: role=%q toolCallID=%q", after.Messages[2].Role, after.Messages[2].ToolCallID)
	}
	// Drain-once: a subsequent model call must not see the warning again.
	_, after2, err := m.BeforeModelRewriteState(ctx, state, &adk.ModelContext{})
	if err != nil {
		t.Fatalf("second BeforeModelRewriteState error: %v", err)
	}
	if last2 := after2.Messages[len(after2.Messages)-1]; strings.Contains(last2.Content, warnMarker) {
		t.Fatalf("warning drained twice: last content %q", last2.Content)
	}
}

// ---- ② hard limit: tool_calls stripped, agent loop terminates naturally ----

func TestHardLimitStripsToolCallsAndRecordsStopReason(t *testing.T) {
	m := newMW(t, &Config{WarnThreshold: 2, HardLimit: 4})
	ctx := scopeCtx(t, m)

	history := []*schema.Message{schema.UserMessage("go")}
	var after *adk.ChatModelAgentState
	for i := 0; i < 4; i++ {
		state := modelResponseState(history, fmt.Sprintf("c%d", i))
		var err error
		ctx, after, err = m.AfterModelRewriteState(ctx, state, &adk.ModelContext{})
		if err != nil {
			t.Fatalf("AfterModelRewriteState #%d error: %v", i, err)
		}
		history = after.Messages
	}

	last := after.Messages[len(after.Messages)-1]
	if len(last.ToolCalls) != 0 {
		t.Fatalf("hard stop left %d tool_calls on the response, want 0", len(last.ToolCalls))
	}
	if !strings.Contains(last.Content, stopMarker) {
		t.Fatalf("forced-stop notice missing from content %q", last.Content)
	}
	// Earlier messages untouched (nothing rewritten before the response).
	if after.Messages[0].Content != "go" {
		t.Fatalf("history mutated: [0].Content = %q", after.Messages[0].Content)
	}
	if got := m.ConsumeStopReason(ctx); got != "loop_capped" {
		t.Fatalf("ConsumeStopReason = %q, want loop_capped", got)
	}
	if got := m.ConsumeStopReason(ctx); got != "" {
		t.Fatalf("ConsumeStopReason not consumed once: %q", got)
	}
}

// TestAgentLoopTerminatesOnHardStop runs a real ChatModelAgent with a mock
// model that repeats one tool call forever. The hard stop must end the loop
// with a final text answer (no ErrExceedMaxIterations).
func TestAgentLoopTerminatesOnHardStop(t *testing.T) {
	ctx := context.Background()

	mdl := &loopModel{}
	mw, err := New(ctx, &Config{WarnThreshold: 2, HardLimit: 3})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:          "loop-agent",
		Description:   "loop detection integration test",
		Instruction:   "You are a test agent.",
		Model:         mdl,
		MaxIterations: 10,
		Handlers:      []adk.ChatModelAgentMiddleware{mw},
		ToolsConfig: adk.ToolsConfig{
			ToolsNodeConfig: compose.ToolsNodeConfig{Tools: []tool.BaseTool{&echoTool{}}},
		},
	})
	if err != nil {
		t.Fatalf("NewChatModelAgent error: %v", err)
	}

	iterator := agent.Run(ctx, &adk.AgentInput{
		Messages: []*schema.Message{schema.UserMessage("go")},
	})
	lastEvent := drainEvents(iterator)
	if lastEvent == nil {
		t.Fatal("no events emitted")
	}
	if lastEvent.Err != nil {
		t.Fatalf("agent run error: %v (hard stop must terminate naturally, not raise)", lastEvent.Err)
	}
	// Known limitation (harness architecture): the innermost default event
	// sender emits the raw model response, so the final event still carries
	// the pre-strip tool_calls. The authoritative state IS stripped (hook
	// test above); what matters here is that the loop broke at the hard
	// limit instead of running to MaxIterations.
	if mdl.calls != 3 {
		t.Fatalf("model called %d times, want exactly 3 (hard limit) — loop must break there, not run to MaxIterations=10", mdl.calls)
	}
}

// ---- ③ scope isolation: runs never share budgets or pending warnings ----

func TestScopesAreIsolated(t *testing.T) {
	m := newMW(t, &Config{WarnThreshold: 2, HardLimit: 3})
	ctxA := scopeCtx(t, m)
	ctxB := scopeCtx(t, m)

	// Saturate scope A up to (but not including) its hard limit; a warning
	// becomes pending for A's next model call.
	var afterA *adk.ChatModelAgentState
	for i := 0; i < 2; i++ {
		var err error
		ctxA, afterA, err = m.AfterModelRewriteState(ctxA, hookState(), &adk.ModelContext{})
		if err != nil {
			t.Fatalf("scope A AfterModelRewriteState #%d error: %v", i, err)
		}
	}
	lastA := afterA.Messages[len(afterA.Messages)-1]
	if len(lastA.ToolCalls) == 0 {
		t.Fatal("scope A unexpectedly hard-stopped before its hard limit")
	}

	// Scope B: one identical call set — fresh budget, tool calls untouched.
	stateB := hookState()
	ctxB, afterB, err := m.AfterModelRewriteState(ctxB, stateB, &adk.ModelContext{})
	if err != nil {
		t.Fatalf("scope B AfterModelRewriteState error: %v", err)
	}
	if len(afterB.Messages[len(afterB.Messages)-1].ToolCalls) == 0 {
		t.Fatal("scope B response wrongly stripped by scope A's budget")
	}

	// B's next model call must not inherit A's pending warning.
	_, afterB2, err := m.BeforeModelRewriteState(ctxB, stateB, &adk.ModelContext{})
	if err != nil {
		t.Fatalf("scope B BeforeModelRewriteState error: %v", err)
	}
	if last := afterB2.Messages[len(afterB2.Messages)-1]; strings.Contains(last.Content, warnMarker) {
		t.Fatalf("warning leaked across scopes: %q", last.Content)
	}

	// A's hard stop still fires on A's third identical set.
	ctxA, afterA3, err := m.AfterModelRewriteState(ctxA, hookState(), &adk.ModelContext{})
	if err != nil {
		t.Fatalf("scope A hard iteration error: %v", err)
	}
	if len(afterA3.Messages[len(afterA3.Messages)-1].ToolCalls) != 0 {
		t.Fatal("scope A hard stop did not fire at its own hard limit")
	}
	if got := m.ConsumeStopReason(ctxA); got != "loop_capped" {
		t.Fatalf("scope A stop reason = %q, want loop_capped", got)
	}
	if got := m.ConsumeStopReason(ctxB); got != "" {
		t.Fatalf("scope B stop reason = %q, want empty", got)
	}
}

// ---- window semantics: distinct call sets never accumulate a count ----

func TestDistinctCallSetsDoNotTrip(t *testing.T) {
	m := newMW(t, &Config{WarnThreshold: 3, HardLimit: 5})
	ctx := scopeCtx(t, m)

	history := []*schema.Message{schema.UserMessage("go")}
	for i := 0; i < 10; i++ {
		state := &adk.ChatModelAgentState{
			Messages: append(append([]*schema.Message{}, history...),
				schema.AssistantMessage("", []schema.ToolCall{{
					ID:   fmt.Sprintf("c%d", i),
					Type: "function",
					Function: schema.FunctionCall{
						Name:      "echo",
						Arguments: fmt.Sprintf(`"v%d"`, i), // distinct args each time
					},
				}})),
		}
		var err error
		ctx, state, err = m.AfterModelRewriteState(ctx, state, &adk.ModelContext{})
		if err != nil {
			t.Fatalf("iteration #%d error: %v", i, err)
		}
		history = state.Messages
		last := state.Messages[len(state.Messages)-1]
		if len(last.ToolCalls) == 0 {
			t.Fatalf("iteration #%d: distinct call sets wrongly hard-stopped", i)
		}
		if got := m.ConsumeStopReason(ctx); got != "" {
			t.Fatalf("iteration #%d: unexpected stop reason %q", i, got)
		}
	}
}

// ---- fakes ----

// loopModel always responds with the same tool call set — an infinite loop
// unless the middleware breaks it.
type loopModel struct{ calls int }

func (m *loopModel) Generate(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.calls++
	return toolCallMsg(fmt.Sprintf("c%d", m.calls)), nil
}

func (m *loopModel) Stream(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	m.calls++
	return schema.StreamReaderFromArray([]*schema.Message{toolCallMsg(fmt.Sprintf("c%d", m.calls))}), nil
}

// echoTool is a minimal invokable tool for the tools node.
type echoTool struct{}

func (t *echoTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "echo", Desc: "echoes input"}, nil
}

func (t *echoTool) InvokableRun(_ context.Context, _ string, _ ...tool.Option) (string, error) {
	return "echo result", nil
}

func drainEvents(iterator *adk.AsyncIterator[*adk.AgentEvent]) *adk.AgentEvent {
	var last *adk.AgentEvent
	for {
		ev, ok := iterator.Next()
		if !ok {
			break
		}
		last = ev
	}
	return last
}
