package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/odysseythink/pantheon/agent/compression"
	"github.com/odysseythink/pantheon/core"
	"github.com/odysseythink/pantheon/extensions/retry"
	"github.com/odysseythink/pantheon/tool"
)

// Agent orchestrates a LanguageModel with tool execution.
type OnToolInputStartFunc func(id, toolName string) error
type OnToolInputDeltaFunc func(id, delta string) error
type OnToolInputEndFunc func(id string) error

// ErrMaxSteps marks the "agent loop exhausted its step budget with tool calls
// still pending" condition. Callers can errors.Is-match it to gracefully wrap
// up (e.g. ask the model for a closing summary) instead of surfacing a raw
// failure. Run returns the partial *Result together with this error, so the
// wrap-up can start from the transcript that actually ran.
var ErrMaxSteps = errors.New("agent reached max steps without completion")

type Agent struct {
	model           core.LanguageModel
	maxSteps        int
	stopConditions  []StopCondition
	toolRegistry    map[string]ToolFunc
	registry        *tool.Registry
	contextEngine   compression.ContextEngine
	memoryProviders *compression.MemoryProviderRegistry

	// callbacks
	onStepStart      OnStepStartFunc
	onStepFinish     OnStepFinishFunc
	onError          OnErrorFunc
	onTextDelta      OnTextDeltaFunc
	onReasoningDelta OnReasoningDeltaFunc
	onReasoningStart OnReasoningStartFunc
	onReasoningEnd   OnReasoningEndFunc
	onToolCall       OnToolCallFunc
	onToolResult     OnToolResultFunc
	onSource         OnSourceFunc
	onToolInputStart OnToolInputStartFunc
	onToolInputDelta OnToolInputDeltaFunc
	onToolInputEnd   OnToolInputEndFunc

	// step preparation
	prepareStep PrepareStepFunc

	// tool call repair
	repairToolCall RepairToolCallFunc

	// Generation parameters
	temperature      *float64
	topP             *float64
	topK             *int
	maxTokens        *int
	frequencyPenalty *float64
	presencePenalty  *float64
	stopSequences    []string
	responseFormat   *core.ResponseFormat
	providerOptions  core.ProviderOptions

	// Provider-native tools (executed server-side by the provider)
	providerTools []core.ToolDefinition

	// systemPrompt is the default system prompt for the agent.
	// If the request also provides a system prompt, the request's value takes precedence.
	systemPrompt string

	// Retry
	maxRetries *int
	onRetry    retry.OnRetryFunc

	// toolTimeout caps a single tool execution (default DefaultToolTimeout).
	toolTimeout time.Duration
}

// New creates a new Agent.
func New(model core.LanguageModel, opts ...Option) *Agent {
	a := &Agent{
		model:        model,
		maxSteps:     10,
		toolRegistry: make(map[string]ToolFunc),
		toolTimeout:  DefaultToolTimeout,
	}
	for _, o := range opts {
		o(a)
	}
	return a
}

// ToolTimeout reports the per-tool execution cap (default DefaultToolTimeout,
// overridable with WithToolTimeout). Exposed so embedders can verify their
// agents allow long-running tools such as host shell commands.
func (a *Agent) ToolTimeout() time.Duration {
	return a.toolTimeout
}

// RegisterTool registers an executable tool by name.
func (a *Agent) RegisterTool(name string, fn ToolFunc) {
	a.toolRegistry[name] = fn
}

// Result is the outcome of a completed agent run.
type Result struct {
	Messages []core.Message
	Usage    core.Usage
	Warnings []core.CallWarning
	Steps    []StepResult
}

func firstNonNil[T any](vals ...*T) *T {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func mergeTools(reqTools, agentTools []core.ToolDefinition) []core.ToolDefinition {
	merged := make([]core.ToolDefinition, 0, len(reqTools)+len(agentTools))
	seen := make(map[string]bool)
	for _, t := range reqTools {
		seen[t.Name] = true
		merged = append(merged, t)
	}
	for _, t := range agentTools {
		if !seen[t.Name] {
			merged = append(merged, t)
		}
	}
	return merged
}

func mergeGenerationParams(a *Agent, req *core.Request, prep PrepareStepResult) core.Request {
	merged := core.Request{
		Messages:     req.Messages,
		SystemPrompt: req.SystemPrompt,
		Tools:        req.Tools,
		ToolChoice:   req.ToolChoice,
	}

	merged.Temperature = firstNonNil(prep.Temperature, req.Temperature, a.temperature)
	merged.TopP = firstNonNil(prep.TopP, req.TopP, a.topP)
	merged.TopK = firstNonNil(prep.TopK, req.TopK, a.topK)
	merged.MaxTokens = firstNonNil(prep.MaxTokens, req.MaxTokens, a.maxTokens)
	merged.FrequencyPenalty = firstNonNil(prep.FrequencyPenalty, req.FrequencyPenalty, a.frequencyPenalty)
	merged.PresencePenalty = firstNonNil(prep.PresencePenalty, req.PresencePenalty, a.presencePenalty)

	if prep.StopSequences != nil {
		merged.StopSequences = prep.StopSequences
	} else if req.StopSequences != nil {
		merged.StopSequences = req.StopSequences
	} else {
		merged.StopSequences = a.stopSequences
	}

	merged.ProviderOptions = make(core.ProviderOptions)
	for k, v := range a.providerOptions {
		merged.ProviderOptions[k] = v
	}
	for k, v := range req.ProviderOptions {
		merged.ProviderOptions[k] = v
	}
	for k, v := range prep.ProviderOptions {
		merged.ProviderOptions[k] = v
	}

	merged.ResponseFormat = firstNonNil(prep.ResponseFormat, req.ResponseFormat, a.responseFormat)

	return merged
}

func (a *Agent) ensureRetryModel() {
	if a.maxRetries == nil || *a.maxRetries <= 0 {
		return
	}
	if a.model == nil {
		return
	}
	// Avoid double-wrapping if already a retry.Model
	if _, ok := a.model.(*retry.Model); ok {
		return
	}
	a.model = &retry.Model{
		Inner:      a.model,
		MaxRetries: *a.maxRetries,
		BaseDelay:  500 * time.Millisecond,
		Multiplier: 2.0,
		OnRetry:    a.onRetry,
	}
}

// Run executes the agent loop until completion or max steps.
func (a *Agent) Run(ctx context.Context, req *core.Request) (*Result, error) {
	a.ensureRetryModel()
	messages := append([]core.Message(nil), req.Messages...)
	var totalUsage core.Usage
	var warnings []core.CallWarning
	var lastHadToolCalls bool
	var steps []StepResult

	// Auto-populate tools from the registry when the caller doesn't set them.
	tools := req.Tools
	if len(tools) == 0 && a.registry != nil {
		tools = a.registry.Definitions(nil)
	}

	for step := 0; step < a.maxSteps; step++ {
		lastHadToolCalls = false
		if a.contextEngine != nil {
			if a.memoryProviders != nil {
				var err error
				messages, err = a.memoryProviders.OnPreCompress(messages)
				if err != nil {
					return nil, fmt.Errorf("memory provider pre-compress: %w", err)
				}
			}
			compressed, err := a.contextEngine.CompressMessages(ctx, messages, "")
			if err != nil {
				return nil, fmt.Errorf("compress history: %w", err)
			}
			messages = compressed
		}
		// Prepare step with dynamic configuration.
		stepModel := a.model
		stepMessages := messages
		stepSystemPrompt := req.SystemPrompt
		stepTools := tools
		stepTools = mergeTools(stepTools, a.providerTools)
		stepToolChoice := req.ToolChoice
		disableAllTools := false

		prepared := PrepareStepResult{}
		if a.prepareStep != nil {
			var err error
			ctx, prepared, err = a.prepareStep(ctx, PrepareStepOptions{
				Step:     step,
				Model:    stepModel,
				Messages: stepMessages,
				Steps:    steps,
			})
			if err != nil {
				return nil, fmt.Errorf("prepare step %d: %w", step, err)
			}
			if prepared.Model != nil {
				stepModel = prepared.Model
			}
			if prepared.SystemPrompt != nil {
				stepSystemPrompt = *prepared.SystemPrompt
				// Update messages in-place so the system prompt is part of history.
				if len(messages) > 0 && messages[0].Role == core.MESSAGE_ROLE_SYSTEM {
					messages[0] = core.NewTextMessage(core.MESSAGE_ROLE_SYSTEM, stepSystemPrompt)
				} else {
					messages = append([]core.Message{core.NewTextMessage(core.MESSAGE_ROLE_SYSTEM, stepSystemPrompt)}, messages...)
				}
			}
			if prepared.Messages != nil {
				stepMessages = prepared.Messages
			} else {
				stepMessages = messages
			}
			if prepared.Tools != nil {
				stepTools = prepared.Tools
			}
			if prepared.ToolChoice != nil {
				stepToolChoice = *prepared.ToolChoice
			}
			if prepared.DisableAllTools {
				disableAllTools = true
				stepTools = nil
			}
		}

		baseReq := mergeGenerationParams(a, req, prepared)

		// Build lookups for provider-executed and locally-executed provider tools.
		providerTools := make(map[string]bool)
		executableTools := make(map[string]*core.ExecutableProviderTool)
		for _, t := range stepTools {
			if t.ProviderTool != nil {
				providerTools[t.Name] = true
			}
			if t.ExecutableTool != nil {
				executableTools[t.Name] = t.ExecutableTool
			}
		}

		if stepSystemPrompt == "" && a.systemPrompt != "" {
			stepSystemPrompt = a.systemPrompt
		}

		resp, err := stepModel.Generate(ctx, &core.Request{
			Messages:     stepMessages,
			SystemPrompt: stepSystemPrompt,
			Tools:        stepTools,
			ToolChoice:   stepToolChoice,

			Temperature:      baseReq.Temperature,
			TopP:             baseReq.TopP,
			TopK:             baseReq.TopK,
			MaxTokens:        baseReq.MaxTokens,
			FrequencyPenalty: baseReq.FrequencyPenalty,
			PresencePenalty:  baseReq.PresencePenalty,
			StopSequences:    baseReq.StopSequences,
			ResponseFormat:   baseReq.ResponseFormat,
			ProviderOptions:  baseReq.ProviderOptions,
		})
		if err != nil {
			return nil, err
		}

		if a.contextEngine != nil {
			_ = a.contextEngine.UpdateFromResponse(resp.Usage)
		}

		totalUsage.PromptTokens += resp.Usage.PromptTokens
		totalUsage.CompletionTokens += resp.Usage.CompletionTokens
		totalUsage.TotalTokens += resp.Usage.TotalTokens
		warnings = append(warnings, resp.Warnings...)

		// Evaluate custom stop conditions before executing tools.
		// This allows early termination based on response content.
		if a.shouldStop(step, resp, messages) {
			messages = append(messages, resp.Message)
			steps = append(steps, StepResult{
				StepNumber:       step + 1,
				Response:         *resp,
				Messages:         append([]core.Message(nil), messages...),
				ProviderMetadata: resp.ProviderMetadata,
			})
			break
		}

		messages = append(messages, resp.Message)

		// Fire reasoning lifecycle callbacks for non-streaming calls.
		for _, part := range resp.Message.Content {
			if rp, ok := part.(core.ReasoningPart); ok {
				if a.onReasoningStart != nil {
					if err := a.onReasoningStart(step + 1); err != nil {
						return nil, err
					}
				}
				if a.onReasoningDelta != nil {
					if err := a.onReasoningDelta(step+1, rp.Text); err != nil {
						return nil, err
					}
				}
				if a.onReasoningEnd != nil {
					if err := a.onReasoningEnd(step+1, rp.Text); err != nil {
						return nil, err
					}
				}
			}
		}

		toolCalls := extractToolCalls(resp.Message.Content)
		if len(toolCalls) == 0 || disableAllTools {
			steps = append(steps, StepResult{
				StepNumber:       step + 1,
				Response:         *resp,
				Messages:         append([]core.Message(nil), messages...),
				ProviderMetadata: resp.ProviderMetadata,
			})
			break
		}

		lastHadToolCalls = true

		// Fire tool-input lifecycle callbacks for non-streaming calls.
		for _, tc := range toolCalls {
			if a.onToolInputStart != nil {
				if err := a.onToolInputStart(tc.ID, tc.Name); err != nil {
					return nil, err
				}
			}
			if a.onToolInputDelta != nil {
				if err := a.onToolInputDelta(tc.ID, tc.Arguments); err != nil {
					return nil, err
				}
			}
			if a.onToolInputEnd != nil {
				if err := a.onToolInputEnd(tc.ID); err != nil {
					return nil, err
				}
			}
			if a.onToolCall != nil {
				if err := a.onToolCall(step+1, &tc); err != nil {
					return nil, err
				}
			}
		}

		// Filter out provider-executed tools.
		localCalls := make([]core.ToolCallPart, 0, len(toolCalls))
		for _, tc := range toolCalls {
			if !providerTools[tc.Name] {
				localCalls = append(localCalls, tc)
			}
		}

		// Build parallel map from stepTools.
		parallelMap := make(map[string]bool)
		for _, t := range stepTools {
			parallelMap[t.Name] = t.Parallel
		}

		results, err := executeToolCalls(ctx, localCalls, parallelMap, func(ctx context.Context, tc core.ToolCallPart) (core.ToolResponse, error) {
			// Attempt repair if arguments are invalid.
			if a.repairToolCall != nil {
				var schema *core.Schema
				for _, t := range stepTools {
					if t.Name == tc.Name {
						schema = t.Parameters
						break
					}
				}
				if validationErr := validateToolArgs(tc.Arguments, schema); validationErr != nil {
					repaired, repairErr := a.repairToolCall(ctx, RepairToolCallOptions{
						OriginalCall:    tc,
						ValidationError: validationErr,
						AvailableTools:  stepTools,
						SystemPrompt:    stepSystemPrompt,
						Messages:        messages,
					})
					if repairErr == nil && repaired != nil {
						tc = *repaired
					}
				}
			}
			if et, ok := executableTools[tc.Name]; ok {
				return et.Run(ctx, core.ToolCall{ID: tc.ID, Name: tc.Name, Input: tc.Arguments})
			}
			return a.executeTool(ctx, tc)
		})
		if err != nil {
			return nil, err
		}

		var stopTurn bool
		var stepToolResults []core.ToolResultPart
		for _, r := range results {
			var resultContent core.ContentParter
			if r.isError {
				resultContent = core.ToolResultErrorPart{Error: r.result}
			} else if len(r.data) > 0 {
				if strings.HasPrefix(r.mediaType, "image/") {
					resultContent = core.ImagePart{Data: r.data, MIMEType: r.mediaType}
				} else {
					resultContent = core.DocumentPart{Data: r.data, MIMEType: r.mediaType}
				}
			} else {
				resultContent = core.TextPart{Text: r.result}
			}
			toolResult := core.ToolResultPart{
				ToolCallID: r.toolCallID,
				Name:       r.name,
				Content:    []core.ContentParter{resultContent},
				IsError:    r.isError,
				StopTurn:   r.stopTurn,
				Metadata:   r.metadata,
			}
			stepToolResults = append(stepToolResults, toolResult)
			messages = append(messages, core.Message{
				Role:    core.MESSAGE_ROLE_TOOL,
				Content: []core.ContentParter{toolResult},
			})
			if r.stopTurn {
				stopTurn = true
			}
		}
		steps = append(steps, StepResult{
			StepNumber:       step + 1,
			Response:         *resp,
			ToolResults:      stepToolResults,
			Messages:         append([]core.Message(nil), messages...),
			ProviderMetadata: resp.ProviderMetadata,
		})
		if stopTurn {
			lastHadToolCalls = false
			break
		}
	}

	res := &Result{
		Messages: messages,
		Usage:    totalUsage,
		Warnings: warnings,
		Steps:    steps,
	}
	if lastHadToolCalls {
		// Return the partial transcript with the error instead of nil: an
		// executor that ran out of steps has still run every tool call so
		// far (files written, commands executed), and its caller needs that
		// record to report progress. Handing back nil is what forces a
		// delegating parent to blindly resend the same task.
		return res, fmt.Errorf("%w (%d)", ErrMaxSteps, a.maxSteps)
	}
	return res, nil
}

// shouldStop evaluates all registered stop conditions.
// If any condition returns true, the agent should stop before tool execution.
func (a *Agent) shouldStop(step int, resp *core.Response, messages []core.Message) bool {
	for _, c := range a.stopConditions {
		if c(step, resp, messages) {
			return true
		}
	}
	return false
}

// StopTurnError is a sentinel a tool function may return to end the current
// agent turn after the containing step. The returned content is delivered as
// a normal (non-error) tool result, and no further model steps run. Useful
// for interactive control flows such as human-in-the-loop pauses.
type StopTurnError struct{ Content string }

func (e *StopTurnError) Error() string { return e.Content }

func (a *Agent) executeTool(ctx context.Context, tc core.ToolCallPart) (core.ToolResponse, error) {
	if a.registry != nil {
		result, err := a.registry.Dispatch(ctx, tc.Name, json.RawMessage(tc.Arguments))
		if err != nil {
			return core.ToolResponse{Content: err.Error(), IsError: true}, nil
		}
		return core.ToolResponse{Content: result}, nil
	}
	fn, ok := a.toolRegistry[tc.Name]
	if !ok {
		return core.ToolResponse{Content: fmt.Sprintf("tool %q not found", tc.Name), IsError: true}, nil
	}
	ctx = withToolCallID(ctx, tc.ID)
	result, err := executeTool(ctx, tc.Name, tc.Arguments, fn, a.toolTimeout)
	if err != nil {
		var stop *StopTurnError
		if errors.As(err, &stop) {
			return core.ToolResponse{Content: stop.Content, StopTurn: true}, nil
		}
		return core.ToolResponse{Content: err.Error(), IsError: true}, nil
	}
	return core.ToolResponse{Content: result}, nil
}

func extractToolCalls(parts []core.ContentParter) []core.ToolCallPart {
	var out []core.ToolCallPart
	for _, p := range parts {
		if tc, ok := p.(core.ToolCallPart); ok {
			out = append(out, tc)
		}
	}
	return out
}
