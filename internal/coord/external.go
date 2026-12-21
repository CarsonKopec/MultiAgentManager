package coord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"crew/internal/ids"
	"crew/internal/integrations"
	"crew/internal/model"
	"crew/internal/tools"
)

// SetExternal attaches the run's external MCP servers (GitHub, Jenkins, ...).
func (c *Coordinator) SetExternal(m *integrations.Manager) { c.Ext = m }

// ToolsFor returns the crew tools an agent's profile grants plus the tools
// of the external MCP servers the team file gives it. managed selects the
// managed-loop catalog (with workspace tools).
func (c *Coordinator) ToolsFor(ctx context.Context, a *model.Agent, managed bool) []tools.Def {
	var defs []tools.Def
	for _, d := range tools.For(a.Permissions, managed) {
		if d.Name == "submit_answer" && !c.answersQuestions() {
			continue
		}
		if d.Name == "request_research" && !c.canRequestResearch(a.Name) {
			continue
		}
		if d.Name == "escalate" && a.Name != c.delegate() {
			continue
		}
		if d.Name == "open_pull_request" && (c.lead == "" || a.Name != c.lead) {
			continue
		}
		defs = append(defs, d)
	}
	for _, t := range c.Ext.ToolsFor(ctx, a.Name, a.Role) {
		defs = append(defs, t.Def())
	}
	return defs
}

// externalSection tells an agent which external servers it can reach.
func (c *Coordinator) externalSection(a *model.Agent) string {
	servers := c.Ext.ServersFor(a.Name, a.Role)
	if len(servers) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nExternal tools: you can also call tools from these MCP servers, named <server>__<tool>:")
	for _, s := range servers {
		cfg := c.Cfg.MCPServers[s]
		fmt.Fprintf(&b, " %s__* (%s)", s, cfg.Transport())
	}
	b.WriteString(".\nThey act on real services outside the workspace. Calls the team marked for approval wait until the human decides; if one is declined, do not retry it, adjust or report instead. Prefer read-only calls, and never repeat a call that changed something unless the result says it failed.\n")
	return b.String()
}

// callExternal runs a tool of an external MCP server under the team's
// policy: per-agent access, the human's approval where required, and a
// record of every action that may change something.
func (c *Coordinator) callExternal(ctx context.Context, caller Caller, name string, raw json.RawMessage) tools.Result {
	t, err := c.Ext.Tool(ctx, name)
	if err != nil {
		return tools.Errorf("%v", err)
	}
	if !c.Ext.ServesAgent(t, caller.Agent.Name, caller.Agent.Role) {
		return c.deny(caller, name, raw, fmt.Sprintf("the team file does not give %s access to the %s MCP server", caller.Agent.Name, t.Server))
	}
	args, err := objectArgs(raw)
	if err != nil {
		return tools.Errorf("invalid arguments for %s: %v", name, err)
	}
	if t.ReadOnly && t.Mode == integrations.Run {
		return c.runExternal(ctx, caller, t, args, nil)
	}

	run, err := c.St.GetRun(c.RunID)
	if err != nil {
		return tools.Errorf("run unavailable: %v", err)
	}
	if run.Status == model.RunCancelling || run.Status.Terminal() {
		return tools.Errorf("the run is %s; no further external actions are taken", run.Status)
	}
	// Record the action first, so an identical call later in the same turn
	// returns the outcome instead of acting twice.
	req, _ := json.Marshal(map[string]any{"server": t.Server, "tool": t.Name, "args": args,
		"agent": caller.Agent.Name, "task_id": caller.TaskID, "turn_id": caller.TurnID})
	x, err := c.St.UpsertExternal(&model.ExternalAction{ID: ids.New("ext"), RunID: c.RunID, Kind: "mcp:" + name,
		IdempotencyKey: ids.Hash(c.RunID, caller.TurnID, name, string(args)), Status: "pending", Request: c.Red.Bytes(req)})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	switch x.Status {
	case "succeeded":
		return tools.OK("%s\n(An identical call already ran this turn; this is its recorded result. It was not run again.)", x.Result)
	case "in_progress", "uncertain":
		return tools.Errorf("an identical %s call earlier in this turn has an unknown outcome (%s); check the service before acting again", name, x.Result)
	case "declined":
		return tools.Errorf("the human already declined this exact call this turn (%s); do not retry it", x.Result)
	}
	if t.Mode == integrations.Ask {
		ok, note := c.RequestToolApproval(ctx, caller, name, t.Server+" MCP server", args)
		if !ok {
			if note == "" {
				note = "declined"
			}
			_ = c.St.SetExternalStatus(x.ID, "declined", note)
			c.LogEvent(model.EvExternal, caller.TaskID, caller.Agent.ID, caller.Agent.Name,
				fmt.Sprintf("%s by %s: not approved (%s)", name, caller.Agent.Name, firstLine(note, 120)),
				map[string]any{"server": t.Server, "tool": t.Name, "status": "declined", "note": note, "turn_id": caller.TurnID})
			return tools.Errorf("the human did not approve %s: %s. Do not retry it; adjust your approach or report back.", name, note)
		}
	}
	return c.runExternal(ctx, caller, t, args, x)
}

// runExternal performs the call and records its outcome when x is set.
func (c *Coordinator) runExternal(ctx context.Context, caller Caller, t integrations.Tool, args json.RawMessage, x *model.ExternalAction) tools.Result {
	if x != nil {
		_ = c.St.SetExternalStatus(x.ID, "in_progress", "calling")
	}
	start := time.Now()
	res, err := c.Ext.Call(ctx, t, args, caller.Images)
	data := map[string]any{"server": t.Server, "tool": t.Name, "mode": t.Mode.String(), "read_only": t.ReadOnly,
		"turn_id": caller.TurnID, "args": clip(c.Red.String(string(args)), 2000), "ms": time.Since(start).Milliseconds()}
	record := func(status, result string) {
		if x == nil {
			return
		}
		_ = c.St.SetExternalStatus(x.ID, status, clip(result, 4000))
		data["status"] = status
		data["result"] = clip(result, 500)
		c.LogEvent(model.EvExternal, caller.TaskID, caller.Agent.ID, caller.Agent.Name,
			fmt.Sprintf("%s by %s: %s", t.Exposed, caller.Agent.Name, status), data)
	}
	if err != nil {
		msg := fmt.Sprintf("%s failed: %v", t.Exposed, err)
		if integrations.Uncertain(err) {
			record("uncertain", err.Error())
			if !t.ReadOnly {
				msg += ". The request may have reached the service; check its state before trying again."
			}
		} else {
			record("failed", err.Error())
		}
		return tools.Errorf("%s", msg)
	}
	if res.IsError {
		record("failed", res.Text)
	} else {
		record("succeeded", res.Text)
	}
	// The record keeps only the text, whose markers name the images.
	return tools.Result{Text: res.Text, IsError: res.IsError, Images: res.Images}
}

// objectArgs checks that arguments are a JSON object and compacts them so
// identical calls hash alike.
func objectArgs(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return json.RawMessage(`{}`), nil
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep large ids exact
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	b, err := json.Marshal(m) // sorted keys
	if err != nil {
		return nil, err
	}
	return b, nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
