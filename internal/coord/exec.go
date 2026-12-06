package coord

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"crew/internal/execm"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/tools"
	"crew/internal/workspace"
)

// execSpec builds an execution spec from the run's execution policy.
func (c *Coordinator) execSpec(dir, command string, timeoutSec int, op string, outFile string) execm.Spec {
	e := c.Cfg.Execution
	limit := e.CommandTimeoutSeconds
	if timeoutSec > 0 && timeoutSec < limit {
		limit = timeoutSec
	}
	net := e.Network
	if c.Cfg.DataPolicy == "local_only" {
		net = "none"
	}
	env := []string{"CI=1", "CREW_RUN=" + c.RunID}
	return execm.Spec{Dir: dir, Command: command, Timeout: time.Duration(limit) * time.Second, MaxOutput: e.MaxOutputKB << 10,
		OutputFile: outFile, Mode: e.Mode, Image: e.Image, Network: net, CPUs: e.CPUs, Memory: e.Memory, Name: c.RunID + "-" + op, Env: env}
}

func (c *Coordinator) trackOp(id string, cancel context.CancelFunc) func() {
	c.checksMu.Lock()
	c.checks[id] = cancel
	c.checksMu.Unlock()
	return func() {
		c.checksMu.Lock()
		delete(c.checks, id)
		c.checksMu.Unlock()
	}
}

// CancelOperations stops every running command and check.
func (c *Coordinator) CancelOperations() int {
	c.checksMu.Lock()
	defer c.checksMu.Unlock()
	for _, cancel := range c.checks {
		cancel()
	}
	return len(c.checks)
}

// ActiveOperations returns the number of running commands and checks.
func (c *Coordinator) ActiveOperations() int {
	c.checksMu.Lock()
	defer c.checksMu.Unlock()
	return len(c.checks)
}

// RunCommand executes a developer command in the run workspace.
func (c *Coordinator) RunCommand(ctx context.Context, caller Caller, command string, timeoutSec int) tools.Result {
	if !caller.Writable {
		return tools.Errorf("run_command needs write access to the run workspace, which this turn does not have")
	}
	op := ids.New("cmd")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer c.trackOp(op, cancel)()
	res := execm.Run(ctx, c.execSpec(caller.Workdir, command, timeoutSec, op, ""))
	return tools.Result{Text: c.Red.String(formatExec(res)), IsError: res.StartErr != nil}
}

func formatExec(r execm.Result) string {
	status := fmt.Sprintf("exit code %d", r.ExitCode)
	if r.TimedOut {
		status = "timed out"
	} else if r.Cancelled {
		status = "cancelled"
	}
	out := r.Output
	if strings.TrimSpace(out) == "" {
		out = "(no output)"
	}
	return fmt.Sprintf("%s in %s [%s]\n%s", status, r.Duration.Round(time.Millisecond), r.Environment, out)
}

// RunCheck runs a check bound to an exact revision in disposable storage.
func (c *Coordinator) RunCheck(ctx context.Context, caller Caller, command string, timeoutSec int) tools.Result {
	task, err := c.St.GetTask(caller.TaskID)
	if err != nil {
		return tools.Errorf("run_check needs a current task")
	}
	var commit, patch, revision string
	switch task.Kind {
	case model.KindReview:
		commit = task.CandidateCommit
		revision = commit
	case model.KindImplement:
		ws := c.TaskWS(task)
		head, err := ws.Head(ctx)
		if err != nil {
			return tools.Errorf("cannot read workspace HEAD: %v", err)
		}
		commit = head
		revision = head
		if dirty, _ := ws.Dirty(ctx); dirty {
			_, _ = workspace.Git(ctx, ws.Worktree, "add", "-N", "--all")
			patch, _ = workspace.Git(ctx, ws.Worktree, "diff", "--binary", "HEAD")
			if patch != "" {
				patch += "\n"
				revision = head + "+wip-" + sha([]byte(patch))[:8]
			}
		}
	default:
		commit, _ = c.WS.Head(ctx)
		revision = commit
	}
	if commit == "" {
		return tools.Errorf("no revision to check")
	}
	ch, res := c.runCheck(ctx, task.ID, revision, commit, patch, command, caller.Agent.Name, false, timeoutSec)
	if ch == nil {
		return tools.Errorf("check could not start: %s", res.Output)
	}
	text := fmt.Sprintf("check %s on revision %s: %s\n%s", ch.ID, short(revision), strings.ToUpper(string(ch.Status)), formatExec(res))
	if strings.Contains(revision, "+wip") {
		text += "\nNote: this ran against your uncommitted work. Review gates use checks on the submitted candidate commit."
	}
	return tools.Result{Text: c.Red.String(text)}
}

// startRequiredChecks runs the configured workflow checks against a
// candidate commit in the background.
func (c *Coordinator) startRequiredChecks(taskID, commit string) {
	if len(c.Cfg.Workflow.Checks) == 0 {
		return
	}
	go func() {
		for _, cmd := range c.Cfg.Workflow.Checks {
			c.runCheck(context.Background(), taskID, commit, commit, "", cmd, "coordinator", true, 0)
		}
	}()
}

// RequiredChecksRunning reports whether coordinator checks for a revision
// are still running.
func (c *Coordinator) RequiredChecksRunning(rev string) bool {
	if len(c.Cfg.Workflow.Checks) == 0 || rev == "" {
		return false
	}
	checks, _ := c.St.ListChecks(c.RunID)
	seen := map[string]bool{}
	for _, ch := range checks {
		if ch.Revision == rev && ch.Required {
			seen[ch.Command] = true
			if ch.Status == model.CheckRunning {
				return true
			}
		}
	}
	// Not started yet counts as running so review waits for them.
	for _, cmd := range c.Cfg.Workflow.Checks {
		if !seen[cmd] {
			return true
		}
	}
	return false
}

func (c *Coordinator) runCheck(ctx context.Context, taskID, revision, commit, patch, command, by string, required bool, timeoutSec int) (*model.Check, execm.Result) {
	ch := &model.Check{ID: ids.New("chk"), RunID: c.RunID, TaskID: taskID, Revision: revision, Command: c.Red.String(command),
		Environment: c.Cfg.Execution.Mode, Required: required, RequestedBy: by, Status: model.CheckRunning, StartedAt: time.Now().UTC()}
	if c.Cfg.Execution.Mode == "container" {
		ch.Environment = fmt.Sprintf("container:%s network=%s", c.Cfg.Execution.Image, c.execSpec("", "", 0, "", "").Network)
	}
	if err := c.Update(func(t *Txn) error {
		if err := t.InsertCheck(ch); err != nil {
			return err
		}
		t.Emit(model.EvCheckStarted, taskID, "", by, fmt.Sprintf("check started on %s: %s", short(revision), command), ch)
		return nil
	}); err != nil {
		return nil, execm.Result{Output: err.Error()}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer c.trackOp(ch.ID, cancel)()

	finish := func(res execm.Result, status model.CheckStatus, summary string) {
		now := time.Now().UTC()
		ch.FinishedAt = &now
		ch.DurationMS = res.Duration.Milliseconds()
		ch.Status = status
		code := res.ExitCode
		ch.ExitCode = &code
		ch.Summary = summary
		_ = c.Update(func(t *Txn) error {
			header := fmt.Sprintf("$ %s\n# revision %s · %s · exit %d · %s\n\n", command, revision, res.Environment, res.ExitCode, res.Duration.Round(time.Millisecond))
			full := header + res.Output
			outFile := filepath.Join(c.ArtifactsDir(), ch.ID+".log")
			if b, err := os.ReadFile(outFile); err == nil && len(b) > 0 {
				full = header + string(b)
				_ = os.Remove(outFile)
			}
			art, err := t.SaveArtifact(taskID, "check_output", revision, []byte(full))
			if err == nil {
				ch.OutputID = art.ID
			}
			if err := t.FinishCheck(ch); err != nil {
				return err
			}
			t.Emit(model.EvCheckDone, taskID, "", by, fmt.Sprintf("check %s on %s: %s", status, short(revision), command), ch)
			return nil
		})
	}

	dir, err := c.WS.Checkout(ctx, filepath.Join("checks", ch.ID), commit)
	if err != nil {
		res := execm.Result{ExitCode: -1, Output: "could not create isolated checkout: " + err.Error()}
		finish(res, model.CheckError, "checkout failed")
		return ch, res
	}
	defer c.WS.Remove(context.Background(), dir)
	if patch != "" {
		pf := filepath.Join(c.RunDir, "checks", ch.ID+".patch")
		_ = os.WriteFile(pf, []byte(patch), 0o600)
		_, err := workspace.Git(ctx, dir, "apply", "--whitespace=nowarn", pf)
		_ = os.Remove(pf)
		if err != nil {
			res := execm.Result{ExitCode: -1, Output: "could not apply workspace changes to the check checkout: " + err.Error()}
			finish(res, model.CheckError, "apply failed")
			return ch, res
		}
	}
	res := execm.Run(ctx, c.execSpec(dir, command, timeoutSec, ch.ID, filepath.Join(c.ArtifactsDir(), ch.ID+".log")))
	status := model.CheckFailed
	switch {
	case res.StartErr != nil:
		status = model.CheckError
	case res.Cancelled:
		status = model.CheckCancelled
	case res.Passed():
		status = model.CheckPassed
	}
	finish(res, status, fmt.Sprintf("exit %d", res.ExitCode))
	return ch, res
}

// ---- workspace tools (managed loop) -------------------------------------

const maxReadBytes = 256 << 10

func (c *Coordinator) readFile(caller Caller, args map[string]any) tools.Result {
	p, err := workspace.SafePath(caller.Workdir, tools.Str(args, "path"))
	if err != nil {
		return tools.Errorf("%v", err)
	}
	f, err := os.Open(p)
	if err != nil {
		return tools.Errorf("cannot read %s: %v", tools.Str(args, "path"), err)
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.IsDir() {
		return tools.Errorf("%s is a directory; use list_files", tools.Str(args, "path"))
	}
	offset := tools.Int(args, "offset", 1)
	limit := tools.Int(args, "limit", 2000)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var b strings.Builder
	line, shown := 0, 0
	for sc.Scan() {
		line++
		if line < offset {
			continue
		}
		if shown >= limit || b.Len() > maxReadBytes {
			fmt.Fprintf(&b, "… (truncated; continue with offset=%d)\n", line)
			break
		}
		text := sc.Text()
		if !utf8.ValidString(text) {
			return tools.Errorf("%s looks binary", tools.Str(args, "path"))
		}
		fmt.Fprintf(&b, "%6d\t%s\n", line, text)
		shown++
	}
	if line == 0 {
		return tools.OK("(empty file)")
	}
	return tools.Result{Text: c.Red.String(b.String())}
}

func (c *Coordinator) listFiles(ctx context.Context, caller Caller, args map[string]any) tools.Result {
	rel := tools.Str(args, "path")
	if rel == "" {
		rel = "."
	}
	if _, err := workspace.SafePath(caller.Workdir, rel); err != nil {
		return tools.Errorf("%v", err)
	}
	max := tools.Int(args, "max", 500)
	out, err := workspace.Git(ctx, caller.Workdir, "ls-files", "--cached", "--others", "--exclude-standard", "--", filepath.ToSlash(rel))
	if err != nil {
		return tools.Errorf("%v", err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return tools.OK("(no files)")
	}
	more := ""
	if len(lines) > max {
		more = fmt.Sprintf("\n… %d more files", len(lines)-max)
		lines = lines[:max]
	}
	return tools.OK("%s%s", strings.Join(lines, "\n"), more)
}

func (c *Coordinator) searchFiles(ctx context.Context, caller Caller, args map[string]any) tools.Result {
	pattern := tools.Str(args, "pattern")
	if _, err := regexp.Compile(pattern); err != nil {
		return tools.Errorf("invalid pattern: %v", err)
	}
	rel := tools.Str(args, "path")
	if rel == "" {
		rel = "."
	}
	if _, err := workspace.SafePath(caller.Workdir, rel); err != nil {
		return tools.Errorf("%v", err)
	}
	max := tools.Int(args, "max", 100)
	out, err := workspace.Git(ctx, caller.Workdir, "grep", "-n", "-I", "-E", "--untracked", "-e", pattern, "--", filepath.ToSlash(rel))
	if err != nil && strings.TrimSpace(out) == "" {
		return tools.OK("no matches")
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	more := ""
	if len(lines) > max {
		more = fmt.Sprintf("\n… %d more matches", len(lines)-max)
		lines = lines[:max]
	}
	for i, l := range lines {
		if len(l) > 400 {
			lines[i] = l[:400] + "…"
		}
	}
	return tools.Result{Text: c.Red.String(strings.Join(lines, "\n") + more)}
}

func (c *Coordinator) writeFile(caller Caller, args map[string]any) tools.Result {
	rel := tools.Str(args, "path")
	p, err := workspace.SafePath(caller.Workdir, rel)
	if err != nil {
		return tools.Errorf("%v", err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return tools.Errorf("%v", err)
	}
	content := tools.Str(args, "content")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		return tools.Errorf("%v", err)
	}
	return tools.OK("wrote %s (%d bytes)", rel, len(content))
}

func (c *Coordinator) editFile(caller Caller, args map[string]any) tools.Result {
	rel := tools.Str(args, "path")
	p, err := workspace.SafePath(caller.Workdir, rel)
	if err != nil {
		return tools.Errorf("%v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return tools.Errorf("cannot read %s: %v", rel, err)
	}
	old, nw := tools.Str(args, "old_string"), tools.Str(args, "new_string")
	if old == "" {
		return tools.Errorf("old_string must not be empty; use write_file to create files")
	}
	content := string(b)
	// Tolerate CRLF files when the model sends LF.
	if !strings.Contains(content, old) && strings.Contains(content, "\r\n") {
		old = strings.ReplaceAll(old, "\n", "\r\n")
		nw = strings.ReplaceAll(nw, "\n", "\r\n")
	}
	switch n := strings.Count(content, old); n {
	case 0:
		return tools.Errorf("old_string not found in %s; read the file and copy the exact text", rel)
	case 1:
	default:
		return tools.Errorf("old_string occurs %d times in %s; include more context to make it unique", n, rel)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(content, old, nw, 1)), 0o644); err != nil {
		return tools.Errorf("%v", err)
	}
	return tools.OK("edited %s", rel)
}

func (c *Coordinator) applyPatch(ctx context.Context, caller Caller, args map[string]any) tools.Result {
	patch := tools.Str(args, "patch")
	if !strings.HasSuffix(patch, "\n") {
		patch += "\n"
	}
	// Reject patches that touch paths outside the workspace or .git.
	for _, line := range strings.Split(patch, "\n") {
		for _, prefix := range []string{"+++ ", "--- "} {
			if strings.HasPrefix(line, prefix) {
				p := strings.TrimSpace(strings.TrimPrefix(line, prefix))
				p = strings.TrimPrefix(strings.TrimPrefix(p, "a/"), "b/")
				if i := strings.IndexByte(p, '\t'); i >= 0 {
					p = p[:i]
				}
				if p != "/dev/null" {
					if _, err := workspace.SafePath(caller.Workdir, p); err != nil {
						return tools.Errorf("patch rejected: %v", err)
					}
				}
			}
		}
	}
	pf := filepath.Join(c.RunDir, ids.New("patch")+".diff")
	if err := os.WriteFile(pf, []byte(patch), 0o600); err != nil {
		return tools.Errorf("%v", err)
	}
	defer os.Remove(pf)
	if _, err := workspace.Git(ctx, caller.Workdir, "apply", "--whitespace=nowarn", "--recount", pf); err != nil {
		return tools.Errorf("patch did not apply: %v", err)
	}
	stat, _ := workspace.Git(ctx, caller.Workdir, "apply", "--stat", pf)
	return tools.OK("patch applied\n%s", stat)
}

func (c *Coordinator) gitStatus(ctx context.Context, caller Caller) tools.Result {
	out, err := workspace.Git(ctx, caller.Workdir, "status", "--short", "--untracked-files=all")
	if err != nil {
		return tools.Errorf("%v", err)
	}
	if out == "" {
		out = "(clean)"
	}
	head, _ := workspace.Git(ctx, caller.Workdir, "rev-parse", "--short", "HEAD")
	return tools.OK("HEAD %s\n%s", head, out)
}

func (c *Coordinator) gitDiff(ctx context.Context, caller Caller, args map[string]any) tools.Result {
	ref := tools.Str(args, "ref")
	if ref == "" {
		ref = c.Base
	}
	if strings.HasPrefix(ref, "-") {
		return tools.Errorf("invalid ref")
	}
	argv := []string{"diff", "--no-color", "--stat", "--patch", ref}
	if p := tools.Str(args, "path"); p != "" {
		if _, err := workspace.SafePath(caller.Workdir, p); err != nil {
			return tools.Errorf("%v", err)
		}
		argv = append(argv, "--", filepath.ToSlash(p))
	}
	if caller.Writable {
		_, _ = workspace.Git(ctx, caller.Workdir, "add", "-N", "--all")
	}
	out, err := workspace.Git(ctx, caller.Workdir, argv...)
	if err != nil {
		return tools.Errorf("%v", err)
	}
	if out == "" {
		return tools.OK("(no differences from %s)", short(ref))
	}
	if len(out) > 120<<10 {
		out = out[:120<<10] + "\n… (diff truncated)"
	}
	return tools.Result{Text: c.Red.String(out)}
}
