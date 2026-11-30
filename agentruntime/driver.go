package agentruntime

import (
	"context"
	"encoding/json"
)

// SpawnOptions carries everything a driver needs to start a CLI agent
// subprocess. Strategy (client name, policy) is injected by the caller — the
// kernel holds none.
type SpawnOptions struct {
	Command          string            // runner binary (from RunnerConfig.Command)
	Args             []string          // runner args (from RunnerConfig.Args)
	Env              map[string]string // extra environment (from RunnerConfig.Env)
	Cwd              string            // working directory (from RunnerConfig.Cwd)
	ClientInfo       string            // the name the peer sees, e.g. "odybox-acp" / "odygame-agentruntime"
	StdioBufferLimit int               // 0 = DefaultStdioBufferLimit
}

// Driver spawns a session against a CLI agent.
type Driver interface {
	Spawn(ctx context.Context, opts SpawnOptions) (Session, error)
}

// Session is a live conversation with a CLI agent. The single permission path
// is the permission_request event plus Respond — the kernel has no OnPermission
// callback.
type Session interface {
	// Prompt sends one user turn. content follows the ACP content block shape.
	Prompt(ctx context.Context, content []ContentBlock) error
	// Respond answers a permission_request event, correlated by requestID.
	Respond(ctx context.Context, requestID string, result json.RawMessage) error
	// Cancel interrupts the current turn (ACP session/cancel notification).
	// Native drivers implement the equivalent interruption.
	Cancel(ctx context.Context) error
	// Events streams RuntimeEvent until the session ends (channel then closed).
	Events() <-chan RuntimeEvent
	// Close ends the session and reaps the subprocess tree.
	Close() error
}
