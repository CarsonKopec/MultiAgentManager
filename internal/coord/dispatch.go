package coord

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/tools"
	"crew/internal/workspace"
)

// CallTool is the single entry point for agent tool calls from both the MCP
// bridge and the managed agent loop. Authorization is derived from the
// caller's credential and permission profile, never from the model output.
func (c *Coordinator) CallTool(ctx context.Context, caller Caller, name string, raw json.RawMessage) tools.Result {
	name = strings.TrimPrefix(name, "mcp__crew__")
	if c.Ext.Owns(name) {
		return c.callExternal(ctx, caller, name, raw)
	}
	def, ok := tools.Lookup(name)
	if !ok {
		return tools.Errorf("unknown tool %q", name)
	}
	if name == tools.PermissionPromptTool.Name {
		return c.permissionPrompt(ctx, caller, raw)
	}
	if caller.Native && def.ManagedOnly {
		return c.deny(caller, name, raw, "this tool is not offered to CLI backends; use your native file tools")
	}
	if !tools.Allowed(caller.Agent.Permissions, def.Cap) {
		return c.deny(caller, name, raw, fmt.Sprintf("the %s permission profile does not grant %s", caller.Agent.Permissions, def.Cap))
	}
	if (def.Cap == tools.CapWrite || def.Cap == tools.CapExec) && !caller.Writable {
		return c.deny(caller, name, raw, "this turn has read-only access to its workspace")
	}
	run, err := c.St.GetRun(c.RunID)
	if err != nil {
		return tools.Errorf("run unavailable: %v", err)
	}
	if def.Mutating && (run.Status == model.RunCancelling || run.Status.Terminal()) {
		return tools.Errorf("the run is %s; no further changes are accepted", run.Status)
	}
	args, err := tools.Validate(def, raw)
	if err != nil {
		return tools.Errorf("invalid arguments for %s: %v", name, err)
	}
	key := ids.Hash(caller.TurnID, name, string(raw))
	me := caller.Agent.Name

	switch name {
	case "send_message":
		m, err := c.SendMessage(me, tools.Str(args, "to"), tools.Str(args, "task_id"), caller.TaskID, tools.Str(args, "text"), key)
		if err != nil {
			return tools.Errorf("%v", err)
		}
		return tools.OK("message %s queued for %s", m.ID, m.Recipient)
	case "ask":
		q, dup, err := c.Ask(me, tools.Str(args, "to"), tools.Str(args, "task_id"), caller.TaskID, caller.TurnID, tools.Str(args, "question"), key)
		if err != nil {
			return tools.Errorf("%v", err)
		}
		note := ""
		if dup {
			note = " (duplicate request; returning the existing question)"
		}
		return tools.OK(`{"question_id":%q,"status":"open"}%s
If you cannot continue without the answer, end your turn now; you will be resumed when %s replies.`, q.ID, note, q.Addressee)
	case "reply":
		m, err := c.Reply(me, tools.Str(args, "question_id"), tools.Str(args, "text"), key)
		if err != nil {
			return tools.Errorf("%v", err)
		}
		return tools.OK("reply %s recorded for question %s", m.ID, m.QuestionID)
	case "escalate":
		if me != c.delegate() {
			return tools.Errorf("escalate is only for the agent that answers the human's questions (workflow.human_question_agent)")
		}
		q, err := c.Escalate(me, tools.Str(args, "question_id"), tools.Str(args, "reason"), key)
		if err != nil {
			return tools.Errorf("%v", err)
		}
		return tools.OK("question %s was returned to the human with your reason. Do not answer it; end your turn.", q.ID)
	case "handoff":
		task, dup, err := c.Handoff(me, tools.Str(args, "to"), tools.Str(args, "task_id"), tools.Str(args, "summary"), tools.Strs(args, "artifacts"), key, me)
		if err != nil {
			return tools.Errorf("%v", err)
		}
		if dup {
			return tools.OK("handoff already recorded; task #%d is owned by %s", task.Seq, c.AgentName(task.OwnerAgentID))
		}
		return tools.OK("task #%d is now owned by %s. You no longer own it: end your turn.", task.Seq, tools.Str(args, "to"))
	case "get_inbox":
		page, err := c.Inbox(me, caller.TurnID, int64(tools.Int(args, "cursor", 0)))
		if err != nil {
			return tools.Errorf("%v", err)
		}
		if len(page.Messages) == 0 {
			return tools.OK(`{"messages":[],"next_cursor":%d}`, page.NextCursor)
		}
		return tools.OK("%s\nnext_cursor: %d", FormatMessages(page.Messages), page.NextCursor)
	case "get_task":
		ref := tools.Str(args, "task_id")
		if ref == "" {
			ref = caller.TaskID
		}
		task, err := c.St.FindTask(c.RunID, ref)
		if err != nil {
			return tools.Errorf("%v", err)
		}
		brief := c.TaskBrief(ctx, task, caller)
		if docs := c.documentsFor(task.ID); len(docs) > 0 {
			var names []string
			for _, d := range docs {
				names = append(names, d.Name)
			}
			brief += "\nDocuments (read with read_document): " + strings.Join(names, ", ") + "\n"
		}
		return tools.OK("%s", brief)
	case "read_document":
		return c.readDocument(caller, args)
	case "request_research":
		return c.RequestResearch(caller, tools.Str(args, "task_id"), tools.Str(args, "topic"), tools.Str(args, "question"), key)
	case "submit_findings":
		return c.SubmitFindings(caller, tools.Str(args, "question_id"), tools.Str(args, "summary"), tools.Str(args, "findings"), key)
	case "report_blocked":
		return c.reportBlocked(caller, tools.Str(args, "task_id"), tools.Str(args, "reason"))
	case "submit_plan":
		return c.SubmitPlan(caller, tools.Str(args, "request"), tools.Str(args, "summary"), tools.Str(args, "plan"), tools.Strs(args, "acceptance_criteria"), partsArg(args))
	case "open_pull_request":
		return c.OpenPullRequest(caller)
	case "accept_work":
		return c.AcceptWork(caller, tools.Str(args, "summary"))
	case "request_followup":
		return c.RequestFollowup(caller, tools.Str(args, "summary"), partsArg(args))
	case "submit_answer":
		return c.SubmitAnswer(ctx, caller, tools.Str(args, "summary"), tools.Str(args, "answer"))
	case "submit_for_review":
		return c.SubmitForReview(ctx, caller, tools.Str(args, "summary"))
	case "submit_report":
		return c.SubmitReport(ctx, caller, tools.Str(args, "summary"), tools.Str(args, "report"))
	case "submit_review":
		var findings []model.Finding
		if arr, ok := args["findings"].([]any); ok {
			for _, f := range arr {
				m, _ := f.(map[string]any)
				findings = append(findings, model.Finding{Severity: tools.Str(m, "severity"), File: tools.Str(m, "file"), Line: tools.Int(m, "line", 0), Text: tools.Str(m, "text")})
			}
		}
		return c.SubmitReview(ctx, caller, tools.Str(args, "verdict"), tools.Str(args, "summary"), findings)
	case "run_check":
		return c.RunCheck(ctx, caller, tools.Str(args, "command"), tools.Int(args, "timeout_seconds", 0))
	case "run_command":
		return c.RunCommand(ctx, caller, tools.Str(args, "command"), tools.Int(args, "timeout_seconds", 0))
	case "read_file":
		return c.readFile(caller, args)
	case "list_files":
		return c.listFiles(ctx, caller, args)
	case "search_files":
		return c.searchFiles(ctx, caller, args)
	case "write_file":
		return c.writeFile(caller, args)
	case "edit_file":
		return c.editFile(caller, args)
	case "apply_patch":
		return c.applyPatch(ctx, caller, args)
	case "git_status":
		return c.gitStatus(ctx, caller)
	case "git_diff":
		return c.gitDiff(ctx, caller, args)
	}
	return tools.Errorf("tool %s is not implemented", name)
}

// deny records a policy denial and returns it to the model.
func (c *Coordinator) deny(caller Caller, tool string, raw json.RawMessage, reason string) tools.Result {
	args := string(raw)
	if len(args) > 2000 {
		args = args[:2000] + "…"
	}
	c.LogEvent(model.EvPolicyDenied, caller.TaskID, caller.Agent.ID, caller.Agent.Name,
		fmt.Sprintf("denied %s for %s: %s", tool, caller.Agent.Name, reason),
		map[string]any{"tool": tool, "args": args, "reason": reason, "profile": caller.Agent.Permissions, "turn_id": caller.TurnID})
	return tools.Errorf("denied by crew policy: %s", reason)
}

// partsArg reads the parts of submit_plan and request_followup.
func partsArg(args map[string]any) []planPart {
	var parts []planPart
	if arr, ok := args["parts"].([]any); ok {
		for _, x := range arr {
			if m, ok := x.(map[string]any); ok {
				parts = append(parts, planPart{Title: tools.Str(m, "title"), Description: tools.Str(m, "description"),
					Size: tools.Str(m, "size"), Worker: tools.Str(m, "worker")})
			}
		}
	}
	return parts
}

func (c *Coordinator) reportBlocked(caller Caller, ref, reason string) tools.Result {
	moved := ""
	err := c.Update(func(t *Txn) error {
		task, err := c.resolveTask(&t.Q, ref, caller.TaskID)
		if err != nil {
			return err
		}
		if task.OwnerAgentID != caller.Agent.ID {
			return fmt.Errorf("you do not own task #%d; send a message to its owner instead", task.Seq)
		}
		// A small worker's part goes to a large worker instead of waiting
		// for the human.
		ok, err := t.handUp(task, "it reported a blocker", caller.Agent.Name+" reported: "+c.Red.String(reason), caller.Agent.Name)
		if err != nil || ok {
			moved = t.agentName(task.OwnerAgentID)
			return err
		}
		if _, _, err := t.postMessage(&model.Message{TaskID: task.ID, Sender: caller.Agent.Name, Recipient: model.HumanName,
			Type: model.MsgMessage, Body: "BLOCKED: " + reason, IdempotencyKey: ids.Hash(caller.TurnID, "blocked", reason)}); err != nil {
			return err
		}
		return t.Transition(task, model.TaskBlocked, "reported by "+caller.Agent.Name+": "+firstLine(reason, 200), caller.Agent.Name)
	})
	if err != nil {
		return tools.Errorf("%v", err)
	}
	if moved != "" {
		return tools.OK("The task moves to %s, a large worker, who continues from your work. End your turn.", moved)
	}
	return tools.OK("task marked blocked; the human has been notified. End your turn.")
}

// Native tool classes for CLI backends.
var (
	readTools  = map[string]bool{"Read": true, "Glob": true, "Grep": true, "LS": true, "NotebookRead": true}
	writeTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}
	shellTools = map[string]bool{"Bash": true, "PowerShell": true, "BashOutput": true, "KillShell": true, "KillBash": true}
	freeTools  = map[string]bool{"TodoWrite": true, "ExitPlanMode": true, "Task": true, "Agent": true, "ToolSearch": true}
	webTools   = map[string]bool{"WebFetch": true, "WebSearch": true}
)

// NativeDecision is the policy verdict for a backend-native tool request.
type NativeDecision struct {
	Allow  bool
	Reason string
}

// DecideNative applies crew policy to a native tool request from a CLI
// backend (Claude Code permission prompts, Codex and Gemini approvals).
// paths are the filesystem paths the action touches.
func (c *Coordinator) DecideNative(ctx context.Context, caller Caller, tool string, paths []string, detail string, raw json.RawMessage) NativeDecision {
	inside := func() (bool, string) {
		for _, p := range paths {
			if p == "" {
				continue
			}
			abs := p
			if !filepath.IsAbs(abs) {
				abs = filepath.Join(caller.Workdir, p)
			}
			if !workspace.Within(caller.Workdir, abs) {
				return false, p
			}
			if strings.Contains(filepath.ToSlash(abs), "/.git/") {
				return false, p
			}
		}
		return true, ""
	}
	deny := func(reason string) NativeDecision {
		c.deny(caller, tool, raw, reason)
		return NativeDecision{Allow: false, Reason: reason}
	}
	switch {
	case strings.HasPrefix(tool, "mcp__crew__"):
		return NativeDecision{Allow: true}
	case readTools[tool]:
		if ok, p := inside(); !ok {
			return deny(fmt.Sprintf("%s outside the workspace (%s) is not permitted", tool, p))
		}
		return NativeDecision{Allow: true}
	case writeTools[tool]:
		if !tools.Allowed(caller.Agent.Permissions, tools.CapWrite) || !caller.Writable {
			return deny(fmt.Sprintf("%s is not permitted: this turn has read-only access", tool))
		}
		if ok, p := inside(); !ok {
			return deny(fmt.Sprintf("writing %s outside the run workspace is not permitted", p))
		}
		return NativeDecision{Allow: true}
	case shellTools[tool]:
		return deny("the native shell is disabled; use the mcp__crew__run_command tool, which runs in the configured execution environment")
	case freeTools[tool]:
		return NativeDecision{Allow: true}
	case webTools[tool]:
		if c.Cfg.DataPolicy == "local_only" {
			return deny("network access is forbidden by data policy local_only")
		}
	}
	// Anything else needs a human decision bound to the exact request.
	ok, note := c.RequestToolApproval(ctx, caller, fmt.Sprintf("%s wants to use %s", caller.Agent.Name, tool), detail, raw)
	if !ok {
		reason := "the human declined"
		if note != "" {
			reason += ": " + note
		}
		return NativeDecision{Allow: false, Reason: reason}
	}
	return NativeDecision{Allow: true}
}

// permissionPrompt implements Claude Code's --permission-prompt-tool
// contract: it returns {"behavior":"allow","updatedInput":...} or
// {"behavior":"deny","message":...} as text.
func (c *Coordinator) permissionPrompt(ctx context.Context, caller Caller, raw json.RawMessage) tools.Result {
	var req struct {
		ToolName string          `json:"tool_name"`
		Input    json.RawMessage `json:"input"`
	}
	_ = json.Unmarshal(raw, &req)
	var in map[string]any
	_ = json.Unmarshal(req.Input, &in)
	var paths []string
	for _, k := range []string{"file_path", "path", "notebook_path"} {
		if s, ok := in[k].(string); ok {
			paths = append(paths, s)
		}
	}
	detail := string(req.Input)
	if len(detail) > 500 {
		detail = detail[:500] + "…"
	}
	d := c.DecideNative(ctx, caller, req.ToolName, paths, detail, req.Input)
	var resp map[string]any
	if d.Allow {
		input := req.Input
		if len(input) == 0 {
			input = json.RawMessage("{}")
		}
		resp = map[string]any{"behavior": "allow", "updatedInput": input}
	} else {
		resp = map[string]any{"behavior": "deny", "message": d.Reason}
	}
	b, _ := json.Marshal(resp)
	return tools.Result{Text: string(b)}
}

// Antigravity (agy) native tool names grouped by the crew policy class that
// governs them. Names follow the Antigravity hooks documentation plus the
// aliases observed in its tool list.
var (
	agyRead  = map[string]bool{"read_file": true, "view_file": true, "list_dir": true, "list_directory": true, "grep_search": true, "find_by_name": true, "codebase_search": true, "view_code_item": true, "view_file_outline": true, "list_resources": true, "read_resource": true}
	agyWrite = map[string]bool{"write_file": true, "write_to_file": true, "edit_file": true, "replace_file_content": true, "multi_replace_file_content": true, "delete_file": true}
	agyShell = map[string]bool{"run_command": true, "send_command_input": true, "command_status": true, "read_terminal": true}
	agyWeb   = map[string]bool{"search_web": true, "read_url": true, "read_url_content": true, "view_web_document": true, "view_content_chunk": true, "browser_subagent": true}
	agyFree  = map[string]bool{"manage_task": true, "invoke_subagent": true, "define_subagent": true, "manage_subagents": true, "send_message": true, "ask_permission": true}
)

// ForeignPaths extracts file paths from a native tool's arguments.
func ForeignPaths(args json.RawMessage) []string {
	var m map[string]any
	if json.Unmarshal(args, &m) != nil {
		return nil
	}
	var out []string
	var walk func(k string, v any)
	walk = func(k string, v any) {
		switch x := v.(type) {
		case string:
			lk := strings.ToLower(k)
			if strings.Contains(lk, "path") || strings.Contains(lk, "file") || strings.Contains(lk, "uri") || strings.Contains(lk, "dir") || lk == "target" {
				p := strings.TrimPrefix(x, "file:///")
				p = strings.TrimPrefix(p, "file://")
				if p != "" && !strings.HasPrefix(p, "http") {
					out = append(out, p)
				}
			}
		case []any:
			for _, e := range x {
				walk(k, e)
			}
		case map[string]any:
			for kk, vv := range x {
				walk(kk, vv)
			}
		}
	}
	for k, v := range m {
		walk(k, v)
	}
	return out
}

// DecideAntigravity applies crew policy to an agy PreToolUse hook request by
// mapping the agy tool to the matching crew policy class.
func (c *Coordinator) DecideAntigravity(ctx context.Context, caller Caller, tool string, args json.RawMessage) NativeDecision {
	detail := string(args)
	if len(detail) > 500 {
		detail = detail[:500] + "…"
	}
	paths := ForeignPaths(args)
	lt := strings.ToLower(tool)
	switch {
	case lt == "call_mcp_tool" || strings.HasPrefix(lt, "mcp_") || strings.HasPrefix(lt, "mcp__"):
		var m map[string]any
		_ = json.Unmarshal(args, &m)
		for k, v := range m {
			if s, ok := v.(string); ok && strings.Contains(strings.ToLower(k), "server") && s == "crew" {
				return NativeDecision{Allow: true}
			}
		}
		if strings.HasPrefix(lt, "mcp_crew_") || strings.HasPrefix(lt, "mcp__crew__") {
			return NativeDecision{Allow: true}
		}
		return c.DecideNative(ctx, caller, "mcp:"+tool, nil, detail, args)
	case agyRead[lt]:
		// agy reads the tool schemas it cached for the crew MCP server before
		// calling those tools; allow that one directory and nothing else.
		if len(paths) > 0 && allWithin(agySchemaCache(), paths) {
			return NativeDecision{Allow: true}
		}
		return c.DecideNative(ctx, caller, "Read", paths, detail, args)
	case agyWrite[lt]:
		return c.DecideNative(ctx, caller, "Edit", paths, detail, args)
	case agyShell[lt]:
		return c.DecideNative(ctx, caller, "Bash", nil, detail, args)
	case agyWeb[lt]:
		return c.DecideNative(ctx, caller, "WebFetch", nil, detail, args)
	case agyFree[lt]:
		return NativeDecision{Allow: true}
	case lt == "ask_question":
		return c.deny2(caller, tool, args, "ask the human with the mcp crew ask tool so the question is recorded and routed")
	case lt == "schedule":
		return c.deny2(caller, tool, args, "scheduling background work outside the run is not permitted")
	}
	return c.DecideNative(ctx, caller, tool, paths, detail, args)
}

func (c *Coordinator) deny2(caller Caller, tool string, args json.RawMessage, reason string) NativeDecision {
	c.deny(caller, tool, args, reason)
	return NativeDecision{Allow: false, Reason: reason}
}

// agySchemaCache is where agy caches the crew MCP server's tool schemas.
func agySchemaCache() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "mcp", "crew")
}

func allWithin(root string, paths []string) bool {
	if root == "" {
		return false
	}
	for _, p := range paths {
		if !filepath.IsAbs(p) || !workspace.Within(root, p) {
			return false
		}
	}
	return true
}
