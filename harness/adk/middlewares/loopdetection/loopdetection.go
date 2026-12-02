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

// Package loopdetection detects and breaks repetitive tool call loops.
//
// P0 safety: prevents the agent from calling the same tool with the same
// arguments indefinitely until MaxIterations kills the run and burns tokens.
//
// Detection strategy (ported from DeerFlow 2.2.0 loop_detection_middleware.py,
// four core invariants preserved):
//
//  1. After each model response, hash the tool calls (name + normalized args)
//     and track recent hashes in a sliding window per run scope.
//  2. Same hash >= WarnThreshold: queue a "you are repeating yourself — wrap
//     up" warning. The warning is INJECTED AT THE NEXT MODEL CALL
//     (BeforeModelRewriteState) appended after every existing message — never
//     between an assistant tool_calls message and its ToolMessage responses
//     (OpenAI/Moonshot require tool_calls to be followed immediately by tool
//     messages; Anthropic disallows mid-stream system messages).
//  3. Same hash >= HardLimit: strip all tool_calls from the response and append
//     a forced-stop notice to its content. The agent loop then terminates
//     naturally with a final text answer (no raise); the caller can read
//     ConsumeStopReason to distinguish a loop-capped completion ("loop_capped")
//     from a clean one.
//  4. Detection state is scoped per agent run: BeforeAgent stamps a fresh
//     scope ID into the context, so the host run and each subagent run keep
//     independent budgets, and queued warnings never leak across runs.
//
// Deliberate scope cut vs DeerFlow (probe phase): the per-tool-type frequency
// layer (warn 30 / hard 50 identical tool *names* with varying arguments) and
// the read_file range / UI-narration arg special cases are not ported. The
// hash layer catches the same-call-set loop this middleware exists for; add
// the frequency layer as a second detection layer if real sessions show
// jittered-argument loops slipping through.
package loopdetection

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/odysseythink/pantheon/harness/adk"
	"github.com/odysseythink/pantheon/harness/schema"
)

// Defaults — mirrors the DeerFlow middleware.
const (
	DefaultWarnThreshold = 3  // inject warning after 3 identical call sets
	DefaultHardLimit     = 5  // force-stop after 5 identical call sets
	DefaultWindowSize    = 20 // track last N tool call sets
	DefaultMaxTracked    = 100

	// Second layer (DeerFlow's per-tool-type frequency): the hash layer above
	// only sees *identical* call sets, so a model that re-reads one file while
	// jittering the offset/limit slips through it completely. thr_e4fa58e1
	// (2026-12-02) issued 26 consecutive read_file calls on one file with a
	// slightly different range each time; the hard stop only fired because
	// five of those ranges happened to collide, which is luck, not coverage.
	// This layer counts *tool names* instead of call-set hashes, so varying
	// arguments no longer hide the repetition.
	DefaultNameWarnThreshold = 30 // warn after 30 calls of one tool in window
	DefaultNameHardLimit     = 50 // force-stop after 50 calls of one tool
	DefaultNameWindowSize    = 50 // must be >= NameHardLimit to ever reach it
)

// CapLayer tags which detection layer produced a hard stop.
const (
	// CapLayerCallSet is the identical-call-set (hash) layer.
	CapLayerCallSet = "call_set"
	// CapLayerToolName is the same-tool-name (frequency) layer.
	CapLayerToolName = "tool_name"
)

// CapCall is one tool call from the set that tripped a hard stop, with the
// raw JSON arguments exactly as the model delivered them. Hosts derive the
// loop target from Args (e.g. read_file's file_path) instead of the
// middleware guessing per-tool semantics.
type CapCall struct {
	Name string
	Args string
}

// CapInfo describes why a hard stop fired. It is delivered to OnLoopCapped so
// a host can record the event (layer, target, count) and escalate: one turn's
// cap alone rarely changes a model's behavior, the host needs the history.
type CapInfo struct {
	// Layer is CapLayerCallSet or CapLayerToolName.
	Layer string
	// Calls is the call set that tripped the cap (one entry for the name
	// layer; the whole set for the hash layer).
	Calls []CapCall
	// ToolName is the offending tool for CapLayerToolName trips; empty
	// otherwise (hosts read Calls for the hash layer).
	ToolName string
	// Count is the observed repeat count at trip time (identical call sets
	// for the hash layer, window occurrences for the name layer).
	Count int
}

const (
	warningMessage = "[LOOP DETECTED] You are repeating the same tool calls. " +
		"Stop repeating them and wrap up now: finish the task with what you " +
		"have collected so far and produce your final answer. If your task " +
		"requires saving results to a file, do that first with a different " +
		"tool or different arguments, then answer."
	forcedStopMessage = "[FORCED STOP] Repeated tool calls exceeded the safety " +
		"limit. Produce your final answer with the results collected so far."
	// nameWarningMessage is the frequency layer's wording: the arguments keep
	// changing, so telling the model "you are repeating the same call" would
	// be false — it must be told that re-running one tool with new arguments
	// is itself the loop.
	nameWarningMessage = "[LOOP DETECTED] You have called the same tool many times " +
		"in a row with slightly different arguments. That is a loop: the extra " +
		"calls are not producing new information. Stop investigating and act on " +
		"what you already have — perform the edit/write you keep announcing, then " +
		"answer. If a write keeps failing, say so instead of re-reading."
	nameForcedStopMessage = "[FORCED STOP] One tool was called too many times in a " +
		"row. Produce your final answer with the results collected so far, and " +
		"state plainly what you could not complete."

	// maxPendingWarningsPerRun caps the transient warning queue per run scope
	// (DeerFlow parity: _MAX_PENDING_WARNINGS_PER_RUN).
	maxPendingWarningsPerRun = 4

	stopReasonLoopCapped = "loop_capped"
)

// TypedConfig configures the middleware, generic over message type M.
// Zero-value fields fall back to the defaults above.
type TypedConfig[M adk.MessageType] struct {
	// WarnThreshold is the number of identical tool call sets within the
	// sliding window before a wrap-up warning is queued for the next model
	// call. Defaults to DefaultWarnThreshold.
	WarnThreshold int
	// HardLimit is the number of identical tool call sets within the sliding
	// window before the response's tool_calls are stripped to force a final
	// text answer. Forced to be strictly greater than WarnThreshold.
	// Defaults to DefaultHardLimit.
	HardLimit int
	// WindowSize is the size of the sliding window tracking recent call-set
	// hashes. Defaults to DefaultWindowSize.
	WindowSize int
	// NameWarnThreshold is the number of calls to a *single tool name* inside
	// the name window before a wrap-up warning is queued. This is the layer
	// that catches loops with varying arguments (re-reading one file with a
	// different offset/limit each time), which the call-set hash cannot see.
	// Defaults to DefaultNameWarnThreshold; negative disables the layer.
	NameWarnThreshold int
	// NameHardLimit is the number of calls to a single tool name inside the
	// name window before the response is force-stopped. Forced strictly
	// greater than NameWarnThreshold. Defaults to DefaultNameHardLimit;
	// negative disables the layer.
	NameHardLimit int
	// NameWindowSize is the size of the sliding window tracking tool names,
	// in *calls* (not call sets). Must be at least NameHardLimit or the limit
	// is unreachable; normalize raises it. Defaults to DefaultNameWindowSize.
	NameWindowSize int
	// MaxTrackedScopes caps how many run scopes keep state at once (LRU
	// eviction). Defaults to DefaultMaxTracked.
	MaxTrackedScopes int
	// IgnoreTools lists tool names excluded from detection. A model call set is
	// hashed from its non-ignored calls only, and a call set made up entirely
	// of ignored tools is not tracked at all.
	//
	// This exists for bookkeeping tools (odyBox's write_todos): repeating them
	// with identical arguments is harmless — nothing is executed, nothing
	// changes — so letting them alone drive a hard stop kills a working turn
	// for a no-op. Real repetition (same file read, same command) still hashes
	// and still trips the cap.
	IgnoreTools []string
	// OnLoopCapped, when set, fires exactly once from AfterAgent after a run
	// whose hard stop triggered. This is the notification channel for hosts
	// outside the framework (e.g. odyBox): the run-scope context stamped by
	// BeforeAgent never escapes the agent run, so external callers cannot
	// use ConsumeStopReason — they observe the cap through this callback.
	// The callback receives the run-scope context and a structured CapInfo
	// (which layer fired, the tripping calls, the repeat count) so a host can
	// persist the event and escalate across turns. It runs outside the
	// middleware lock; it must be non-blocking and goroutine-safe.
	OnLoopCapped func(ctx context.Context, info CapInfo)
}

// Config is the default configuration type using *schema.Message.
type Config = TypedConfig[*schema.Message]

// scopeState is the per-run detection state (DeerFlow's
// _history/_warned/_pending_warnings/_stop_reason for one (thread, run)).
type scopeState struct {
	hashes     []string            // sliding window of call-set hashes (newest last)
	warned     map[string]struct{} // hashes already warned; pruned when out of window
	pending    []string            // warnings to inject at the next model call
	capped     bool                // set when the hard stop fired this run
	cap        CapInfo             // why the hard stop fired (for OnLoopCapped)
	names      []string            // sliding window of tool names, one entry per call
	nameWarned map[string]struct{} // tool names already warned; pruned when out of window
	// seeded marks a scope whose ID came from WithScopeSeed. Seeded scopes
	// keep their windows across runs (one budget for a turn's continuation
	// runs); unseeded scopes are wiped with their run.
	seeded bool
}

// TypedMiddleware detects and breaks repetitive tool call loops, generic over
// message type M. One instance may serve concurrent runs (host + subagents
// share the handler list); per-run state is keyed by the scope ID stamped in
// BeforeAgent.
type TypedMiddleware[M adk.MessageType] struct {
	*adk.TypedBaseChatModelAgentMiddleware[M]
	cfg TypedConfig[M]

	mu      sync.Mutex
	scopes  map[string]*scopeState
	order   []string // LRU touch order of scope IDs
	maxKeys int
	ignored map[string]struct{} // IgnoreTools as a set (nil when unset)
}

// NewTyped creates the middleware, generic over message type M.
func NewTyped[M adk.MessageType](_ context.Context, cfg *TypedConfig[M]) (adk.TypedChatModelAgentMiddleware[M], error) {
	m := &TypedMiddleware[M]{scopes: map[string]*scopeState{}}
	if cfg != nil {
		m.cfg = *cfg
	}
	m.normalize()
	return m, nil
}

// New creates the middleware for standard message agents.
func New(ctx context.Context, cfg *Config) (adk.ChatModelAgentMiddleware, error) {
	return NewTyped[*schema.Message](ctx, cfg)
}

func (m *TypedMiddleware[M]) normalize() {
	if m.cfg.WarnThreshold <= 0 {
		m.cfg.WarnThreshold = DefaultWarnThreshold
	}
	if m.cfg.HardLimit <= 0 {
		m.cfg.HardLimit = DefaultHardLimit
	}
	// A sane config enforces warn < hard; warn >= hard would hard-stop before
	// any warning was ever injected.
	if m.cfg.HardLimit <= m.cfg.WarnThreshold {
		m.cfg.HardLimit = m.cfg.WarnThreshold + 1
	}
	if m.cfg.WindowSize <= 0 {
		m.cfg.WindowSize = DefaultWindowSize
	}
	// Frequency layer: negative disables it, zero means "use the default".
	if m.cfg.NameWarnThreshold == 0 {
		m.cfg.NameWarnThreshold = DefaultNameWarnThreshold
	}
	if m.cfg.NameHardLimit == 0 {
		m.cfg.NameHardLimit = DefaultNameHardLimit
	}
	if m.cfg.NameWindowSize <= 0 {
		m.cfg.NameWindowSize = DefaultNameWindowSize
	}
	if m.cfg.NameWarnThreshold > 0 && m.cfg.NameHardLimit <= m.cfg.NameWarnThreshold {
		m.cfg.NameHardLimit = m.cfg.NameWarnThreshold + 1
	}
	// A window smaller than the hard limit can never reach it — the count
	// would be capped by the window itself and the layer would silently never
	// fire. Raise it so "enabled" actually means enabled.
	if m.cfg.NameWarnThreshold > 0 && m.cfg.NameWindowSize < m.cfg.NameHardLimit {
		m.cfg.NameWindowSize = m.cfg.NameHardLimit
	}
	if m.cfg.MaxTrackedScopes <= 0 {
		m.cfg.MaxTrackedScopes = DefaultMaxTracked
	}
	m.maxKeys = m.cfg.MaxTrackedScopes
	if len(m.cfg.IgnoreTools) > 0 {
		m.ignored = make(map[string]struct{}, len(m.cfg.IgnoreTools))
		for _, name := range m.cfg.IgnoreTools {
			if name = strings.TrimSpace(name); name != "" {
				m.ignored[name] = struct{}{}
			}
		}
	}
}

// significant drops ignored tool calls before hashing. Returns nil when the
// whole call set was bookkeeping, which callers treat as "nothing to track".
func (m *TypedMiddleware[M]) significant(infos []toolCallInfo) []toolCallInfo {
	if len(m.ignored) == 0 {
		return infos
	}
	out := infos[:0:0]
	for _, info := range infos {
		if _, skip := m.ignored[info.name]; skip {
			continue
		}
		out = append(out, info)
	}
	return out
}

// scopeCtxKey stamps the per-run scope ID into the context.
type scopeCtxKey struct{}

// scopeSeedCtxKey carries a caller-supplied scope seed (WithScopeSeed).
type scopeSeedCtxKey struct{}

// WithScopeSeed makes the next run reuse the detection budget identified by
// seed instead of stamping a fresh per-run scope. Hosts use one seed for all
// budget-continuation runs of a single user turn, so a loop split across
// continuations is measured as one loop instead of N clean runs.
//
// Only the outermost run sees the seed: a run whose ctx already carries a
// scope (subagent execution inside a host run) always stamps a fresh scope,
// so a host loop cannot pre-cap every child.
func WithScopeSeed(ctx context.Context, seed string) context.Context {
	return context.WithValue(ctx, scopeSeedCtxKey{}, seed)
}

// BeforeAgent stamps a fresh scope ID into the context. The returned context
// propagates through the whole run (framework contract: BeforeAgent's context
// is the run context), so Before/AfterModelRewriteState see exactly one scope
// per agent run — host and subagent runs each get their own budget.
//
// A seeded run (WithScopeSeed, outermost only) reuses the seed as its scope
// ID and keeps the windows across runs; everything else is per-run.
func (m *TypedMiddleware[M]) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	if seed, ok := ctx.Value(scopeSeedCtxKey{}).(string); ok {
		if seed = strings.TrimSpace(seed); seed != "" {
			if _, nested := ctx.Value(scopeCtxKey{}).(string); !nested {
				m.mu.Lock()
				s := m.getScopeLocked(seed)
				s.seeded = true
				s.capped = false
				s.cap = CapInfo{}
				m.mu.Unlock()
				return context.WithValue(ctx, scopeCtxKey{}, seed), runCtx, nil
			}
		}
	}
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// Random failure is not worth failing the run over; time-derived ID.
		id := fmt.Sprintf("s%x", md5.Sum([]byte(fmt.Sprintf("%p:%d", m, ctx))))
		return context.WithValue(ctx, scopeCtxKey{}, id), runCtx, nil
	}
	return context.WithValue(ctx, scopeCtxKey{}, hex.EncodeToString(buf[:])), runCtx, nil
}

// AfterAgent drops the run's transient state. Queued warnings die with the
// run (never carried into a later run); the loop-capped flag survives until
// ConsumeStopReason pops it, because consumers read it after Run returns.
func (m *TypedMiddleware[M]) AfterAgent(ctx context.Context, _ *adk.TypedChatModelAgentState[M]) (context.Context, error) {
	id, _ := ctx.Value(scopeCtxKey{}).(string)
	m.mu.Lock()
	var (
		capped bool
		info   CapInfo
	)
	if s, ok := m.scopes[id]; ok {
		if s.capped {
			capped = true
			info = s.cap
			s.pending = nil
			if !s.seeded {
				*s = scopeState{capped: true}
			}
			// Seeded scopes keep their windows (the next continuation run of
			// the same turn continues the budget where this one stopped);
			// only queued warnings die with the run.
		} else if s.seeded {
			s.pending = nil
		} else {
			delete(m.scopes, id)
			m.removeKey(id)
		}
	}
	cb := m.cfg.OnLoopCapped
	m.mu.Unlock()
	// Fire outside the lock: the callback may log, emit frames, or touch
	// other subsystems — none of that may hold the middleware mutex.
	if capped && cb != nil {
		cb(ctx, info)
	}
	return ctx, nil
}

// ConsumeStopReason returns and clears the stop reason recorded for the run
// identified by ctx's scope ("loop_capped" when the hard stop fired), or ""
// when the run completed cleanly.
func (m *TypedMiddleware[M]) ConsumeStopReason(ctx context.Context) string {
	id, _ := ctx.Value(scopeCtxKey{}).(string)
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.scopes[id]
	if !ok || !s.capped {
		return ""
	}
	s.capped = false
	return stopReasonLoopCapped
}

// AfterModelRewriteState detects loops on the model response (last message).
func (m *TypedMiddleware[M]) AfterModelRewriteState(ctx context.Context, state *adk.TypedChatModelAgentState[M], _ *adk.TypedModelContext[M]) (context.Context, *adk.TypedChatModelAgentState[M], error) {
	var zero M
	switch any(zero).(type) {
	case *schema.Message:
		st := any(state).(*adk.TypedChatModelAgentState[*schema.Message])
		ctx2, st2, err := m.afterModelMsg(ctx, st)
		if err != nil {
			return ctx2, nil, err
		}
		return ctx2, any(st2).(*adk.TypedChatModelAgentState[M]), nil
	case *schema.AgenticMessage:
		st := any(state).(*adk.TypedChatModelAgentState[*schema.AgenticMessage])
		ctx2, st2, err := m.afterModelAgentic(ctx, st)
		if err != nil {
			return ctx2, nil, err
		}
		return ctx2, any(st2).(*adk.TypedChatModelAgentState[M]), nil
	default:
		panic("unreachable: unknown MessageType")
	}
}

// BeforeModelRewriteState drains queued warnings and appends them after every
// existing message (after all ToolMessage responses — pairing intact).
func (m *TypedMiddleware[M]) BeforeModelRewriteState(ctx context.Context, state *adk.TypedChatModelAgentState[M], _ *adk.TypedModelContext[M]) (context.Context, *adk.TypedChatModelAgentState[M], error) {
	id, _ := ctx.Value(scopeCtxKey{}).(string)
	m.mu.Lock()
	s, ok := m.scopes[id]
	var warnings []string
	if ok && len(s.pending) > 0 {
		warnings = s.pending
		s.pending = nil
	}
	m.mu.Unlock()
	if len(warnings) == 0 {
		return ctx, state, nil
	}

	joined := strings.Join(dedupe(warnings), "\n\n")
	var afterState *adk.TypedChatModelAgentState[M]
	switch any(state).(type) {
	case *adk.TypedChatModelAgentState[*schema.Message]:
		st := any(state).(*adk.TypedChatModelAgentState[*schema.Message])
		msgs := make([]*schema.Message, 0, len(st.Messages)+1)
		msgs = append(msgs, st.Messages...)
		msgs = append(msgs, schema.UserMessage(joined))
		st2 := *st
		st2.Messages = msgs
		afterState = any(&st2).(*adk.TypedChatModelAgentState[M])
	case *adk.TypedChatModelAgentState[*schema.AgenticMessage]:
		st := any(state).(*adk.TypedChatModelAgentState[*schema.AgenticMessage])
		msgs := make([]*schema.AgenticMessage, 0, len(st.Messages)+1)
		msgs = append(msgs, st.Messages...)
		msgs = append(msgs, schema.UserAgenticMessage(joined))
		st2 := *st
		st2.Messages = msgs
		afterState = any(&st2).(*adk.TypedChatModelAgentState[M])
	}
	return ctx, afterState, nil
}

// ---- detection core (*schema.Message specialization) ----

func (m *TypedMiddleware[M]) afterModelMsg(ctx context.Context, state *adk.TypedChatModelAgentState[*schema.Message]) (context.Context, *adk.TypedChatModelAgentState[*schema.Message], error) {
	msgs := state.Messages
	if len(msgs) == 0 {
		return ctx, state, nil
	}
	last := msgs[len(msgs)-1]
	if last.Role != schema.Assistant || len(last.ToolCalls) == 0 {
		return ctx, state, nil
	}

	infos := make([]toolCallInfo, 0, len(last.ToolCalls))
	for _, tc := range last.ToolCalls {
		infos = append(infos, toolCallInfo{name: tc.Function.Name, args: tc.Function.Arguments})
	}
	infos = m.significant(infos)
	if len(infos) == 0 {
		return ctx, state, nil
	}

	id, _ := ctx.Value(scopeCtxKey{}).(string)

	decision := m.track(id, infos)
	switch decision {
	case trackNone, trackWarn:
		return ctx, state, nil
	default: // trackHardStop / trackHardStopByName
		after := *state
		after.Messages = stripMsgToolCalls(msgs, hardStopNotice(decision))
		return ctx, &after, nil
	}
}

// hardStopNotice picks the model-facing text for a hard stop.
func hardStopNotice(d trackDecision) string {
	if d == trackHardStopByName {
		return nameForcedStopMessage
	}
	return forcedStopMessage
}

func stripMsgToolCalls(msgs []*schema.Message, notice string) []*schema.Message {
	out := make([]*schema.Message, len(msgs))
	copy(out, msgs)
	last := *out[len(out)-1]
	last.ToolCalls = nil
	if last.Content == "" {
		last.Content = notice
	} else {
		last.Content = last.Content + "\n\n" + notice
	}
	out[len(out)-1] = &last
	return out
}

// ---- detection core (*schema.AgenticMessage specialization) ----

func (m *TypedMiddleware[M]) afterModelAgentic(ctx context.Context, state *adk.TypedChatModelAgentState[*schema.AgenticMessage]) (context.Context, *adk.TypedChatModelAgentState[*schema.AgenticMessage], error) {
	msgs := state.Messages
	if len(msgs) == 0 {
		return ctx, state, nil
	}
	last := msgs[len(msgs)-1]
	if last.Role != schema.AgenticRoleTypeAssistant {
		return ctx, state, nil
	}
	var infos []toolCallInfo
	for _, block := range last.ContentBlocks {
		if block.Type == schema.ContentBlockTypeFunctionToolCall && block.FunctionToolCall != nil {
			infos = append(infos, toolCallInfo{name: block.FunctionToolCall.Name, args: block.FunctionToolCall.Arguments})
		}
	}
	infos = m.significant(infos)
	if len(infos) == 0 {
		return ctx, state, nil
	}

	id, _ := ctx.Value(scopeCtxKey{}).(string)

	decision := m.track(id, infos)
	switch decision {
	case trackNone, trackWarn:
		return ctx, state, nil
	default: // trackHardStop / trackHardStopByName
		after := *state
		after.Messages = stripAgenticToolCalls(msgs, hardStopNotice(decision))
		return ctx, &after, nil
	}
}

func stripAgenticToolCalls(msgs []*schema.AgenticMessage, notice string) []*schema.AgenticMessage {
	out := make([]*schema.AgenticMessage, len(msgs))
	copy(out, msgs)
	lastMsg := out[len(out)-1]
	clone := *lastMsg
	blocks := make([]*schema.ContentBlock, 0, len(lastMsg.ContentBlocks)+1)
	for _, block := range lastMsg.ContentBlocks {
		if block.Type == schema.ContentBlockTypeFunctionToolCall {
			continue
		}
		blocks = append(blocks, block)
	}
	blocks = append(blocks, schema.NewContentBlock(&schema.AssistantGenText{Text: notice}))
	clone.ContentBlocks = blocks
	out[len(out)-1] = &clone
	return out
}

// ---- tracking ----

type trackDecision int

const (
	trackNone trackDecision = iota
	trackWarn
	trackHardStop
	// trackHardStopByName is a hard stop from the per-tool-name layer. It
	// carries its own notice text so the model is told the right reason
	// (same tool many times) instead of "identical calls".
	trackHardStopByName
)

type toolCallInfo struct {
	name string
	args string
}

// track records one call set and returns the combined decision of both
// detection layers. A hard stop from either layer wins; a warning from either
// is queued. The call-set hash layer catches byte-identical repeats, the
// frequency layer catches the same tool re-invoked with drifting arguments.
func (m *TypedMiddleware[M]) track(scopeID string, infos []toolCallInfo) trackDecision {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.getScopeLocked(scopeID)

	// Layer 1: identical call sets.
	if d, count := m.trackCallSetLocked(s, hashToolCalls(infos)); d == trackHardStop {
		s.cap = CapInfo{Layer: CapLayerCallSet, Count: count, Calls: toCapCalls(infos)}
		return trackHardStop
	}

	// Layer 2: same tool name, any arguments.
	if d, info := m.trackToolNamesLocked(s, infos); d == trackHardStopByName {
		s.cap = info
		return d
	}

	// Neither hard-stopped. If either layer queued a warning this call, the
	// caller's only observable difference is "warn" vs "none" — and both
	// layers queue into the same pending list, so report warn when any
	// warning is now pending.
	if len(s.pending) > 0 {
		return trackWarn
	}
	return trackNone
}

// toCapCalls copies the tripping call set into the host-facing CapInfo form.
func toCapCalls(infos []toolCallInfo) []CapCall {
	out := make([]CapCall, len(infos))
	for i, info := range infos {
		out[i] = CapCall{Name: info.name, Args: info.args}
	}
	return out
}

// trackCallSetLocked is the original identical-call-set detector. The second
// return value is the observed repeat count for the hash (0 when untracked).
// Must hold m.mu.
func (m *TypedMiddleware[M]) trackCallSetLocked(s *scopeState, hash string) (trackDecision, int) {
	s.hashes = append(s.hashes, hash)
	if len(s.hashes) > m.cfg.WindowSize {
		s.hashes = s.hashes[len(s.hashes)-m.cfg.WindowSize:]
	}
	// Prune warned hashes that fell out of the window so a burst that decays
	// can warn again (DeerFlow parity: warned_hashes.intersection_update).
	if len(s.warned) > 0 {
		live := make(map[string]struct{}, len(s.hashes))
		for _, h := range s.hashes {
			live[h] = struct{}{}
		}
		for h := range s.warned {
			if _, ok := live[h]; !ok {
				delete(s.warned, h)
			}
		}
	}

	count := 0
	for _, h := range s.hashes {
		if h == hash {
			count++
		}
	}

	if count >= m.cfg.HardLimit {
		s.capped = true
		return trackHardStop, count
	}
	if count >= m.cfg.WarnThreshold {
		if _, dup := s.warned[hash]; dup {
			return trackWarn, count // already warned once for this loop; stay silent
		}
		s.warned[hash] = struct{}{}
		m.queueWarningLocked(s, warningMessage)
		return trackWarn, count
	}
	return trackNone, count
}

// trackToolNamesLocked counts per-tool-name occurrences across the name
// window, one window entry per call (not per call set). Ignored tools were
// already dropped by significant(), so write_todos can never trip this.
// Must hold m.mu.
func (m *TypedMiddleware[M]) trackToolNamesLocked(s *scopeState, infos []toolCallInfo) (trackDecision, CapInfo) {
	if m.cfg.NameWarnThreshold < 0 {
		return trackNone, CapInfo{} // layer disabled
	}

	worst := trackNone
	for _, info := range infos {
		if info.name == "" {
			continue
		}
		s.names = append(s.names, info.name)
		if len(s.names) > m.cfg.NameWindowSize {
			s.names = s.names[len(s.names)-m.cfg.NameWindowSize:]
		}
		// Prune per-name warnings that left the window so a long run that
		// briefly spikes one tool can warn again later.
		if len(s.nameWarned) > 0 {
			live := make(map[string]struct{}, len(s.names))
			for _, n := range s.names {
				live[n] = struct{}{}
			}
			for n := range s.nameWarned {
				if _, ok := live[n]; !ok {
					delete(s.nameWarned, n)
				}
			}
		}

		count := 0
		for _, n := range s.names {
			if n == info.name {
				count++
			}
		}

		if count >= m.cfg.NameHardLimit {
			s.capped = true
			return trackHardStopByName, CapInfo{
				Layer:    CapLayerToolName,
				ToolName: info.name,
				Count:    count,
				Calls:    []CapCall{{Name: info.name, Args: info.args}},
			}
		}
		if count >= m.cfg.NameWarnThreshold {
			if _, dup := s.nameWarned[info.name]; !dup {
				s.nameWarned[info.name] = struct{}{}
				m.queueWarningLocked(s, nameWarningMessage)
			}
			if worst == trackNone {
				worst = trackWarn
			}
		}
	}
	return worst, CapInfo{}
}

// queueWarningLocked appends a wrap-up warning, de-duplicated and capped.
// Must hold m.mu.
func (m *TypedMiddleware[M]) queueWarningLocked(s *scopeState, warning string) {
	if len(s.pending) < maxPendingWarningsPerRun && !containsStr(s.pending, warning) {
		s.pending = append(s.pending, warning)
	}
}

// getScopeLocked creates or touches the scope entry with LRU eviction.
// Must hold m.mu.
func (m *TypedMiddleware[M]) getScopeLocked(scopeID string) *scopeState {
	if s, ok := m.scopes[scopeID]; ok {
		m.touchKey(scopeID)
		return s
	}
	s := &scopeState{warned: map[string]struct{}{}, nameWarned: map[string]struct{}{}}
	m.scopes[scopeID] = s
	m.order = append(m.order, scopeID)
	for len(m.order) > m.maxKeys {
		evict := m.order[0]
		m.order = m.order[1:]
		delete(m.scopes, evict)
	}
	return s
}

func (m *TypedMiddleware[M]) touchKey(id string) {
	for i, k := range m.order {
		if k == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			m.order = append(m.order, id)
			return
		}
	}
	m.order = append(m.order, id)
}

func (m *TypedMiddleware[M]) removeKey(id string) {
	for i, k := range m.order {
		if k == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			return
		}
	}
}

// ---- hashing ----

// hashToolCalls derives an order-independent hash of one call set:
// name + normalized args per call, sorted, joined, truncated MD5 (DeerFlow
// parity: multiset semantics — permutations of the same calls hash equal).
func hashToolCalls(infos []toolCallInfo) string {
	keys := make([]string, 0, len(infos))
	for _, info := range infos {
		keys = append(keys, info.name+":"+normalizeArgs(info.args))
	}
	sort.Strings(keys)
	sum := md5.Sum([]byte(strings.Join(keys, "\n")))
	return hex.EncodeToString(sum[:])[:12]
}

// normalizeArgs canonicalizes a JSON argument string (sorted keys, stable
// formatting) so semantically equal arguments hash equal. Providers usually
// deliver args as a JSON string; unparseable payloads fall back to the raw
// string so detection never crashes (DeerFlow parity).
func normalizeArgs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
		b, err := json.Marshal(parsed) // Go marshals maps with sorted keys
		if err == nil {
			return string(b)
		}
	}
	return trimmed
}

// ---- small helpers ----

func dedupe(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

func containsStr(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
