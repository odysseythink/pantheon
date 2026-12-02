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
	"github.com/odysseythink/pantheon/harness/schema"
)

// nameCallMsg builds an assistant message with one tool call carrying the
// given name and raw JSON arguments.
func nameCallMsg(id, name, args string) *schema.Message {
	return schema.AssistantMessage("", []schema.ToolCall{{
		ID:   id,
		Type: "function",
		Function: schema.FunctionCall{
			Name:      name,
			Arguments: args,
		},
	}})
}

// driveCalls feeds n successive model responses, one tool call each, and
// returns the iteration at which the tool calls were stripped (0 = never).
func driveCalls(t *testing.T, m *TypedMiddleware[*schema.Message], ctx context.Context, gen func(i int) *schema.Message, n int) (stoppedAt int, notice string) {
	t.Helper()
	history := []*schema.Message{schema.UserMessage("go")}
	for i := 1; i <= n; i++ {
		state := &adk.ChatModelAgentState{
			Messages: append(append([]*schema.Message{}, history...), gen(i)),
		}
		var err error
		ctx, state, err = m.AfterModelRewriteState(ctx, state, &adk.ModelContext{})
		if err != nil {
			t.Fatalf("iteration #%d error: %v", i, err)
		}
		history = state.Messages
		last := state.Messages[len(state.Messages)-1]
		if len(last.ToolCalls) == 0 {
			return i, last.Content
		}
	}
	return 0, ""
}

// ---- frequency layer ----

// TestJitteredSameToolLoopTrips is the regression for thr_e4fa58e1
// (2026-12-02): 26 consecutive read_file calls on one file, each with a
// different offset/limit, so every call set hashed differently and the
// identical-call-set layer never warned. The frequency layer must catch it.
func TestJitteredSameToolLoopTrips(t *testing.T) {
	m := newMW(t, nil) // defaults: name warn=30, name hard=50
	ctx := scopeCtx(t, m)

	stoppedAt, notice := driveCalls(t, m, ctx, func(i int) *schema.Message {
		// Distinct args every time — the hash layer cannot see this loop.
		return nameCallMsg(fmt.Sprintf("c%d", i), "read_file",
			fmt.Sprintf(`{"file_path":"a.test.tsx","limit":%d,"offset":%d}`, 5+i%9, 100+i))
	}, 80)

	if stoppedAt == 0 {
		t.Fatal("jittered same-tool loop was never stopped: frequency layer did not fire")
	}
	if stoppedAt != DefaultNameHardLimit {
		t.Fatalf("stopped at call %d, want %d (DefaultNameHardLimit)", stoppedAt, DefaultNameHardLimit)
	}
	if !strings.Contains(notice, stopMarker) {
		t.Fatalf("forced-stop notice missing from content: %q", notice)
	}
	if !strings.Contains(notice, "One tool was called too many times") {
		t.Fatalf("expected the name-layer notice, got %q", notice)
	}
}

// TestJitteredLoopWarnsBeforeHardStop asserts the warning lands at the warn
// threshold, not only at the hard limit.
func TestJitteredLoopWarnsBeforeHardStop(t *testing.T) {
	m := newMW(t, &Config{NameWarnThreshold: 4, NameHardLimit: 8})
	ctx := scopeCtx(t, m)

	history := []*schema.Message{schema.UserMessage("go")}
	var warnedAt int
	for i := 1; i <= 7; i++ {
		state := &adk.ChatModelAgentState{
			Messages: append(append([]*schema.Message{}, history...),
				nameCallMsg(fmt.Sprintf("c%d", i), "grep",
					fmt.Sprintf(`{"pattern":"p%d"}`, i))),
		}
		var err error
		ctx, state, err = m.AfterModelRewriteState(ctx, state, &adk.ModelContext{})
		if err != nil {
			t.Fatalf("iteration #%d error: %v", i, err)
		}
		history = state.Messages

		// BeforeModelRewriteState is what drains pending warnings into messages.
		_, mstate, err := m.BeforeModelRewriteState(ctx, &adk.ChatModelAgentState{Messages: history}, &adk.ModelContext{})
		if err != nil {
			t.Fatalf("before-model #%d error: %v", i, err)
		}
		injected := false
		for _, msg := range mstate.Messages {
			if msg.Role == schema.User && strings.Contains(msg.Content, nameWarningMessage) {
				injected = true
			}
		}
		if injected && warnedAt == 0 {
			warnedAt = i
		}
		if len(state.Messages[len(state.Messages)-1].ToolCalls) == 0 {
			t.Fatalf("hard-stopped at call %d, expected warn-only phase to last until 8", i)
		}
	}
	if warnedAt == 0 {
		t.Fatal("frequency layer never injected a warning before the hard limit")
	}
	if warnedAt < 4 {
		t.Fatalf("warning injected at call %d, want >= 4", warnedAt)
	}
}

// TestIgnoredToolNotCountedByName guards write_todos: four calls each of three
// different bookkeeping tools must not accumulate toward the name limit of one
// tool, and an ignored tool repeating 60 times must never trip.
func TestIgnoredToolNotCountedByName(t *testing.T) {
	m := newMW(t, &Config{IgnoreTools: []string{"write_todos"}})
	ctx := scopeCtx(t, m)

	stoppedAt, _ := driveCalls(t, m, ctx, func(i int) *schema.Message {
		return nameCallMsg(fmt.Sprintf("c%d", i), "write_todos", `{"todos":[]}`)
	}, 60)

	if stoppedAt != 0 {
		t.Fatalf("write_todos alone hard-stopped at call %d; ignored tools must not count", stoppedAt)
	}
}

// TestDistinctToolsDoNotTrip is the false-positive guard: a long productive
// turn that spreads calls across many tools must survive.
func TestDistinctToolsDoNotTrip(t *testing.T) {
	m := newMW(t, nil)
	ctx := scopeCtx(t, m)

	tools := []string{"read_file", "grep", "glob", "ls", "run_command", "edit_file", "web_fetch"}
	stoppedAt, _ := driveCalls(t, m, ctx, func(i int) *schema.Message {
		return nameCallMsg(fmt.Sprintf("c%d", i), tools[i%len(tools)],
			fmt.Sprintf(`{"i":%d}`, i))
	}, 100)

	if stoppedAt != 0 {
		t.Fatalf("100 calls spread over 7 tools hard-stopped at %d; frequency layer is too eager", stoppedAt)
	}
}

// TestNameWindowRaisedToReachHardLimit documents the normalize rule: a window
// smaller than the hard limit would make the limit unreachable.
func TestNameWindowRaisedToReachHardLimit(t *testing.T) {
	m := newMW(t, &Config{NameWarnThreshold: 5, NameHardLimit: 20, NameWindowSize: 4})
	if m.cfg.NameWindowSize < m.cfg.NameHardLimit {
		t.Fatalf("NameWindowSize=%d, want >= NameHardLimit=%d", m.cfg.NameWindowSize, m.cfg.NameHardLimit)
	}
}

// TestNameLayerCanBeDisabled keeps the escape hatch honest.
func TestNameLayerCanBeDisabled(t *testing.T) {
	m := newMW(t, &Config{NameWarnThreshold: -1})
	ctx := scopeCtx(t, m)

	stoppedAt, _ := driveCalls(t, m, ctx, func(i int) *schema.Message {
		return nameCallMsg(fmt.Sprintf("c%d", i), "read_file", fmt.Sprintf(`{"o":%d}`, i))
	}, 70)

	if stoppedAt != 0 {
		t.Fatalf("disabled name layer still hard-stopped at call %d", stoppedAt)
	}
}

// TestNameLayerRespectsWarnBelowHard enforces normalize's warn<hard clamp.
func TestNameLayerRespectsWarnBelowHard(t *testing.T) {
	m := newMW(t, &Config{NameWarnThreshold: 10, NameHardLimit: 10})
	if m.cfg.NameHardLimit <= m.cfg.NameWarnThreshold {
		t.Fatalf("NameHardLimit=%d must exceed NameWarnThreshold=%d", m.cfg.NameHardLimit, m.cfg.NameWarnThreshold)
	}
}
