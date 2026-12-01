package runner

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"crew/internal/coord"
	"crew/internal/mcpbridge"
	"crew/internal/model"
)

// The MCP bridge exposes only the agent's authorized tools and derives the
// sender from the scoped token, never from tool arguments.
func TestMCPBridgeProtocol(t *testing.T) {
	h := start(t, mockTeam(t, "", nil), "anything")
	h.waitFor("runner socket", 10*time.Second, func() bool { return h.r.srv != nil })
	agent, _ := h.st.GetAgentByName(h.run.ID, "reviewer")
	tasks, _ := h.st.ListTasks(h.run.ID)
	ts := &coord.TurnStart{Turn: &model.Turn{ID: "turn-test", TaskID: tasks[0].ID}, Agent: agent, Task: tasks[0], Purpose: "inbox"}
	at := &activeTurn{ts: ts, caller: coord.Caller{Agent: agent, TurnID: "turn-test", TaskID: tasks[0].ID, Workdir: h.repo, Native: true},
		token: "bridge-test-token-0123456789", backend: "claude-code", done: make(chan struct{}), textSeen: map[string]bool{}}
	h.r.mu.Lock()
	h.r.tokens[at.token] = at
	h.r.mu.Unlock()

	ep := h.r.srv.Endpoint
	t.Setenv("CREW_BRIDGE_NET", ep.Network)
	t.Setenv("CREW_BRIDGE_ADDR", ep.Address)
	t.Setenv("CREW_BRIDGE_TOKEN", at.token)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go mcpbridge.Run(inR, outW)
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	send := func(id int, method string, params any) map[string]any {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		inW.Write(append(b, '\n'))
		if !sc.Scan() {
			t.Fatal("bridge closed")
		}
		var resp map[string]any
		json.Unmarshal(sc.Bytes(), &resp)
		return resp
	}
	init := send(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}})
	if init["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %v", init)
	}
	list := send(2, "tools/list", nil)
	var names []string
	for _, tl := range list["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "submit_review") || !strings.Contains(joined, "permission_prompt") || strings.Contains(joined, "write_file") || strings.Contains(joined, "submit_for_review") {
		t.Fatalf("reviewer tool list is wrong: %s", joined)
	}
	call := send(3, "tools/call", map[string]any{"name": "send_message", "arguments": map[string]any{"to": "human", "text": "hello from the bridge"}})
	res := call["result"].(map[string]any)
	if res["isError"] == true {
		t.Fatalf("call failed: %v", res)
	}
	msgs, _ := h.st.ListRunMessages(h.run.ID)
	ok := false
	for _, m := range msgs {
		if m.Body == "hello from the bridge" && m.Sender == "reviewer" {
			ok = true
		}
	}
	if !ok {
		t.Fatal("message was not recorded with the authenticated sender")
	}
	// Out-of-profile calls are denied even when the model asks for them.
	denied := send(4, "tools/call", map[string]any{"name": "submit_for_review", "arguments": map[string]any{"summary": "x"}})
	if denied["result"].(map[string]any)["isError"] != true {
		t.Fatal("reviewer must not submit candidates")
	}
	// Claude Code's permission prompt routes native tools through policy.
	pp := send(5, "tools/call", map[string]any{"name": "permission_prompt", "arguments": map[string]any{"tool_name": "Bash", "input": map[string]any{"command": "rm -rf /"}}})
	text := pp["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"behavior":"deny"`) {
		t.Fatalf("native shell must be denied: %s", text)
	}
	// A token for a finished turn is rejected.
	h.r.mu.Lock()
	delete(h.r.tokens, at.token)
	h.r.mu.Unlock()
	close(at.done)
	stale := send(6, "tools/call", map[string]any{"name": "get_inbox", "arguments": map[string]any{}})
	if r, _ := stale["result"].(map[string]any); r == nil || r["isError"] != true {
		t.Fatalf("stale credential must not work: %v", stale)
	}
	inW.Close()
}

// Cancelling while a developer command runs stops the process tree promptly.
func TestCancelKillsRunningCommand(t *testing.T) {
	h := start(t, mockTeam(t, "workflow:\n  approve_plan: false\n", map[string]string{"developer": "slow"}), "anything")
	h.waitFor("developer command running", 30*time.Second, func() bool { return h.r.C.ActiveOperations() > 0 })
	began := time.Now()
	if err := h.r.C.RequestCancel("human"); err != nil {
		t.Fatal(err)
	}
	h.r.wake()
	h.waitFor("cancelled", 25*time.Second, func() bool { return h.status() == model.RunCancelled })
	if d := time.Since(began); d > 20*time.Second {
		t.Fatalf("cancellation took %s; the 30s command was not terminated", d)
	}
	if h.r.C.ActiveOperations() != 0 {
		t.Fatal("operations still tracked after cancellation")
	}
}
