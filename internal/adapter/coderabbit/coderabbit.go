// Package coderabbit runs the CodeRabbit CLI as a reviewer agent.
//
// CodeRabbit is not a conversational model. On a review turn the adapter
// runs one `coderabbit review --agent` of the candidate commit against the
// run's base commit, in the reviewer's isolated checkout, and submits the
// findings through submit_review: findings at or above the gate severity
// (options.gate, default major) request changes. The CLI keeps its own login
// (`coderabbit auth login`); crew never handles the key.
package coderabbit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"crew/internal/adapter"
	"crew/internal/adapter/cliutil"
	"crew/internal/config"
	"crew/internal/execm"
	"crew/internal/model"
	"crew/internal/workspace"
)

func init() { adapter.Register(&CodeRabbit{}) }

// CodeRabbit implements adapter.Adapter.
type CodeRabbit struct{}

func (c *CodeRabbit) Name() string { return config.BackendCodeRabbit }

func (c *CodeRabbit) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{Streaming: true, ToolInterface: "in-process", Location: "cloud"}
}

// Bin is the CodeRabbit CLI. CREW_CODERABBIT overrides it.
func Bin() string {
	if v := os.Getenv("CREW_CODERABBIT"); v != "" {
		return v
	}
	return "coderabbit"
}

const installHint = "install the CodeRabbit CLI: https://docs.coderabbit.ai/cli (Windows: irm https://cli.coderabbit.ai/install.ps1 | iex)"

func (c *CodeRabbit) Probe(ctx context.Context, a config.Agent, online bool) adapter.Probe {
	p := adapter.Probe{Backend: c.Name(), Location: "cloud", Detail: "automated reviewer; the candidate's changes are sent to CodeRabbit"}
	v, _, err := cliutil.Version(ctx, Bin())
	if err != nil {
		p.Problems = append(p.Problems, "coderabbit is not installed or not on PATH: "+installHint)
		return p
	}
	p.Version = v
	p.Auth = "unknown"
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(sctx, Bin(), "auth", "status", "--agent")
	execm.Background(cmd)
	out, _ := cmd.CombinedOutput()
	switch authenticated(out) {
	case "yes":
		p.Auth = "logged in"
		p.OK = true
	case "no":
		p.Auth = "not logged in"
		p.Problems = append(p.Problems, "CodeRabbit is not logged in: run `coderabbit auth login`")
	default:
		p.OK = true
		p.Warnings = append(p.Warnings, "could not read `coderabbit auth status`; if reviews fail, run `coderabbit auth login`")
	}
	return p
}

// authenticated reads `coderabbit auth status --agent` output: "yes", "no"
// or "" when it cannot tell.
func authenticated(out []byte) string {
	for _, line := range bytes.Split(out, []byte("\n")) {
		var v struct {
			Authenticated *bool  `json:"authenticated"`
			Credential    string `json:"reviewCredentialStatus"`
		}
		if json.Unmarshal(bytes.TrimSpace(line), &v) != nil {
			continue
		}
		if v.Credential == "reauthentication_required" {
			return "no"
		}
		if v.Authenticated != nil {
			if *v.Authenticated {
				return "yes"
			}
			return "no"
		}
	}
	return ""
}

var (
	reQuestion  = regexp.MustCompile(`QUESTION (q-[a-z0-9]+) from`)
	reReviewSec = regexp.MustCompile(`## Task #\d+ \[review\]`)
)

// severityRank orders CodeRabbit's severities.
var severityRank = map[string]int{"info": 0, "trivial": 1, "minor": 2, "major": 3, "critical": 4}

// event is one line of `coderabbit review --agent` output.
type event struct {
	Type                string          `json:"type"`
	Severity            string          `json:"severity"`
	FileName            string          `json:"fileName"`
	StartLine           int             `json:"startLine"`
	EndLine             int             `json:"endLine"`
	Title               string          `json:"title"`
	Comment             string          `json:"comment"`
	CodegenInstructions string          `json:"codegenInstructions"`
	Suggestions         json.RawMessage `json:"suggestions"`
	Status              string          `json:"status"`
	Message             string          `json:"message"`
	Outcome             string          `json:"outcome"`
	ErrorType           string          `json:"errorType"`
	ExpectedDuration    any             `json:"expectedDuration"`
	Unreviewed          int             `json:"unreviewedFileCount"`
}

// review is the result of one CodeRabbit run.
type review struct {
	Findings []event `json:"findings"`
	Complete *event  `json:"complete,omitempty"`
	Errors   []string
}

type turn struct {
	ctx context.Context
	req adapter.TurnRequest
	h   adapter.Host
	out []string
}

func (t *turn) say(format string, args ...any) {
	s := fmt.Sprintf(format, args...)
	t.out = append(t.out, s)
	t.h.Emit(adapter.Event{Kind: adapter.EvText, Text: s})
}

func (t *turn) call(name string, args map[string]any) (string, bool) {
	raw, _ := json.Marshal(args)
	t.h.Emit(adapter.Event{Kind: adapter.EvToolCall, Tool: &model.TurnToolPayload{Name: name, Input: adapter.Truncate(string(raw), 4000)}})
	res := t.h.CallTool(t.ctx, name, raw)
	status := "ok"
	if res.IsError {
		status = "error"
	}
	t.h.Emit(adapter.Event{Kind: adapter.EvToolDone, Tool: &model.TurnToolPayload{Name: name, Output: adapter.Truncate(res.Text, 2000), Status: status}})
	return res.Text, !res.IsError
}

// RunTurn reviews the candidate, or answers that CodeRabbit cannot talk.
func (c *CodeRabbit) RunTurn(ctx context.Context, req adapter.TurnRequest) (adapter.TurnResult, error) {
	t := &turn{ctx: ctx, req: req, h: req.Host}
	res := adapter.TurnResult{NativeSession: "coderabbit-" + req.AgentName}
	for _, m := range reQuestion.FindAllStringSubmatch(req.Prompt, -1) {
		t.call("reply", map[string]any{"question_id": m[1], "text": "I am CodeRabbit, an automated code reviewer, so I cannot answer questions. My findings are in my review."})
	}
	if req.Purpose == "inbox" || !reReviewSec.MatchString(req.Prompt) {
		t.say("CodeRabbit only reviews candidate revisions; nothing to do in this turn.")
		res.FinalText = strings.Join(t.out, "\n")
		return res, ctx.Err()
	}
	if strings.Contains(req.Prompt, "### Report (revision") {
		t.call("submit_review", map[string]any{"verdict": "approve",
			"summary": "CodeRabbit reviews code changes. This candidate is a written report that changes no files, so there is nothing for it to review."})
		res.FinalText = strings.Join(t.out, "\n")
		return res, ctx.Err()
	}
	head, err := workspace.Git(ctx, req.Workdir, "rev-parse", "HEAD")
	if err != nil {
		return res, adapter.Fail("error", "cannot read the candidate commit: %v", err)
	}
	if req.Base == "" {
		return res, adapter.Fail("incompatible", "the turn has no base commit to compare against")
	}
	r, err := c.reviewCached(t, head)
	if err != nil {
		return res, err
	}
	t.submit(r, head)
	res.FinalText = strings.Join(t.out, "\n")
	return res, ctx.Err()
}

// reviewCached runs a review once per candidate: a retried turn reuses the
// result instead of waiting for CodeRabbit again.
func (c *CodeRabbit) reviewCached(t *turn, head string) (*review, error) {
	cache := ""
	if t.req.ScratchDir != "" {
		cache = filepath.Join(t.req.ScratchDir, fmt.Sprintf("coderabbit-%s-%s.json", t.req.AgentName, head[:12]))
		if b, err := os.ReadFile(cache); err == nil {
			var r review
			if json.Unmarshal(b, &r) == nil && r.Complete != nil {
				t.say("Reusing CodeRabbit's review of %s.", head[:10])
				return &r, nil
			}
		}
	}
	r, err := c.run(t, head, false)
	if err != nil {
		return nil, err
	}
	if cache != "" {
		if b, err := json.Marshal(r); err == nil {
			_ = os.MkdirAll(filepath.Dir(cache), 0o700)
			_ = os.WriteFile(cache, b, 0o600)
		}
	}
	return r, nil
}

// run executes one CodeRabbit review in the reviewer's checkout. If the CLI
// refuses the detached checkout, it retries once on a temporary branch.
func (c *CodeRabbit) run(t *turn, head string, onBranch bool) (*review, error) {
	req := t.req
	args := []string{"review", "--agent", "--committed", "--base-commit", req.Base}
	args = append(args, configFiles(req.Agent.Options)...)
	t.say("CodeRabbit is reviewing %s against %s. This usually takes several minutes.", head[:10], short(req.Base))
	r := &review{}
	var raw []string
	stderr, err := cliutil.Run(t.ctx, cliutil.Proc{
		Name: Bin(), Args: args, Dir: req.Workdir, Env: t.h.AgentEnv(), OnPID: t.h.SetPID,
		OnLine: func(line []byte) {
			var e event
			if json.Unmarshal(line, &e) != nil {
				raw = append(raw, string(line))
				return
			}
			switch e.Type {
			case "finding":
				r.Findings = append(r.Findings, e)
			case "complete":
				ev := e
				r.Complete = &ev
			case "error":
				r.Errors = append(r.Errors, t.h.Redact(string(line)))
			case "review_context":
				if e.ExpectedDuration != nil {
					t.h.Emit(adapter.Event{Kind: adapter.EvStatus, Text: fmt.Sprintf("CodeRabbit expects the review to take %v", e.ExpectedDuration)})
				}
			case "status":
				if e.Status != "" {
					t.h.Emit(adapter.Event{Kind: adapter.EvStatus, Text: "CodeRabbit: " + strings.ReplaceAll(e.Status, "_", " ")})
				}
			}
		},
	})
	if t.ctx.Err() != nil {
		return nil, t.ctx.Err()
	}
	problem := strings.TrimSpace(strings.Join(append(append([]string{}, r.Errors...), stderr), "\n"))
	if problem == "" && len(raw) > 0 {
		problem = strings.Join(raw, "\n")
	}
	if (err != nil || r.Complete == nil || len(r.Errors) > 0) && !onBranch && detachedProblem(problem) {
		return c.onTempBranch(t, head)
	}
	if len(r.Errors) > 0 || r.Complete == nil || r.Complete.Outcome == "failed" || err != nil {
		if problem == "" && err != nil {
			problem = err.Error()
		}
		if problem == "" {
			problem = "the review ended without a result"
		}
		kind := adapter.Classify(problem)
		if strings.Contains(problem, `"auth"`) || strings.Contains(problem, "environment_unsupported") {
			kind = "auth"
		}
		if kind == "auth" {
			problem += " (run `coderabbit auth login`)"
		}
		return nil, adapter.Fail(kind, "coderabbit review failed: %s", firstLine(t.h.Redact(problem), 600))
	}
	if r.Complete.Status == "review_skipped" && len(r.Findings) == 0 {
		msg := r.Complete.Message
		if msg == "" {
			msg = "review skipped"
		}
		// The candidate always differs from the base, so a skip means the
		// comparison went wrong; never approve on it.
		return nil, adapter.Fail("incompatible", "coderabbit skipped the review (%s); check that the CLI supports --committed --base-commit", msg)
	}
	return r, nil
}

func detachedProblem(s string) bool {
	l := strings.ToLower(s)
	return strings.Contains(l, "detached") || strings.Contains(l, "not on a branch") || strings.Contains(l, "current branch")
}

// onTempBranch reruns the review with the checkout on a temporary branch,
// then removes the branch.
func (c *CodeRabbit) onTempBranch(t *turn, head string) (*review, error) {
	dir := t.req.Workdir
	branch := fmt.Sprintf("crew-review/%s-%s", t.req.RunID, head[:12])
	if _, err := workspace.Git(t.ctx, dir, "switch", "-c", branch); err != nil {
		return nil, adapter.Fail("incompatible", "coderabbit needs a branch and one could not be created: %v", err)
	}
	defer func() {
		bg := context.Background()
		_, _ = workspace.Git(bg, dir, "switch", "--detach", head)
		_, _ = workspace.Git(bg, dir, "branch", "-D", branch)
	}()
	t.say("Retrying on the temporary branch %s.", branch)
	return c.run(t, head, true)
}

// configFiles passes options.config (a file or list of files) as -c.
func configFiles(opts map[string]any) []string {
	var files []string
	switch v := opts["config"].(type) {
	case string:
		files = []string{v}
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				files = append(files, s)
			}
		}
	}
	if len(files) == 0 {
		return nil
	}
	return append([]string{"-c"}, files...)
}

// submit records CodeRabbit's verdict through submit_review.
func (t *turn) submit(r *review, head string) {
	gate := "major"
	if g, ok := t.req.Agent.Options["gate"].(string); ok && g != "" {
		gate = g
	}
	var findings []map[string]any
	counts := map[string]int{}
	blocking := 0
	for _, f := range r.Findings {
		sev := f.Severity
		if _, ok := severityRank[sev]; !ok {
			sev = "info"
		}
		counts[sev]++
		if severityRank[sev] >= severityRank[gate] {
			blocking++
		}
		findings = append(findings, map[string]any{"severity": sev, "file": f.FileName, "line": f.StartLine, "text": findingText(f)})
	}
	var parts []string
	for _, s := range []string{"critical", "major", "minor", "trivial", "info"} {
		if counts[s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[s], s))
		}
	}
	summary := "CodeRabbit found no issues."
	if len(r.Findings) > 0 {
		summary = fmt.Sprintf("CodeRabbit found %d issue(s) (%s); %d at or above the %s gate.", len(r.Findings), strings.Join(parts, ", "), blocking, gate)
	}
	if r.Complete != nil && r.Complete.Unreviewed > 0 {
		summary += fmt.Sprintf(" %d file(s) were not reviewed.", r.Complete.Unreviewed)
	}
	verdict := "approve"
	if blocking > 0 {
		verdict = "changes_requested"
	}
	args := map[string]any{"verdict": verdict, "summary": summary}
	if len(findings) > 0 {
		args["findings"] = findings
	}
	out, ok := t.call("submit_review", args)
	if !ok && verdict == "approve" && strings.Contains(out, "cannot approve") {
		// The required checks failed: CodeRabbit cannot run or fix them, so
		// it passes the problem on to the developer.
		args["verdict"] = "changes_requested"
		args["summary"] = summary + " The candidate cannot be approved: " + firstLine(out, 400)
		args["findings"] = append(findings, map[string]any{"severity": "major", "text": out})
		out, ok = t.call("submit_review", args)
	}
	if ok {
		t.say("%s Verdict on %s: %s.", summary, head[:10], verdict)
	} else {
		t.say("The review was not accepted: %s", out)
	}
}

func findingText(f event) string {
	var b strings.Builder
	if f.Title != "" {
		b.WriteString(f.Title)
	}
	if f.Comment != "" && f.Comment != f.Title {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(f.Comment)
	}
	if f.CodegenInstructions != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("How to fix: " + f.CodegenInstructions)
	}
	if f.EndLine > f.StartLine && f.StartLine > 0 {
		fmt.Fprintf(&b, " (lines %d-%d)", f.StartLine, f.EndLine)
	}
	return adapter.Truncate(b.String(), 3000)
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

func short(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}
