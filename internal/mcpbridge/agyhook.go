package mcpbridge

import (
	"encoding/json"
	"io"
	"os"
	"time"

	"crew/internal/rpc"
)

// RunAgyHook implements the Antigravity PreToolUse hook. agy runs it before
// each native tool call with a JSON payload on stdin; it asks the crew runner
// for a policy decision and prints {"decision": ..., "reason": ...}. It fails
// closed: if the runner cannot be reached the call is denied.
func RunAgyHook(in io.Reader, out io.Writer) error {
	var payload struct {
		HookEventName string `json:"hookEventName"`
		ToolCall      struct {
			ID   string          `json:"id"`
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		} `json:"toolCall"`
	}
	b, _ := io.ReadAll(io.LimitReader(in, 16<<20))
	enc := json.NewEncoder(out)
	if err := json.Unmarshal(b, &payload); err != nil {
		return enc.Encode(map[string]any{"decision": "deny", "reason": "crew: unreadable hook payload"})
	}
	if payload.HookEventName != "" && payload.HookEventName != "PreToolUse" {
		return enc.Encode(map[string]any{})
	}
	ep := &rpc.Endpoint{Network: os.Getenv("CREW_BRIDGE_NET"), Address: os.Getenv("CREW_BRIDGE_ADDR")}
	token := os.Getenv("CREW_BRIDGE_TOKEN")
	if ep.Address == "" || token == "" {
		return enc.Encode(map[string]any{"decision": "deny", "reason": "crew: this hook only runs inside a crew turn"})
	}
	client, err := rpc.Dial(ep, token)
	if err != nil {
		return enc.Encode(map[string]any{"decision": "deny", "reason": "crew runner unreachable; failing closed"})
	}
	defer client.Close()
	var d struct {
		Allow  bool   `json:"allow"`
		Reason string `json:"reason"`
	}
	if err := client.CallTimeout("policy/decide", map[string]any{"tool": payload.ToolCall.Name, "args": payload.ToolCall.Args}, &d, 16*time.Minute); err != nil {
		return enc.Encode(map[string]any{"decision": "deny", "reason": "crew policy unavailable: " + err.Error()})
	}
	if d.Allow {
		// auto_approve satisfies agy's own prompt in headless mode while
		// still honoring the operator's explicit agy deny rules.
		return enc.Encode(map[string]any{"decision": "auto_approve", "reason": "approved by crew policy"})
	}
	return enc.Encode(map[string]any{"decision": "deny", "reason": "crew policy: " + d.Reason})
}
