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
	"testing"

	"github.com/odysseythink/pantheon/harness/adk"
	"github.com/odysseythink/pantheon/harness/schema"
)

// ---- structured cap events (CapInfo) ----

// TestCapInfoFromCallSetLayer: the hash layer's hard stop must report which
// layer fired, the tripping call set, and the observed repeat count — the
// host (odyBox) persists this to escalate across turns.
func TestCapInfoFromCallSetLayer(t *testing.T) {
	var got CapInfo
	var fired int
	m := newMW(t, &Config{OnLoopCapped: func(_ context.Context, info CapInfo) {
		got = info
		fired++
	}})
	ctx := scopeCtx(t, m)

	driveCalls(t, m, ctx, func(i int) *schema.Message {
		return nameCallMsg(fmt.Sprintf("c%d", i), "read_file", `{"file_path":"a.tsx","offset":1,"limit":10}`)
	}, 10)
	if _, err := m.AfterAgent(ctx, &adk.ChatModelAgentState{}); err != nil {
		t.Fatalf("AfterAgent: %v", err)
	}

	if fired != 1 {
		t.Fatalf("OnLoopCapped fired %d times, want 1", fired)
	}
	if got.Layer != CapLayerCallSet {
		t.Fatalf("Layer = %q, want %q", got.Layer, CapLayerCallSet)
	}
	if got.Count < DefaultHardLimit {
		t.Fatalf("Count = %d, want >= %d", got.Count, DefaultHardLimit)
	}
	if len(got.Calls) != 1 {
		t.Fatalf("Calls len = %d, want 1", len(got.Calls))
	}
	if got.Calls[0].Name != "read_file" {
		t.Fatalf("Calls[0].Name = %q, want read_file", got.Calls[0].Name)
	}
	if got.Calls[0].Args != `{"file_path":"a.tsx","offset":1,"limit":10}` {
		t.Fatalf("Calls[0].Args = %q, raw args must be preserved", got.Calls[0].Args)
	}
}

// TestCapInfoFromNameLayer: the frequency layer must report its own layer
// tag, the offending tool name, and the name-window count.
func TestCapInfoFromNameLayer(t *testing.T) {
	var got CapInfo
	m := newMW(t, &Config{OnLoopCapped: func(_ context.Context, info CapInfo) { got = info }})
	ctx := scopeCtx(t, m)

	driveCalls(t, m, ctx, func(i int) *schema.Message {
		return nameCallMsg(fmt.Sprintf("c%d", i), "read_file",
			fmt.Sprintf(`{"file_path":"a.tsx","offset":%d}`, i))
	}, DefaultNameHardLimit+5)
	if _, err := m.AfterAgent(ctx, &adk.ChatModelAgentState{}); err != nil {
		t.Fatalf("AfterAgent: %v", err)
	}

	if got.Layer != CapLayerToolName {
		t.Fatalf("Layer = %q, want %q", got.Layer, CapLayerToolName)
	}
	if got.ToolName != "read_file" {
		t.Fatalf("ToolName = %q, want read_file", got.ToolName)
	}
	if got.Count != DefaultNameHardLimit {
		t.Fatalf("Count = %d, want %d", got.Count, DefaultNameHardLimit)
	}
}

// ---- seeded scopes: one loop budget across continuation runs ----

// seedCtx stamps a run scope seeded by the caller (the host reuses a seed so
// continuation runs of one user turn share a single loop budget).
func seedCtx(t *testing.T, m adk.ChatModelAgentMiddleware, parent context.Context, seed string) context.Context {
	t.Helper()
	ctx, _, err := m.BeforeAgent(WithScopeSeed(parent, seed), &adk.ChatModelAgentContext{})
	if err != nil {
		t.Fatalf("BeforeAgent: %v", err)
	}
	return ctx
}

// TestScopeSeedSharesBudgetAcrossRuns: two runs of the same seeded scope must
// see one combined window — 3 identical calls in run 1 + 2 in run 2 trip the
// 5-call hard stop in run 2's second call.
func TestScopeSeedSharesBudgetAcrossRuns(t *testing.T) {
	m := newMW(t, nil)
	loopCall := func(i int) *schema.Message {
		return nameCallMsg(fmt.Sprintf("c%d", i), "echo", `"x"`)
	}

	run1 := seedCtx(t, m, context.Background(), "thr_x:turn_1")
	if stoppedAt, _ := driveCalls(t, m, run1, loopCall, 3); stoppedAt != 0 {
		t.Fatalf("run 1 stopped at %d, want no stop before the shared hard limit", stoppedAt)
	}
	if _, err := m.AfterAgent(run1, &adk.ChatModelAgentState{}); err != nil {
		t.Fatalf("AfterAgent(run1): %v", err)
	}

	run2 := seedCtx(t, m, context.Background(), "thr_x:turn_1")
	if stoppedAt, _ := driveCalls(t, m, run2, loopCall, 5); stoppedAt != 2 {
		t.Fatalf("run 2 stopped at %d, want 2 (3+2 = %d shared)", stoppedAt, DefaultHardLimit)
	}
}

// TestScopeSeedIsolation: different seeds keep independent budgets — run 2
// with a fresh seed must not inherit run 1's three calls.
func TestScopeSeedIsolation(t *testing.T) {
	m := newMW(t, nil)
	loopCall := func(i int) *schema.Message {
		return nameCallMsg(fmt.Sprintf("c%d", i), "echo", `"x"`)
	}

	run1 := seedCtx(t, m, context.Background(), "thr_x:turn_1")
	driveCalls(t, m, run1, loopCall, 3)
	if _, err := m.AfterAgent(run1, &adk.ChatModelAgentState{}); err != nil {
		t.Fatalf("AfterAgent(run1): %v", err)
	}

	run2 := seedCtx(t, m, context.Background(), "thr_x:turn_2")
	if stoppedAt, _ := driveCalls(t, m, run2, loopCall, 3); stoppedAt != 0 {
		t.Fatalf("run 2 stopped at %d, want no stop: different seeds must not share counts", stoppedAt)
	}
}

// TestScopeSeedDoesNotLeakIntoNestedRuns: a subagent run executes under a ctx
// that already carries a run scope; even with the same seed value it must get
// its own fresh budget, or one host loop would instantly cap every child.
func TestScopeSeedDoesNotLeakIntoNestedRuns(t *testing.T) {
	m := newMW(t, nil)
	loopCall := func(i int) *schema.Message {
		return nameCallMsg(fmt.Sprintf("c%d", i), "echo", `"x"`)
	}

	hostCtx := seedCtx(t, m, context.Background(), "thr_x:turn_1")
	// Host burns 4 of the 5 shared slots.
	if stoppedAt, _ := driveCalls(t, m, hostCtx, loopCall, 4); stoppedAt != 0 {
		t.Fatalf("host stopped at %d, want no stop yet", stoppedAt)
	}

	// The subagent inherits the stamped host ctx (framework contract) but must
	// not share the host's budget: two of its own calls stay far below 5.
	childCtx := seedCtx(t, m, hostCtx, "thr_x:turn_1")
	if stoppedAt, _ := driveCalls(t, m, childCtx, loopCall, 2); stoppedAt != 0 {
		t.Fatalf("nested run stopped at %d, want 0: seed must not leak into nested runs", stoppedAt)
	}

	// Host's next call is the 5th in its own window and must still stop it.
	if stoppedAt, _ := driveCalls(t, m, hostCtx, loopCall, 1); stoppedAt != 1 {
		t.Fatalf("host stopped at %d, want 1: host budget must survive the nested run", stoppedAt)
	}
}
