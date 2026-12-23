package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/odysseythink/pantheon/harness/adk"
	"github.com/odysseythink/pantheon/harness/components/model"
	"github.com/odysseythink/pantheon/harness/components/tool"
	"github.com/odysseythink/pantheon/harness/compose"
	"github.com/odysseythink/pantheon/harness/schema"
)

func healToolArguments(ctx context.Context, name string, arguments string) (string, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(arguments), &m); err != nil || m == nil {
		return arguments, nil
	}
	for _, key := range []string{"propositions", "chains", "links", "hints"} {
		s, ok := m[key].(string)
		if !ok || strings.TrimSpace(s) == "" {
			continue
		}
		var parsed any
		if err := json.Unmarshal([]byte(s), &parsed); err == nil {
			if arr, ok := parsed.([]any); ok {
				m[key] = arr
			}
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return arguments, nil
	}
	return string(b), nil
}

func validateFindingsChains(f SessionFindings, existingIDs map[string]bool) error {
	proposedIDs := make(map[string]bool, len(f.Propositions))
	for _, p := range f.Propositions {
		if strings.TrimSpace(p.ID) == "" {
			return errors.New("propositions: proposition id must be non-empty")
		}
		proposedIDs[p.ID] = true
	}
	for _, c := range f.Chains {
		if len(c.Premises) == 0 {
			return errors.New("chains: premises must list at least one proposition id")
		}
		endpoints := append(append([]string{}, c.Premises...), c.Conclusion)
		for _, id := range endpoints {
			if !proposedIDs[id] && !existingIDs[id] {
				return fmt.Errorf("chains: endpoint %q is neither a proposed proposition id nor an existing node id", id)
			}
		}
		if slices.Contains(c.Premises, c.Conclusion) {
			return fmt.Errorf("chains: conclusion %q cannot also be a premise", c.Conclusion)
		}
	}
	return nil
}

func validateSessionAnchors(f SessionFindings, batchIDs map[string]bool) error {
	for _, p := range f.Propositions {
		if strings.TrimSpace(p.MessageID) == "" {
			return fmt.Errorf("propositions: %q is missing messageId", p.ID)
		}
		if !batchIDs[p.MessageID] {
			return fmt.Errorf("propositions: %q messageId %q is outside this batch", p.ID, p.MessageID)
		}
	}
	return nil
}

type stopOnDoneModel struct {
	base model.BaseModel[*schema.Message]
	done func() bool
}

func (s *stopOnDoneModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	if s.done != nil && s.done() {
		return &schema.Message{Role: schema.Assistant, Content: ""}, nil
	}
	return s.base.Generate(ctx, input, opts...)
}

func (s *stopOnDoneModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	if s.done != nil && s.done() {
		return schema.StreamReaderFromArray([]*schema.Message{{Role: schema.Assistant, Content: ""}}), nil
	}
	return s.base.Stream(ctx, input, opts...)
}

type stopSubmitMiddleware struct {
	*adk.BaseChatModelAgentMiddleware
	done    func() bool
	onUsage func(CallUsage)
}

func (m *stopSubmitMiddleware) WrapModel(ctx context.Context, inner model.BaseModel[*schema.Message], mc *adk.ModelContext) (model.BaseModel[*schema.Message], error) {
	return &stopOnDoneModel{base: inner, done: m.done}, nil
}

func (m *stopSubmitMiddleware) AfterModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, mc *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	if m.onUsage != nil && state != nil && len(state.Messages) > 0 {
		msg := state.Messages[len(state.Messages)-1]
		if msg != nil && msg.Role == schema.Assistant && msg.ResponseMeta != nil && msg.ResponseMeta.Usage != nil {
			u := msg.ResponseMeta.Usage
			m.onUsage(CallUsage{
				InputTokens:     u.PromptTokens,
				OutputTokens:    u.CompletionTokens,
				CacheReadTokens: u.PromptTokenDetails.CachedTokens,
				ReasoningTokens: u.CompletionTokensDetails.ReasoningTokens,
			})
		}
	}
	return ctx, state, nil
}

type submitAgentSpec struct {
	agentName     string
	instruction   string
	userPrompt    string
	model         model.ToolCallingChatModel
	submitTool    tool.BaseTool
	extraTools    []tool.BaseTool
	maxIterations int
	hasResult     func() bool
	onUsage       func(CallUsage)
}

func runSubmitAgent(ctx context.Context, spec submitAgentSpec) error {
	allTools := append([]tool.BaseTool{}, spec.extraTools...)
	if spec.submitTool != nil {
		allTools = append(allTools, spec.submitTool)
	}

	mw := &stopSubmitMiddleware{
		BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{},
		done:                         spec.hasResult,
		onUsage:                      spec.onUsage,
	}
	ag, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:          spec.agentName,
		Description:   spec.agentName,
		Instruction:   spec.instruction,
		Model:         spec.model,
		MaxIterations: spec.maxIterations,
		ToolsConfig: adk.ToolsConfig{
			ToolsNodeConfig: compose.ToolsNodeConfig{
				Tools:                allTools,
				ExecuteSequentially:  true,
				ToolArgumentsHandler: healToolArguments,

				UnknownToolsHandler: func(ctx context.Context, name, input string) (string, error) {
					return errorToolJSON("unknown tool: " + name), nil
				},
			},
		},
		Handlers: []adk.ChatModelAgentMiddleware{mw},
	})
	if err != nil {
		return fmt.Errorf("%s: %w", spec.agentName, err)
	}

	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: ag, EnableStreaming: false})
	iter := runner.Query(ctx, spec.userPrompt)
	sawInterrupt := false
	for {
		ev, ok := iter.Next()
		if !ok {
			break
		}
		if ev == nil {
			continue
		}
		if ev.Action != nil && ev.Action.Interrupted != nil {
			sawInterrupt = true
			break
		}
		if ev.Err != nil {
			if errors.Is(ev.Err, adk.ErrExceedMaxIterations) {
				break
			}
			if spec.hasResult != nil && spec.hasResult() {
				for {
					if _, ok := iter.Next(); !ok {
						break
					}
				}
				break
			}
			return fmt.Errorf("%s: %w", spec.agentName, ev.Err)
		}
	}

	if spec.hasResult != nil && spec.hasResult() {
		return nil
	}
	if sawInterrupt {
		return fmt.Errorf("%w: %s (unexpected interrupt)", ErrNeverSubmitted, spec.agentName)
	}
	return fmt.Errorf("%w: %s", ErrNeverSubmitted, spec.agentName)
}
