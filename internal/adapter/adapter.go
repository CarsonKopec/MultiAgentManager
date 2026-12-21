// Package adapter defines the versioned backend adapter contract. Each
// backend maps its native events into common events and declares its
// capabilities explicitly.
package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"crew/internal/config"
	"crew/internal/keys"
	"crew/internal/model"
	"crew/internal/tools"
)

// InterfaceVersion is the adapter contract version. Bump on breaking change.
const InterfaceVersion = 1

// Capabilities are declared by each adapter and shown in validation and UI.
type Capabilities struct {
	SessionResume   bool   `json:"session_resume"`
	Usage           bool   `json:"usage"`
	Cost            bool   `json:"cost"`
	Streaming       bool   `json:"streaming"`
	ApprovalRouting bool   `json:"approval_routing"`
	Steering        bool   `json:"steering"`
	ToolInterface   string `json:"tool_interface"` // mcp | function-calling | in-process
	Location        string `json:"location"`       // cloud | local | endpoint
	// ToolImages: the backend hands images in MCP tool results to its
	// model, so external servers' images reach the agent instead of a
	// placeholder.
	ToolImages bool `json:"tool_images"`
}

// EventKind enumerates common turn events.
type EventKind string

const (
	EvText     EventKind = "text"
	EvToolCall EventKind = "tool_start"
	EvToolDone EventKind = "tool_end"
	EvApproval EventKind = "approval_request"
	EvUsage    EventKind = "usage"
	EvStatus   EventKind = "status"
	EvComplete EventKind = "turn_complete"
	EvFailure  EventKind = "failure"
)

// Event is a backend event mapped into the common vocabulary. Meta keeps
// provider-specific details.
type Event struct {
	Kind EventKind              `json:"kind"`
	Text string                 `json:"text,omitempty"`
	Tool *model.TurnToolPayload `json:"tool,omitempty"`
	Meta map[string]any         `json:"meta,omitempty"`
}

// BridgeInfo tells CLI backends how to launch the crew MCP server.
type BridgeInfo struct {
	Command string
	Args    []string
	Env     map[string]string
}

// Host is the runner side of a turn: tool execution through the
// coordinator, persistence for managed conversations, and event sink.
type Host interface {
	CallTool(ctx context.Context, name string, args json.RawMessage) tools.Result
	Bridge() BridgeInfo
	DecideNative(ctx context.Context, tool string, paths []string, detail string, raw json.RawMessage) (bool, string)
	LoadConversation() ([]byte, error)
	SaveConversation(data []byte) error
	BeginToolCall(id, name string, args json.RawMessage) (*model.ToolCall, error)
	EndToolCall(id, status, result string)
	UnfinishedToolCalls() []*model.ToolCall
	Emit(Event)
	SetPID(pid int)
	Redact(s string) string
	// BridgeUsed reports whether the backend connected to the crew MCP
	// bridge during this turn.
	BridgeUsed() bool
	// AgentEnv returns the environment for backend processes with secrets
	// the backend does not need removed.
	AgentEnv(keep ...string) []string
}

// TurnRequest is one turn dispatched to a backend.
type TurnRequest struct {
	RunID         string
	TurnID        string
	AgentName     string
	Role          string
	Agent         config.Agent
	Workdir       string
	Base          string // the run's base commit
	Writable      bool
	Purpose       string
	SystemPrompt  string
	Prompt        string
	NativeSession string
	Tools         []tools.Def
	MaxSteps      int // tool-calling steps a managed agent may take; negative for no limit
	ScratchDir    string
	Host          Host
	Inference     config.Inference
	DataPolicy    string
}

// TurnResult summarizes a completed turn.
type TurnResult struct {
	NativeSession string
	CostUSD       float64
	CostKnown     bool
	InputTokens   int64
	OutputTokens  int64
	FinalText     string
}

// Failure is a classified backend error. ResetAt is when a usage or rate
// limit clears, for quota failures where the backend said.
type Failure struct {
	Kind    string
	Err     error
	ResetAt time.Time
}

func (f *Failure) Error() string { return f.Kind + ": " + f.Err.Error() }
func (f *Failure) Unwrap() error { return f.Err }

// Fail builds a classified failure.
func Fail(kind string, format string, args ...any) error {
	return &Failure{Kind: kind, Err: fmt.Errorf(format, args...)}
}

// KindOf returns the failure kind of an error.
func KindOf(err error) string {
	if err == nil {
		return ""
	}
	var f *Failure
	if errors.As(err, &f) {
		return f.Kind
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return Classify(err.Error())
}

// reLostConversation matches "conversation "<id>" not found" (Antigravity)
// and the like, where the id sits between the noun and "not found".
var reLostConversation = regexp.MustCompile(`(?i)\b(conversation|session|thread)\s+["']?[a-z0-9_-]{6,}["']?\s+(was\s+)?not\s+found`)

// Classify maps provider error text to a failure kind.
func Classify(s string) string {
	l := strings.ToLower(s)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(l, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("401", "403", "unauthorized", "invalid api key", "invalid x-api-key", "authentication", "not logged in", "please run /login", "login required", "api key not valid", "permission_denied", "forbidden",
		"not eligible", "must be 18", "verify your age", "account is not eligible"):
		return "auth"
	case has("no conversation found", "conversation not found", "could not find conversation", "session not found", "no session found",
		"could not find session", "invalid session identifier", "no previous sessions found", "no such session", "unknown session",
		"thread not found", "no rollout found") || reLostConversation.MatchString(s):
		return "session_lost"
	case has("429", "rate limit", "rate_limit", "quota", "usage limit", "insufficient_quota", "credit balance", "overloaded", "resource_exhausted", "too many requests",
		"hit your limit", "hour limit", "weekly limit", "session limit reached", "limit reached|"):
		return "quota"
	case has("context length", "context window", "maximum context", "too many tokens", "prompt is too long", "context_length_exceeded", "exceeds the context"):
		return "context_exhausted"
	case has("out of memory", "requires more system memory", "cuda error", "oom", "insufficient memory"):
		return "out_of_memory"
	case has("model not found", "not found, try pulling", "no such model", "model_not_found", "does not exist"):
		return "model_unavailable"
	case has("connection refused", "no such host", "connection reset", "econnreset", "econnrefused", "network is unreachable", "tls handshake", "i/o timeout", "dial tcp", "unexpected eof", "502", "503", "504"):
		return "network"
	case has("unknown option", "unknown flag", "unrecognized", "unsupported version", "incompatible"):
		return "incompatible"
	}
	return "error"
}

// Probe reports backend readiness without printing credentials.
type Probe struct {
	Backend  string   `json:"backend"`
	Agent    string   `json:"agent,omitempty"`
	OK       bool     `json:"ok"`
	Version  string   `json:"version,omitempty"`
	Auth     string   `json:"auth,omitempty"`
	Model    string   `json:"model,omitempty"`
	Digest   string   `json:"digest,omitempty"`
	Location string   `json:"location,omitempty"`
	Detail   string   `json:"detail,omitempty"`
	Problems []string `json:"problems,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Verified bool     `json:"verified"` // live-qualified on this machine
}

// Adapter is the backend contract.
type Adapter interface {
	Name() string
	Capabilities() Capabilities
	// Probe checks availability, version and auth readiness. online allows
	// network calls that may consume quota (tool-call probes).
	Probe(ctx context.Context, agent config.Agent, online bool) Probe
	RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error)
}

var (
	regMu    sync.RWMutex
	registry = map[string]Adapter{}
)

// Register adds an adapter implementation.
func Register(a Adapter) {
	regMu.Lock()
	defer regMu.Unlock()
	registry[a.Name()] = a
}

// Get returns the adapter for a backend.
func Get(backend string) (Adapter, error) {
	regMu.RLock()
	defer regMu.RUnlock()
	a, ok := registry[backend]
	if !ok {
		return nil, fmt.Errorf("no adapter for backend %q", backend)
	}
	return a, nil
}

// FilterEnv returns the environment without secret-bearing variables except
// the named ones. Backend processes receive only the credentials they need.
//
// Keys the operator saved in crew count as secret whatever their names.
func FilterEnv(keep ...string) []string {
	keepSet := map[string]bool{}
	for _, k := range keep {
		keepSet[strings.ToUpper(k)] = true
	}
	secret := func(name string) bool {
		u := strings.ToUpper(name)
		for _, w := range []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL"} {
			if strings.Contains(u, w) {
				return true
			}
		}
		return false
	}
	var out []string
	for _, kv := range os.Environ() {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		name := kv[:i]
		if (secret(name) || keys.IsSaved(name)) && !keepSet[strings.ToUpper(name)] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Truncate shortens tool output for display events.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + fmt.Sprintf("… (%d more bytes)", len(s)-n)
}
