// Package mock is a deterministic backend that drives the full crew
// protocol through the same coordinator handlers as real backends. It is
// used for demos, CI and end-to-end tests without credentials.
package mock

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
	"crew/internal/model"
)

func init() { adapter.Register(&Mock{}) }

// Mock implements adapter.Adapter.
type Mock struct{}

func (m *Mock) Name() string { return config.BackendMock }

func (m *Mock) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{SessionResume: true, Usage: true, Streaming: true, ToolInterface: "in-process", Location: "local"}
}

func (m *Mock) Probe(ctx context.Context, a config.Agent, online bool) adapter.Probe {
	return adapter.Probe{Backend: m.Name(), OK: true, Version: "builtin", Auth: "not required", Location: "local", Verified: true,
		Detail: "deterministic scripted agent (script: " + scriptName(a) + ")"}
}

func scriptName(a config.Agent) string {
	if a.Script == "" {
		return "default"
	}
	return a.Script
}

var (
	reQuestion   = regexp.MustCompile(`QUESTION (q-[a-z0-9]+) from`)
	reGoal       = regexp.MustCompile(`(?s)## Goal\n(.*?)\n\n`)
	reHumanSaid  = regexp.MustCompile(`MESSAGE from human \(task [^)]*\): (.*)`)
	reRevision   = regexp.MustCompile(`Changes were requested on revision (\d+)`)
	reReply      = regexp.MustCompile(`REPLY to q-[a-z0-9]+ from [^:]+: (.*)`)
	reCommitLine = regexp.MustCompile(`^\w+ \d{4}-\d{2}-\d{2} `)
	reCIFix      = regexp.MustCompile(`CI failed on the published pull request \S+ at commit \S+ \(attempt (\d+)\)`)
	rePart       = regexp.MustCompile(`Part (\d+) of (\d+) of the approved plan: ([^\n]*)`)
	reFollowup   = regexp.MustCompile(`Follow-up from \S+'s check of the combined work: ([^\n]*)`)
)

// limitedOnce records the runs whose agent already hit its scripted usage
// limit, so the limit-once scripts refuse only their first owner turn.
var limitedOnce sync.Map

type turn struct {
	ctx context.Context
	req adapter.TurnRequest
	h   adapter.Host
	out []string
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func (t *turn) say(format string, args ...any) {
	s := fmt.Sprintf(format, args...)
	t.out = append(t.out, s)
	t.h.Emit(adapter.Event{Kind: adapter.EvText, Text: s})
}

func (t *turn) call(name string, args map[string]any) (string, bool) {
	raw, _ := json.Marshal(args)
	t.h.Emit(adapter.Event{Kind: adapter.EvToolCall, Tool: &model.TurnToolPayload{Name: name, Input: string(raw)}})
	res := t.h.CallTool(t.ctx, name, raw)
	status := "ok"
	if res.IsError {
		status = "error"
	}
	t.h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: name, Output: adapter.Truncate(res.Text, 2000), Status: status}})
	return res.Text, !res.IsError
}

// RunTurn plays the role's script.
func (m *Mock) RunTurn(ctx context.Context, req adapter.TurnRequest) (adapter.TurnResult, error) {
	t := &turn{ctx: ctx, req: req, h: req.Host}
	script := scriptName(req.Agent)
	session := req.NativeSession
	if session == "" {
		session = "mock-" + req.AgentName
	}
	res := adapter.TurnResult{NativeSession: session, InputTokens: int64(len(req.Prompt) / 4), OutputTokens: 50}
	if script == "fail-auth" {
		return res, adapter.Fail("auth", "mock backend: credentials rejected (401 unauthorized)")
	}
	// The limit scripts refuse the first owner turn for a usage limit that
	// resets in two seconds or an hour, as Claude Code reports it, or that
	// gives no reset time.
	if strings.HasPrefix(script, "limit-") && req.Purpose == "owner" {
		if _, done := limitedOnce.LoadOrStore(req.RunID+"/"+req.AgentName, true); !done {
			switch script {
			case "limit-once":
				return res, adapter.FailLimit(time.Now().Add(2*time.Second), "mock backend: You've hit your limit · resets soon")
			case "limit-long-once":
				return res, adapter.FailLimit(time.Now().Add(time.Hour), "mock backend: You've hit your limit · resets later")
			case "limit-unknown-once":
				return res, adapter.Fail("quota", "mock backend: 429 Too Many Requests")
			}
		}
	}
	if script == "lose-session" && req.NativeSession != "" {
		// Like Claude Code resuming from a directory that moved.
		msg := "No conversation found with session ID: " + req.NativeSession
		return adapter.TurnResult{}, adapter.Fail(adapter.Classify(msg), "mock backend: %s", msg)
	}
	if strings.Contains(req.Prompt, "## Recap") {
		t.say("Picking up from the recap of my earlier conversation.")
	}
	if script == "slow" {
		t.say("working slowly…")
		if req.Writable {
			t.call("run_command", map[string]any{"command": "sleep 30", "timeout_seconds": 120})
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(30 * time.Second):
		}
	}
	if script == "fail-inbox" && req.Purpose == "inbox" {
		return res, adapter.Fail("error", "mock backend: the decision turn failed")
	}
	if req.Role == config.RoleResearcher {
		// The researcher answers each research request with findings.
		for _, mm := range reQuestion.FindAllStringSubmatch(req.Prompt, -1) {
			t.call("list_files", map[string]any{"max": 20})
			if out, ok := t.call("submit_findings", map[string]any{"question_id": mm[1],
				"summary":  "The repository is small; the change can go in a new file at the root.",
				"findings": "## What I checked\n\n- The files at the repository root.\n\n## Conclusion\n\nNothing constrains the change; a new file at the root is safe.\n"}); !ok {
				t.say("Findings not accepted: %s", out)
			}
		}
		t.say("Answered the research requests.")
		res.FinalText = strings.Join(t.out, "\n")
		return res, ctx.Err()
	}
	goal := "the requested change"
	if g := reGoal.FindStringSubmatch(req.Prompt); g != nil {
		goal = strings.TrimSpace(g[1])
	}
	delegated := strings.Contains(req.Prompt, "## Decisions delegated")
	// Answer questions in the inbox first.
	for _, mm := range reQuestion.FindAllStringSubmatch(req.Prompt, -1) {
		switch {
		case script == "silent":
			// Ends its turn without deciding.
		case script == "escalate" && delegated:
			t.call("escalate", map[string]any{"question_id": mm[1], "reason": "this needs a human: it involves spending that the brief does not cover"})
		case delegated:
			t.call("reply", map[string]any{"question_id": mm[1], "text": fmt.Sprintf("Decision by %s for %q: use the heading \"Delegated heading\", which fits the goal and needs no spending.", req.AgentName, firstLine(goal))})
		default:
			t.call("reply", map[string]any{"question_id": mm[1], "text": fmt.Sprintf("%s here: proceed with the simplest approach that satisfies the acceptance criteria.", req.AgentName)})
		}
	}
	if req.Purpose == "inbox" && strings.Contains(req.Prompt, "Purpose: answer the human in your session.") {
		// A session: answer the human's latest message. "build" asks for
		// work, which the supervisor plans; "pull request" publishes.
		said := ""
		if all := reHumanSaid.FindAllStringSubmatch(req.Prompt, -1); len(all) > 0 {
			said = strings.TrimSpace(all[len(all)-1][1])
		}
		low := strings.ToLower(said)
		reply := fmt.Sprintf("%s here. You said: %q. I can answer questions or plan work for the team.", req.AgentName, said)
		switch {
		case strings.Contains(low, "pull request"):
			out, ok := t.call("open_pull_request", map[string]any{})
			reply = "Pull request: " + out
			if !ok {
				reply = "I could not publish: " + out
			}
		case strings.Contains(low, "build"):
			if out, ok := t.call("submit_plan", map[string]any{
				"request":             said,
				"summary":             "Record the request in CREW_MOCK.md and verify it.",
				"plan":                fmt.Sprintf("1. Create or update CREW_MOCK.md describing: %s\n2. Verify the file with a check.\n3. Submit for review.", said),
				"acceptance_criteria": []string{"CREW_MOCK.md exists at the repository root", "CREW_MOCK.md describes the request"},
			}); ok {
				reply = "I've planned it and sent it to the workers; I'll tell you when it is done."
			} else {
				reply = "I could not start that: " + out
			}
		}
		res.FinalText = reply
		return res, ctx.Err()
	}
	if req.Purpose == "inbox" {
		t.say("Processed my inbox.")
		res.FinalText = strings.Join(t.out, "\n")
		return res, ctx.Err()
	}
	switch req.Role {
	case config.RoleSupervisor, config.RolePlanner:
		if strings.Contains(req.Prompt, "] Check: ") {
			// A check of the combined work: the followup script sends one
			// follow-up part the first time, then accepts.
			if script == "followup" && !strings.Contains(req.Prompt, "(follow-up)") {
				if out, ok := t.call("request_followup", map[string]any{"summary": "The change has no follow-up note yet.",
					"parts": []map[string]any{{"title": "Add FOLLOWUP.md", "description": "Create FOLLOWUP.md noting what the check found.", "size": "small"}}}); ok {
					t.say("Follow-up sent.")
				} else {
					t.say("Follow-up not sent: %s", out)
				}
				break
			}
			if out, ok := t.call("accept_work", map[string]any{"summary": "Read the combined change; every part is there and they fit together."}); ok {
				t.say("Work accepted.")
			} else {
				t.say("Not accepted: %s", out)
			}
			break
		}
		if script == "brief" {
			t.say("Reading recent repository changes for the brief.")
			t.call("list_files", map[string]any{"max": 50})
			change := "no history was supplied"
			if i := strings.Index(req.Prompt, "## Recent repository history"); i >= 0 {
				lines := strings.Split(req.Prompt[i:], "\n")
				if len(lines) > 1 && reCommitLine.MatchString(lines[1]) {
					change = lines[1]
					// The paths the newest commit changed follow its line.
					var files []string
					for _, l := range lines[2:] {
						l = strings.TrimSpace(l)
						if strings.HasPrefix(l, "## ") || reCommitLine.MatchString(l) {
							break
						}
						if l != "" {
							files = append(files, l)
						}
					}
					if len(files) > 0 {
						change += " (changed: " + strings.Join(files, ", ") + ")"
					}
				}
			}
			brief := fmt.Sprintf("# Launch brief\n\nRequest: %s\n\nMost recent change: %s\n\n## Audience\nMaintainers and users who follow this repository.\n\n## Message\nThe latest changes make the project easier to use and maintain.\n\n## Draft copy\n\"New in this release: recent improvements, summarised for you.\"\n", goal, change)
			if out, ok := t.call("submit_answer", map[string]any{"summary": "Launch brief with audience, message and draft copy.", "answer": brief}); ok {
				t.say("Brief submitted.")
			} else {
				t.say("Brief not accepted: %s", out)
			}
			break
		}
		if script == "answer" {
			t.say("Reading the repository to answer the question.")
			t.call("list_files", map[string]any{"max": 50})
			answer := fmt.Sprintf("# Answer\n\nQuestion: %s\n\n1. The repository has a README.\n2. Nothing needs to change.\n", goal)
			if out, ok := t.call("submit_answer", map[string]any{"summary": "Answered the question directly; no files change.", "answer": answer}); ok {
				t.say("Answer submitted.")
			} else {
				t.say("Answer not accepted: %s", out)
			}
			break
		}
		if script == "research" && !strings.Contains(req.Prompt, "REPLY to ") {
			// Research first; the plan comes when the findings arrive.
			if out, ok := t.call("request_research", map[string]any{"topic": "Where the change belongs",
				"question": "Which files at the repository root bear on the change, and where should a new file go?"}); ok {
				t.say("Waiting for the researcher's findings.")
			} else {
				t.say("Research not requested: %s", out)
			}
			break
		}
		t.say("Reviewing the repository layout before planning.")
		t.call("list_files", map[string]any{"max": 50})
		if script == "parts" || script == "parts-conflict" || script == "sized" {
			// Two parts for two workers; parts-conflict has both edit
			// SHARED.md, so the part merged second conflicts; sized asks for
			// a large worker for the first part and a small one for the second.
			second := map[string]any{"title": "Write PART_2.md", "description": "Create PART_2.md describing the second half of the goal."}
			first := map[string]any{"title": "Write PART_1.md", "description": "Create PART_1.md describing the first half of the goal."}
			if script == "sized" {
				first["size"], second["size"] = "large", "small"
			}
			if script == "parts-conflict" {
				first = map[string]any{"title": "Write the shared file (one side)", "description": "Create SHARED.md with this part's text."}
				second = map[string]any{"title": "Write the shared file (other side)", "description": "Create SHARED.md with this part's text."}
			}
			if out, ok := t.call("submit_plan", map[string]any{
				"summary":             "Split the change into two parts built at the same time.",
				"plan":                fmt.Sprintf("Build %s in two parts.", goal),
				"acceptance_criteria": []string{"each part's file exists", "a check passes on each candidate"},
				"parts":               []map[string]any{first, second},
			}); ok {
				t.say("Plan with two parts submitted.")
			} else {
				t.say("Plan not accepted: %s", out)
			}
			break
		}
		_, ok := t.call("submit_plan", map[string]any{
			"summary": "Record the requested change in CREW_MOCK.md and verify it.",
			"plan":    fmt.Sprintf("1. Create or update CREW_MOCK.md describing: %s\n2. Verify the file is tracked with a check.\n3. Submit for review.", goal),
			"acceptance_criteria": []string{
				"CREW_MOCK.md exists at the repository root",
				"CREW_MOCK.md describes the goal",
				"a check passes on the candidate revision",
			},
		})
		if ok {
			t.say("Plan submitted.")
		}
	case config.RoleWorker, config.RoleDeveloper:
		answer := ""
		if r := reReply.FindStringSubmatch(req.Prompt); r != nil {
			answer = strings.TrimSpace(r[1])
		} else if script == "ask-human" {
			// Recall an earlier answer from the durable inbox.
			if inbox, ok := t.call("get_inbox", map[string]any{"cursor": 0}); ok {
				if r := reReply.FindStringSubmatch(inbox); r != nil {
					answer = strings.TrimSpace(r[1])
				}
			}
			if answer == "" {
				t.call("ask", map[string]any{"to": "human", "question": "Which heading should CREW_MOCK.md use?"})
				t.say("Waiting for the human's answer before writing the file.")
				break
			}
		}
		if script == "report" {
			report := fmt.Sprintf("# Findings\n\nGoal: %s\n\n1. The repository has a README.\n2. Nothing needs to change.\n", goal)
			if _, ok := t.call("submit_report", map[string]any{"summary": "Answered the question; no files change.", "report": report}); ok {
				t.say("Submitted the report for review.")
			}
			break
		}
		rev := 0
		if r := reRevision.FindStringSubmatch(req.Prompt); r != nil {
			fmt.Sscanf(r[1], "%d", &rev)
		}
		if f := reFollowup.FindStringSubmatch(req.Prompt); f != nil {
			t.call("write_file", map[string]any{"path": "FOLLOWUP.md", "content": fmt.Sprintf("# Follow-up\n\n%s\n", f[1])})
			t.call("run_check", map[string]any{"command": "git status --short"})
			if out, ok := t.call("submit_for_review", map[string]any{"summary": "Added FOLLOWUP.md."}); ok {
				t.say("Submitted the follow-up for review.")
			} else {
				t.say("Not submitted: %s", out)
			}
			break
		}
		if script == "stuck" && req.Purpose != "inbox" {
			// A small worker that cannot do its part.
			if out, ok := t.call("report_blocked", map[string]any{"reason": "this part is beyond me"}); ok {
				t.say("Reported a blocker: %s", out)
			}
			break
		}
		if p := rePart.FindStringSubmatch(req.Prompt); p != nil {
			// A part of a split plan, built in this developer's own copy.
			file, content := "PART_"+p[1]+".md", fmt.Sprintf("# Part %s\n\n%s\n\nRevision: %d\n", p[1], p[3], rev+1)
			if strings.Contains(p[3], "shared file") {
				file = "SHARED.md"
				content = fmt.Sprintf("# Shared\n\nWritten by part %s.\n", p[1])
				if strings.Contains(req.Prompt, "conflict markers") {
					content = "# Shared\n\nBoth parts, resolved.\n"
				}
			}
			t.call("write_file", map[string]any{"path": file, "content": content})
			t.call("run_check", map[string]any{"command": "git status --short"})
			if out, ok := t.call("submit_for_review", map[string]any{"summary": "Built my part."}); ok {
				t.say("Submitted part %s for review.", p[1])
			} else {
				t.say("Not submitted: %s", out)
			}
			break
		}
		heading := "# Crew change"
		if answer != "" {
			heading = "# " + answer
		}
		content := fmt.Sprintf("%s\n\nGoal: %s\n\nRevision: %d\n", heading, goal, rev+1)
		if m := reCIFix.FindStringSubmatch(req.Prompt); m != nil {
			content += fmt.Sprintf("\nCI fix for attempt %s.\n", m[1])
		}
		t.call("write_file", map[string]any{"path": "CREW_MOCK.md", "content": content})
		if script == "release" {
			t.call("write_file", map[string]any{"path": "RELEASE_NOTES.md", "content": fmt.Sprintf("# Release notes\n\n- %s\n", goal)})
		}
		t.call("run_check", map[string]any{"command": "git status --short"})
		if _, ok := t.call("submit_for_review", map[string]any{"summary": "Added CREW_MOCK.md with the goal; criteria 1-3 satisfied."}); ok {
			t.say("Submitted revision %d for review.", rev+1)
		}
	case "reviewer":
		// A report changes no files, so the reviewer reads it instead of
		// running checks.
		if !strings.Contains(req.Prompt, "### Report (revision") && !strings.Contains(req.Prompt, "### Answer\n") {
			t.call("run_check", map[string]any{"command": "git show --stat --oneline HEAD"})
		}
		verdict := "approve"
		var findings []map[string]any
		if script == "changes-once" && !strings.Contains(req.Prompt, "changes_requested on") {
			verdict = "changes_requested"
			findings = []map[string]any{{"severity": "minor", "file": "CREW_MOCK.md", "line": 1, "text": "Mention the revision in the heading area."}}
		}
		args := map[string]any{"verdict": verdict, "summary": "Checked the candidate against the acceptance criteria."}
		if findings != nil {
			args["findings"] = findings
		}
		if out, ok := t.call("submit_review", args); ok {
			t.say("Review submitted: %s.", verdict)
		} else {
			t.say("Review not accepted: %s", out)
		}
	}
	res.FinalText = strings.Join(t.out, "\n")
	return res, ctx.Err()
}
