// Package conformance runs every CLI adapter against fake backends that
// replay recorded event shapes, checking the common adapter contract:
// session ids, text, tool activity, usage, approvals and failure mapping.
package conformance

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"crew/internal/adapter"
	"crew/internal/adapter/antigravity"
	"crew/internal/adapter/claudecode"
	"crew/internal/adapter/codex"
	"crew/internal/adapter/gemini"
	"crew/internal/config"
	"crew/internal/model"
	"crew/internal/tools"
)

func TestMain(m *testing.M) {
	switch os.Getenv("CREW_FAKE_CLI") {
	case "claude":
		fakeClaude()
		os.Exit(0)
	case "codex":
		fakeCodex()
		os.Exit(0)
	case "gemini":
		fakeGemini()
		os.Exit(0)
	case "agy":
		fakeAgy()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func emit(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func fakeClaude() {
	in, _ := bufioReadAll()
	if os.Getenv("CREW_FAKE_MODE") == "auth" {
		emit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": "Invalid API key · Please run /login", "session_id": "s-1"})
		return
	}
	emit(map[string]any{"type": "system", "subtype": "init", "session_id": "s-claude-1", "mcp_servers": []any{map[string]any{"name": "crew", "status": "connected"}}})
	if mode := os.Getenv("CREW_FAKE_MODE"); strings.HasPrefix(mode, "limit") {
		// A usage limit: Claude Code reports it with a rate_limit_event,
		// then ends the turn with the limit message, as an error or not.
		emit(map[string]any{"type": "rate_limit_event", "session_id": "s-claude-1", "rate_limit_info": map[string]any{
			"status": "rejected", "resetsAt": 1764950400, "rateLimitType": "five_hour"}})
		emit(map[string]any{"type": "result", "subtype": "success", "is_error": mode == "limit", "result": "You've hit your limit · resets 3pm", "session_id": "s-claude-1"})
		return
	}
	emit(map[string]any{"type": "assistant", "session_id": "s-claude-1", "message": map[string]any{"content": []any{
		map[string]any{"type": "text", "text": "Working on: " + firstLine(in)},
		map[string]any{"type": "tool_use", "id": "tu1", "name": "mcp__crew__run_check", "input": map[string]any{"command": "go test ./..."}},
	}}})
	emit(map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": []any{map[string]any{"type": "text", "text": "check passed"}}},
	}}})
	emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "All done.", "session_id": "s-claude-1",
		"total_cost_usd": 0.0123, "usage": map[string]any{"input_tokens": 10, "output_tokens": 20, "cache_read_input_tokens": 100}})
}

func fakeGemini() {
	in, _ := bufioReadAll()
	if !strings.Contains(in, "crew-role-instructions") {
		emit(map[string]any{"type": "result", "status": "error", "error": map[string]any{"message": "missing role instructions"}})
		return
	}
	emit(map[string]any{"type": "init", "session_id": "g-1", "model": "gemini-test"})
	emit(map[string]any{"type": "message", "role": "assistant", "content": "Reviewing ", "delta": true})
	emit(map[string]any{"type": "message", "role": "assistant", "content": "the change.", "delta": true})
	emit(map[string]any{"type": "tool_use", "tool_name": "submit_review", "tool_id": "t1", "parameters": map[string]any{"verdict": "approve"}})
	emit(map[string]any{"type": "tool_result", "tool_id": "t1", "status": "success", "output": "recorded"})
	emit(map[string]any{"type": "result", "status": "success", "stats": map[string]any{"input_tokens": 50, "output_tokens": 7, "total_tokens": 57}})
}

func fakeCodex() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var wmu sync.Mutex
	send := func(v any) {
		wmu.Lock()
		emit(v)
		wmu.Unlock()
	}
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		id := m["id"]
		switch m["method"] {
		case "initialize":
			send(map[string]any{"id": id, "result": map[string]any{"userAgent": "codex-fake"}})
		case "thread/start":
			send(map[string]any{"id": id, "result": map[string]any{"thread": map[string]any{"id": "th-1"}}})
		case "turn/start":
			logFake("turn/start", m["params"])
			send(map[string]any{"id": id, "result": map[string]any{"turn": map[string]any{"id": "tn-1", "status": "inProgress"}}})
			if os.Getenv("CREW_FAKE_MODE") == "limit" {
				send(map[string]any{"method": "account/rateLimits/updated", "params": map[string]any{"rateLimits": map[string]any{
					"primary":   map[string]any{"usedPercent": 100, "windowDurationMins": 300, "resetsAt": 1764950400},
					"secondary": map[string]any{"usedPercent": 40, "windowDurationMins": 10080, "resetsAt": 1765400000}}}})
				send(map[string]any{"method": "turn/completed", "params": map[string]any{"turn": map[string]any{"id": "tn-1", "status": "failed",
					"error": map[string]any{"message": "You've hit your usage limit.", "codexErrorInfo": "usageLimitExceeded"}}}})
				continue
			}
			if os.Getenv("CREW_FAKE_MODE") == "mcpfail" {
				send(map[string]any{"method": "mcpServer/startupStatus/updated", "params": map[string]any{"name": "crew", "status": "failed", "error": "spawn failed"}})
				continue
			}
			send(map[string]any{"method": "item/started", "params": map[string]any{"item": map[string]any{"type": "commandExecution", "id": "i1", "command": "ls"}}})
			// Escalation request: the client must answer before the turn ends.
			send(map[string]any{"id": 900, "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": "th-1", "turnId": "tn-1", "itemId": "i1", "command": "curl example.com", "reason": "needs network"}})
		case nil:
			rid := fmt.Sprint(id)
			res, _ := m["result"].(map[string]any)
			logFake("response-"+rid, res)
			switch rid {
			case "900":
				decision := fmt.Sprint(res["decision"])
				send(map[string]any{"method": "item/completed", "params": map[string]any{"item": map[string]any{"type": "commandExecution", "id": "i1", "status": "completed", "aggregatedOutput": "decision=" + decision}}})
				// v2 file-change, permission and elicitation requests.
				send(map[string]any{"id": 901, "method": "item/fileChange/requestApproval", "params": map[string]any{"threadId": "th-1", "turnId": "tn-1", "itemId": "i3", "grantRoot": `C:\outside`, "reason": "write outside", "startedAtMs": 1}})
				send(map[string]any{"id": 902, "method": "item/permissions/requestApproval", "params": map[string]any{"threadId": "th-1", "turnId": "tn-1", "itemId": "i4", "cwd": ".", "permissions": map[string]any{"network": map[string]any{"enabled": true}}, "startedAtMs": 1}})
				send(map[string]any{"id": 903, "method": "mcpServer/elicitation/request", "params": map[string]any{"serverName": "other"}})
			case "903":
				send(map[string]any{"method": "item/completed", "params": map[string]any{"item": map[string]any{"type": "agentMessage", "id": "i2", "text": "Implemented the change."}}})
				send(map[string]any{"method": "thread/tokenUsage/updated", "params": map[string]any{"tokenUsage": map[string]any{"total": map[string]any{"inputTokens": 30, "outputTokens": 9}, "last": map[string]any{"inputTokens": 30, "outputTokens": 9}}}})
				send(map[string]any{"method": "turn/completed", "params": map[string]any{"turn": map[string]any{"id": "tn-1", "status": "completed"}}})
			}
		}
	}
}

// logFake appends what a fake backend received to $CREW_FAKE_LOG so tests can
// inspect it.
func logFake(kind string, v any) {
	p := os.Getenv("CREW_FAKE_LOG")
	if p == "" {
		return
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(map[string]any{"kind": kind, "data": v})
	f.Write(append(b, '\n'))
}

func readFakeLog(t *testing.T, path string) map[string]map[string]any {
	t.Helper()
	b, _ := os.ReadFile(path)
	out := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			Kind string         `json:"kind"`
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal([]byte(line), &e) == nil {
			out[e.Kind] = e.Data
		}
	}
	return out
}

func bufioReadAll() (string, error) {
	b := new(strings.Builder)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		b.WriteString(sc.Text() + "\n")
	}
	return b.String(), sc.Err()
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

type host struct {
	mu        sync.Mutex
	events    []adapter.Event
	decisions []string
	allow     bool
}

func (h *host) CallTool(context.Context, string, json.RawMessage) tools.Result { return tools.OK("ok") }
func (h *host) Bridge() adapter.BridgeInfo {
	return adapter.BridgeInfo{Command: "crew", Args: []string{"mcp-bridge"}, Env: map[string]string{"CREW_BRIDGE_TOKEN": "t"}}
}
func (h *host) DecideNative(_ context.Context, tool string, _ []string, detail string, _ json.RawMessage) (bool, string) {
	h.mu.Lock()
	h.decisions = append(h.decisions, tool+": "+detail)
	h.mu.Unlock()
	return h.allow, "policy"
}
func (h *host) LoadConversation() ([]byte, error) { return nil, nil }
func (h *host) SaveConversation([]byte) error     { return nil }
func (h *host) BeginToolCall(string, string, json.RawMessage) (*model.ToolCall, error) {
	return nil, nil
}
func (h *host) EndToolCall(string, string, string)     {}
func (h *host) UnfinishedToolCalls() []*model.ToolCall { return nil }
func (h *host) Emit(e adapter.Event) {
	h.mu.Lock()
	h.events = append(h.events, e)
	h.mu.Unlock()
}
func (h *host) SetPID(int)                       {}
func (h *host) BridgeUsed() bool                 { return true }
func (h *host) Redact(s string) string           { return s }
func (h *host) AgentEnv(keep ...string) []string { return os.Environ() }

func (h *host) kinds() map[adapter.EventKind]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[adapter.EventKind]int{}
	for _, e := range h.events {
		out[e.Kind]++
	}
	return out
}

func request(t *testing.T, h *host, backend string) adapter.TurnRequest {
	return adapter.TurnRequest{RunID: "r", TurnID: "turn-1", AgentName: "a", Role: "developer", Agent: config.Agent{Backend: backend},
		Workdir: t.TempDir(), Writable: true, SystemPrompt: "role", Prompt: "Implement the plan\nmore", ScratchDir: t.TempDir(), Host: h}
}

func useFake(t *testing.T, kind, binEnv string) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(binEnv, exe)
	t.Setenv("CREW_FAKE_CLI", kind)
}

func TestClaudeAdapterContract(t *testing.T) {
	useFake(t, "claude", "CREW_CLAUDE_BIN")
	h := &host{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := (&claudecode.Claude{}).RunTurn(ctx, request(t, h, "claude-code"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NativeSession != "s-claude-1" || !res.CostKnown || res.CostUSD != 0.0123 || res.InputTokens != 110 || res.OutputTokens != 20 {
		t.Fatalf("result: %+v", res)
	}
	k := h.kinds()
	if k[adapter.EvText] == 0 || k[adapter.EvToolCall] != 1 || k[adapter.EvToolDone] != 1 || k[adapter.EvUsage] != 1 {
		t.Fatalf("events: %v", k)
	}
	t.Setenv("CREW_FAKE_MODE", "auth")
	_, err = (&claudecode.Claude{}).RunTurn(ctx, request(t, &host{}, "claude-code"))
	if adapter.KindOf(err) != "auth" {
		t.Fatalf("auth failure must map to kind auth, got %v (%s)", err, adapter.KindOf(err))
	}
	// A usage limit carries the reset time from the rate_limit_event, also
	// when the turn ends as a "success" holding only the limit message.
	for _, mode := range []string{"limit", "limit-success"} {
		t.Setenv("CREW_FAKE_MODE", mode)
		_, err = (&claudecode.Claude{}).RunTurn(ctx, request(t, &host{}, "claude-code"))
		if adapter.KindOf(err) != "quota" || !adapter.ResetAt(err, time.Now()).Equal(time.Unix(1764950400, 0)) {
			t.Fatalf("%s: want a quota failure resetting at the event's time, got %v (%s, %v)", mode, err, adapter.KindOf(err), adapter.ResetAt(err, time.Now()))
		}
	}
}

// Codex's usage limit failure resets when its exhausted rate-limit window does.
func TestCodexUsageLimit(t *testing.T) {
	useFake(t, "codex", "CREW_CODEX_BIN")
	t.Setenv("CREW_FAKE_MODE", "limit")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := (&codex.Codex{}).RunTurn(ctx, request(t, &host{}, "codex"))
	if adapter.KindOf(err) != "quota" || !adapter.ResetAt(err, time.Now()).Equal(time.Unix(1764950400, 0)) {
		t.Fatalf("want a quota failure resetting with the primary window, got %v (%s, %v)", err, adapter.KindOf(err), adapter.ResetAt(err, time.Now()))
	}
}

func TestGeminiAdapterContract(t *testing.T) {
	useFake(t, "gemini", "CREW_GEMINI_BIN")
	h := &host{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := (&gemini.Gemini{}).RunTurn(ctx, request(t, h, "gemini-cli"))
	if err != nil {
		t.Fatal(err)
	}
	if res.NativeSession != "g-1" || res.InputTokens != 50 || res.CostKnown {
		t.Fatalf("result: %+v", res)
	}
	if !strings.Contains(res.FinalText, "Reviewing the change.") {
		t.Fatalf("streamed deltas must be assembled: %q", res.FinalText)
	}
	if k := h.kinds(); k[adapter.EvToolCall] != 1 || k[adapter.EvToolDone] != 1 {
		t.Fatalf("events: %v", k)
	}
}

func TestCodexAdapterContract(t *testing.T) {
	useFake(t, "codex", "CREW_CODEX_BIN")
	for _, allow := range []bool{false, true} {
		h := &host{allow: allow}
		logPath := t.TempDir() + "/fake.log"
		t.Setenv("CREW_FAKE_LOG", logPath)
		req := request(t, h, "codex")
		req.Agent.Model, req.Agent.Effort = "gpt-6.2-sol", "high"
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		res, err := (&codex.Codex{}).RunTurn(ctx, req)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if res.NativeSession != "th-1" || res.InputTokens != 30 || !strings.Contains(res.FinalText, "Implemented") {
			t.Fatalf("result: %+v", res)
		}
		if len(h.decisions) != 3 || !strings.Contains(h.decisions[0], "curl example.com") || !strings.Contains(strings.Join(h.decisions, "|"), "write outside") {
			t.Fatalf("command, file-change and permission requests must all reach crew policy: %v", h.decisions)
		}
		log := readFakeLog(t, logPath)
		if ts := log["turn/start"]; ts["model"] != "gpt-6.2-sol" || ts["effort"] != "high" {
			t.Fatalf("turn/start must carry the agent's model and effort, got %v", ts)
		}
		wantFile, wantPerms := "decline", 0
		if allow {
			wantFile, wantPerms = "accept", 1
		}
		if d := log["response-901"]["decision"]; d != wantFile {
			t.Fatalf("file-change approval: got %v want %s", d, wantFile)
		}
		perms, _ := log["response-902"]["permissions"].(map[string]any)
		if len(perms) != wantPerms || log["response-902"]["scope"] != "turn" {
			t.Fatalf("permission request: granted %v (scope %v); declined requests must grant nothing", perms, log["response-902"]["scope"])
		}
		if a := log["response-903"]["action"]; a != "decline" {
			t.Fatalf("elicitations from servers other than crew must be declined, got %v", a)
		}
		want := "decision=decline"
		if allow {
			want = "decision=accept"
		}
		found := false
		for _, e := range h.events {
			if e.Tool != nil && strings.Contains(e.Tool.Output, want) {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected %s to be sent back to codex", want)
		}
	}
}

// fakeAgy follows the documented agy headless stream-json contract.
func fakeAgy() {
	args := strings.Join(os.Args[1:], " ")
	in, _ := bufioReadAll()
	var user struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	_ = json.Unmarshal([]byte(firstLine(in)), &user)
	cwd, _ := os.Getwd()
	mcp, errM := os.ReadFile(cwd + "/.agents/mcp_config.json")
	hooks, errH := os.ReadFile(cwd + "/.agents/hooks.json")
	problem := ""
	switch {
	case user.Event != "user" || !strings.Contains(user.Message.Content, "crew-role-instructions"):
		problem = "bad stdin event"
	case !strings.Contains(args, "--input-format stream-json") || !strings.Contains(args, "--output-format stream-json") || !strings.Contains(args, "--add-dir"):
		problem = "missing flags: " + args
	case errM != nil || !strings.Contains(string(mcp), "\"crew\"") || !strings.Contains(string(mcp), "mcp-bridge"):
		problem = "missing crew MCP server config"
	case errH != nil || !strings.Contains(string(hooks), "agy-hook") || !strings.Contains(string(hooks), "PreToolUse"):
		problem = "missing policy hook"
	case os.Getenv("CREW_BRIDGE_TOKEN") == "":
		problem = "bridge env not passed"
	}
	if os.Getenv("CREW_FAKE_MODE") == "auth" {
		emit(map[string]any{"event": "result", "result": map[string]any{"conversation_id": "c-1", "status": "ERROR", "error": "authentication required: sign in with agy"}})
		return
	}
	if os.Getenv("CREW_FAKE_MODE") == "login" {
		// agy 1.5.20 behaviour: wait for an interactive sign-in.
		fmt.Fprintln(os.Stderr, "Authentication required. Please visit the URL to log in:")
		fmt.Fprintln(os.Stderr, "Waiting for authentication (timeout 60s)...")
		time.Sleep(60 * time.Second)
		return
	}
	if problem != "" {
		emit(map[string]any{"event": "result", "result": map[string]any{"conversation_id": "c-1", "status": "ERROR", "error": problem}})
		return
	}
	emit(map[string]any{"event": "init", "conversation_id": "conv-agy-1", "init": map[string]any{"cwd": cwd, "tools": []string{"run_command", "write_to_file"}, "permission_mode": "request-review"}})
	step := func(m map[string]any) {
		m["conversation_id"] = "conv-agy-1"
		emit(map[string]any{"event": "step_update", "step_update": m})
	}
	step(map[string]any{"step_index": 1, "state": "ACTIVE", "step_type": "agent_response", "text_delta": "Implementing "})
	step(map[string]any{"step_index": 1, "state": "DONE", "step_type": "agent_response", "text_delta": "the change."})
	step(map[string]any{"step_index": 2, "state": "ACTIVE", "step_type": "tool", "tool_name": "call_mcp_tool", "tool_info": map[string]any{"name": "call_mcp_tool", "parameters": map[string]any{"ServerName": "crew", "ToolName": "submit_for_review"}}})
	step(map[string]any{"step_index": 2, "state": "DONE", "step_type": "tool", "tool_name": "call_mcp_tool", "tool_info": map[string]any{"name": "call_mcp_tool", "output": "Candidate recorded"}})
	emit(map[string]any{"event": "result", "result": map[string]any{"conversation_id": "conv-agy-1", "status": "SUCCESS", "response": "Done.", "num_turns": 1,
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 20, "thinking_tokens": 5, "cache_read_tokens": 50, "total_tokens": 175}}})
}

func TestAntigravityAdapterContract(t *testing.T) {
	useFake(t, "agy", "CREW_AGY_BIN")
	h := &host{}
	req := request(t, h, "antigravity")
	req.Purpose = "owner"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := (&antigravity.Antigravity{}).RunTurn(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.NativeSession != "conv-agy-1" || res.InputTokens != 150 || res.OutputTokens != 25 || res.CostKnown || res.FinalText != "Done." {
		t.Fatalf("result: %+v", res)
	}
	k := h.kinds()
	if k[adapter.EvText] != 1 || k[adapter.EvToolCall] != 1 || k[adapter.EvToolDone] != 1 {
		t.Fatalf("events: %v", k)
	}
	for _, e := range h.events {
		if e.Kind == adapter.EvText && e.Text != "Implementing the change." {
			t.Fatalf("text deltas must be assembled per step: %q", e.Text)
		}
	}
	// The token-bearing workspace config is removed after the turn, and
	// nothing is written into the repository workspace.
	if _, err := os.Stat(req.ScratchDir + "/agy/a/.agents/mcp_config.json"); err == nil {
		t.Fatal("mcp_config.json with the turn token must be removed")
	}
	if entries, _ := os.ReadDir(req.Workdir); len(entries) != 0 {
		t.Fatalf("agy config leaked into the repository workspace: %v", entries)
	}
	// Resume passes the conversation id back.
	req2 := request(t, &host{}, "antigravity")
	req2.NativeSession = "conv-agy-1"
	if _, err := (&antigravity.Antigravity{}).RunTurn(ctx, req2); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREW_FAKE_MODE", "auth")
	_, err = (&antigravity.Antigravity{}).RunTurn(ctx, request(t, &host{}, "antigravity"))
	if adapter.KindOf(err) != "auth" {
		t.Fatalf("authentication required must map to auth, got %v", err)
	}
}

func TestAntigravityFailsFastOnSignInPrompt(t *testing.T) {
	useFake(t, "agy", "CREW_AGY_BIN")
	t.Setenv("CREW_FAKE_MODE", "login")
	began := time.Now()
	_, err := (&antigravity.Antigravity{}).RunTurn(context.Background(), request(t, &host{}, "antigravity"))
	if adapter.KindOf(err) != "auth" || !strings.Contains(err.Error(), "GEMINI_API_KEY") {
		t.Fatalf("expected an actionable auth failure, got %v", err)
	}
	if d := time.Since(began); d > 10*time.Second {
		t.Fatalf("turn hung for %s waiting for an interactive sign-in", d)
	}
}

// TestAntigravityLiveUnauthenticated runs the real agy binary when
// CREW_LIVE_AGY=1 and no credentials are configured.
func TestAntigravityLiveUnauthenticated(t *testing.T) {
	if os.Getenv("CREW_LIVE_AGY") != "1" {
		t.Skip("set CREW_LIVE_AGY=1 to run against the installed agy")
	}
	t.Setenv("GEMINI_API_KEY", "")
	began := time.Now()
	_, err := (&antigravity.Antigravity{}).RunTurn(context.Background(), request(t, &host{}, "antigravity"))
	t.Logf("real agy: %v (after %s)", err, time.Since(began).Round(time.Millisecond))
	if adapter.KindOf(err) != "auth" {
		t.Fatalf("expected auth failure, got %v", err)
	}
}

func TestCodexReportsMCPStartupFailure(t *testing.T) {
	useFake(t, "codex", "CREW_CODEX_BIN")
	t.Setenv("CREW_FAKE_MODE", "mcpfail")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := (&codex.Codex{}).RunTurn(ctx, request(t, &host{}, "codex"))
	if adapter.KindOf(err) != "incompatible" || !strings.Contains(err.Error(), "crew MCP server failed") {
		t.Fatalf("expected an incompatible failure naming the crew MCP server, got %v", err)
	}
}
