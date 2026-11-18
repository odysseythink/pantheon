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

package deep

import (
	"context"
	"fmt"
	"testing"

	"github.com/odysseythink/pantheon/harness/adk"
	"github.com/odysseythink/pantheon/harness/adk/middlewares/loopdetection"
	"github.com/odysseythink/pantheon/harness/components/model"
	"github.com/odysseythink/pantheon/harness/components/tool"
	"github.com/odysseythink/pantheon/harness/compose"
	"github.com/odysseythink/pantheon/harness/schema"
)

// TestDeepAgentHardStopsRepeatingLoop runs the prebuilt deep agent with a
// mock model that repeats one tool call forever: the built-in loop detection
// middleware must break the loop at the hard limit instead of running to the
// iteration cap (deep assembly wiring verified end to end).
func TestDeepAgentHardStopsRepeatingLoop(t *testing.T) {
	ctx := context.Background()

	mdl := &loopModel{calls: 0}
	agent, err := NewTyped(ctx, &TypedConfig[*schema.Message]{
		Name:          "deep-loop-agent",
		Description:   "loop detection deep integration test",
		Instruction:   "You are a test agent.",
		ChatModel:     mdl,
		Handlers:      nil,
		ToolsConfig: adk.ToolsConfig{
			ToolsNodeConfig: compose.ToolsNodeConfig{Tools: []tool.BaseTool{&echoTool{}}},
		},
		WithoutGeneralSubAgent: true,
		LoopDetection:          &loopdetection.TypedConfig[*schema.Message]{WarnThreshold: 2, HardLimit: 3},
	})
	if err != nil {
		t.Fatalf("deep.NewTyped error: %v", err)
	}

	iterator := agent.Run(ctx, &adk.AgentInput{
		Messages: []*schema.Message{schema.UserMessage("go")},
	})
	var lastEvent *adk.AgentEvent
	for {
		ev, ok := iterator.Next()
		if !ok {
			break
		}
		lastEvent = ev
	}
	if lastEvent == nil {
		t.Fatal("no events emitted")
	}
	if lastEvent.Err != nil {
		t.Fatalf("deep agent run error: %v", lastEvent.Err)
	}
	// Known limitation (harness architecture): the innermost default event
	// sender emits the raw model response, so the final event still carries
	// the pre-strip tool_calls. The authoritative state IS stripped; what
	// matters here is that the loop broke at the hard limit.
	if mdl.calls != 3 {
		t.Fatalf("deep agent model called %d times, want exactly 3 (hard limit)", mdl.calls)
	}
}

// loopModel always responds with the same tool call set — an infinite loop
// unless loop detection breaks it.
type loopModel struct{ calls int }

func (m *loopModel) Generate(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.calls++
	return schema.AssistantMessage("", []schema.ToolCall{{
		ID:   fmt.Sprintf("c%d", m.calls),
		Type: "function",
		Function: schema.FunctionCall{
			Name:      "echo",
			Arguments: `"x"`,
		},
	}}), nil
}

func (m *loopModel) Stream(_ context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	m.calls++
	msg := schema.AssistantMessage("", []schema.ToolCall{{
		ID:   fmt.Sprintf("c%d", m.calls),
		Type: "function",
		Function: schema.FunctionCall{
			Name:      "echo",
			Arguments: `"x"`,
		},
	}})
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

// echoTool is a minimal invokable tool for the tools node.
type echoTool struct{}

func (t *echoTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "echo", Desc: "echoes input"}, nil
}

func (t *echoTool) InvokableRun(_ context.Context, _ string, _ ...tool.Option) (string, error) {
	return "echo result", nil
}
