package runner

import (
	"context"
	"strings"
	"testing"
	"time"

	"crew/internal/coord"
	"crew/internal/integrations/mcptest"
	"crew/internal/model"
	"crew/internal/tools"
)

// External MCP tools reach only the agents the team names, read-only tools
// run at once, other tools wait for the human, an identical call in the same
// turn is not repeated, and every action is recorded.
func TestExternalMCPTools(t *testing.T) {
	calls := &mcptest.Calls{}
	srv := mcptest.ServeHTTP(calls, nil)
	defer srv.Close()
	team := mockTeam(t, "mcp_servers:\n  ci:\n    url: "+srv.URL+"\n    agents: [developer]\n    deny: [slow]\n", nil)
	h := start(t, team, "anything")
	// Let the runner finish its startup recovery, which expires tool
	// approvals left by an earlier runner.
	h.waitFor("plan approval", 30*time.Second, func() bool { return h.pendingApproval(model.ApprovePlan) != nil })
	ctx := context.Background()
	dev, _ := h.st.GetAgentByName(h.run.ID, "developer")
	planner, _ := h.st.GetAgentByName(h.run.ID, "planner")

	has := func(defs []tools.Def, name string) bool {
		for _, d := range defs {
			if d.Name == name {
				return true
			}
		}
		return false
	}
	if defs := h.r.C.ToolsFor(ctx, dev, true); !has(defs, "ci__get_thing") || !has(defs, "ci__create_thing") || has(defs, "ci__slow") || !has(defs, "read_file") {
		t.Fatalf("developer tools: %v", defs)
	}
	if has(h.r.C.ToolsFor(ctx, planner, false), "ci__get_thing") {
		t.Fatal("the planner was not given the ci server")
	}
	if p := h.r.C.SystemPrompt(dev, true); !strings.Contains(p, "ci__* (http)") {
		t.Fatalf("system prompt lacks the external section:\n%s", p)
	}

	devCall := coord.Caller{Agent: dev, TurnID: "turn-ext", Workdir: h.repo}
	if res := h.r.C.CallTool(ctx, devCall, "ci__get_thing", []byte(`{"id":"9"}`)); res.IsError || res.Text != "thing 9" {
		t.Fatalf("read: %+v", res)
	}
	if res := h.r.C.CallTool(ctx, coord.Caller{Agent: planner, TurnID: "turn-p", Workdir: h.repo}, "ci__get_thing", []byte(`{}`)); !res.IsError || !strings.Contains(res.Text, "does not give planner access") {
		t.Fatalf("planner call: %+v", res)
	}

	// A mutating call waits for the human.
	call := func(args string) chan string {
		out := make(chan string, 1)
		go func() {
			res := h.r.C.CallTool(ctx, devCall, "mcp__crew__ci__create_thing", []byte(args))
			out <- res.Text
		}()
		return out
	}
	approval := func() *model.Approval {
		var ap *model.Approval
		h.waitFor("tool approval", 20*time.Second, func() bool { ap = h.pendingApproval(model.ApproveTool); return ap != nil })
		return ap
	}
	got := call(`{"title":"A"}`)
	ap := approval()
	if ap.Action != "ci__create_thing" || ap.Requester != "developer" || !strings.Contains(string(ap.Args), `"title":"A"`) {
		t.Fatalf("approval %+v", ap)
	}
	if calls.Count("create_thing") != 0 {
		t.Fatal("the call ran before approval")
	}
	if err := h.r.C.DecideApproval(ap.ID, true, "", "", "human"); err != nil {
		t.Fatal(err)
	}
	if text := <-got; text != "created A" {
		t.Fatalf("approved call returned %q", text)
	}
	// The same call again this turn returns the recorded result.
	if res := h.r.C.CallTool(ctx, devCall, "ci__create_thing", []byte(`{ "title": "A" }`)); res.IsError || !strings.Contains(res.Text, "not run again") {
		t.Fatalf("repeat: %+v", res)
	}
	if calls.Count("create_thing") != 1 {
		t.Fatalf("create ran %d times", calls.Count("create_thing"))
	}

	got = call(`{"title":"B"}`)
	if err := h.r.C.DecideApproval(approval().ID, false, "not now", "", "human"); err != nil {
		t.Fatal(err)
	}
	if text := <-got; !strings.Contains(text, "did not approve") || !strings.Contains(text, "not now") {
		t.Fatalf("declined call returned %q", text)
	}
	if calls.Count("create_thing") != 1 {
		t.Fatal("a declined call ran")
	}

	xs, _ := h.st.ListExternal(h.run.ID)
	statuses := map[string]string{}
	for _, x := range xs {
		statuses[string(x.Request)] = x.Status
	}
	if len(xs) != 2 {
		t.Fatalf("external actions: %+v", xs)
	}
	var ok, declined bool
	for req, st := range statuses {
		ok = ok || (strings.Contains(req, `"title":"A"`) && st == "succeeded")
		declined = declined || (strings.Contains(req, `"title":"B"`) && st == "declined")
	}
	if !ok || !declined {
		t.Fatalf("statuses %v", statuses)
	}
	evs, _ := h.st.EventsAfter(h.run.ID, 0, "", 1000)
	n := 0
	for _, e := range evs {
		if e.Type == model.EvExternal {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("external events: %d", n)
	}
}
