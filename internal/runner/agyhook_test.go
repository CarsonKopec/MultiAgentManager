package runner

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crew/internal/coord"
	"crew/internal/mcpbridge"
	"crew/internal/model"
)

// The Antigravity PreToolUse hook asks crew policy about every native tool
// call and fails closed.
func TestAntigravityHookPolicy(t *testing.T) {
	h := start(t, mockTeam(t, "", nil), "anything")
	h.waitFor("runner socket", 10*time.Second, func() bool { return h.r.srv != nil })
	run, _ := h.st.GetRun(h.run.ID)
	dev, _ := h.st.GetAgentByName(h.run.ID, "developer")
	tasks, _ := h.st.ListTasks(h.run.ID)
	ts := &coord.TurnStart{Turn: &model.Turn{ID: "turn-agy"}, Agent: dev, Task: tasks[0], Purpose: "owner"}
	at := &activeTurn{ts: ts, caller: coord.Caller{Agent: dev, TurnID: "turn-agy", TaskID: tasks[0].ID, Workdir: run.WorktreePath, Writable: true, Native: true},
		token: "agy-hook-token-0123456789abcdef", backend: "antigravity", done: make(chan struct{}), textSeen: map[string]bool{}}
	h.r.mu.Lock()
	h.r.tokens[at.token] = at
	h.r.mu.Unlock()
	ep := h.r.srv.Endpoint
	t.Setenv("CREW_BRIDGE_NET", ep.Network)
	t.Setenv("CREW_BRIDGE_ADDR", ep.Address)
	t.Setenv("CREW_BRIDGE_TOKEN", at.token)

	decide := func(event, tool string, args any) map[string]any {
		payload, _ := json.Marshal(map[string]any{"hookEventName": event, "conversationId": "c", "cwd": "x",
			"toolCall": map[string]any{"id": "t1", "name": tool, "args": args}})
		var out bytes.Buffer
		if err := mcpbridge.RunAgyHook(bytes.NewReader(payload), &out); err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		_ = json.Unmarshal(out.Bytes(), &d)
		return d
	}
	inside := filepath.Join(run.WorktreePath, "src", "a.go")
	home, _ := os.UserHomeDir()
	cases := []struct {
		tool string
		args any
		want string
	}{
		{"write_to_file", map[string]any{"TargetFile": inside, "CodeContent": "x"}, "auto_approve"},
		{"replace_file_content", map[string]any{"TargetFile": `C:\Windows\system32\drivers\etc\hosts`}, "deny"},
		{"read_file", map[string]any{"AbsolutePath": filepath.Join(h.home, "crew.db")}, "deny"},
		{"view_file", map[string]any{"AbsolutePath": inside}, "auto_approve"},
		{"run_command", map[string]any{"CommandLine": "rm -rf /"}, "deny"},
		{"call_mcp_tool", map[string]any{"ServerName": "crew", "ToolName": "submit_for_review"}, "auto_approve"},
		{"ask_question", map[string]any{"Question": "?"}, "deny"},
		{"manage_task", map[string]any{}, "auto_approve"},
		{"read_file", map[string]any{"Path": filepath.Join(home, ".gemini", "antigravity-cli", "mcp", "crew", "run_check.json")}, "auto_approve"},
		{"read_file", map[string]any{"Path": filepath.Join(home, ".gemini", "antigravity-cli", "mcp", "other", "x.json")}, "deny"},
		{"read_file", map[string]any{"Path": filepath.Join(home, ".gemini", "antigravity-cli", "mcp", "crew", "..", "..", "settings.json")}, "deny"},
	}
	for _, c := range cases {
		d := decide("PreToolUse", c.tool, c.args)
		if d["decision"] != c.want {
			t.Errorf("%s: got %v want %s", c.tool, d, c.want)
		}
	}
	if d := decide("PostToolUse", "run_command", map[string]any{}); len(d) != 0 {
		t.Errorf("non-PreToolUse events need no decision: %v", d)
	}
	// Denials are recorded.
	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 2000)
	denials := 0
	for _, e := range evs {
		if e.Type == model.EvPolicyDenied {
			denials++
		}
	}
	if denials < 4 {
		t.Errorf("expected recorded denials, got %d", denials)
	}
	// A read-only turn may not write even inside the workspace.
	at.caller.Writable = false
	if d := decide("PreToolUse", "write_to_file", map[string]any{"TargetFile": inside}); d["decision"] != "deny" {
		t.Errorf("read-only turn wrote: %v", d)
	}
	// Fail closed when the turn has ended.
	h.r.mu.Lock()
	delete(h.r.tokens, at.token)
	h.r.mu.Unlock()
	if d := decide("PreToolUse", "view_file", map[string]any{"AbsolutePath": inside}); d["decision"] != "deny" || !strings.Contains(d["reason"].(string), "crew") {
		t.Errorf("stale token must fail closed: %v", d)
	}
	t.Setenv("CREW_BRIDGE_TOKEN", "")
	if d := decide("PreToolUse", "view_file", map[string]any{}); d["decision"] != "deny" {
		t.Errorf("missing environment must fail closed: %v", d)
	}
}
