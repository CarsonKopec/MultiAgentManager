package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/docref"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/store"
)

// After crew opens (or updates) the draft pull request it watches the checks
// GitHub reports on the published commit: GitHub Actions check runs and the
// commit statuses other CI systems (Jenkins, Buildkite, ...) post. The watch
// is an external action of kind "ci" whose result is the latest CIStatus, so
// a restarted runner picks it up where it left off.
//
// When the deciding checks fail, the failure goes back to the developer as a
// new implementation task (after an approval, unless workflow.ci.on_failure
// is auto), and the reviewed fix is pushed to the same pull request and
// watched again.

// ciFixPrefix starts the title of a task that fixes a CI failure.
const ciFixPrefix = "Fix CI: "

// ciNoChecksAfter is how long to wait for the first check to appear before
// deciding the repository has no CI.
var ciNoChecksAfter = 5 * time.Minute

// coderabbitLogin is the CodeRabbit GitHub app's account.
const coderabbitLogin = "coderabbitai[bot]"

// ghBin is the GitHub CLI. CREW_GH overrides it (tests use a fake).
func ghBin() string {
	if v := os.Getenv("CREW_GH"); v != "" {
		return v
	}
	return "gh"
}

// startCI records a CI watch for a published commit and starts the watcher
// once the transaction commits.
func (t *Txn) startCI(prURL, commit string) error {
	c := t.c
	ext, err := t.ListExternal(c.RunID)
	if err != nil {
		return err
	}
	key := ids.Hash(c.RunID, "ci", commit)
	attempt := 1
	for _, x := range ext {
		if x.Kind == "ci" && x.IdempotencyKey != key {
			attempt++
		}
	}
	req, _ := json.Marshal(map[string]any{"pr_url": prURL, "commit": commit, "attempt": attempt})
	x, err := t.UpsertExternal(&model.ExternalAction{ID: ids.New("ext"), RunID: c.RunID, Kind: "ci",
		IdempotencyKey: key, Status: "pending", Request: req})
	if err != nil {
		return err
	}
	switch x.Status {
	case "pending":
		now := time.Now().UTC()
		st := &model.CIStatus{PRURL: prURL, PR: prNumber(prURL), Commit: commit, Attempt: attempt,
			State: model.CIWaiting, StartedAt: now, UpdatedAt: now}
		if c.Cfg.Workflow.CI.CodeRabbit != "off" {
			st.CodeRabbit = "waiting"
		}
		if err := t.saveCI(x.ID, "in_progress", st, fmt.Sprintf("watching CI on %s (commit %s)", prLabel(st), short(commit))); err != nil {
			return err
		}
	case "in_progress":
	default:
		return nil // already watched to the end
	}
	if run, err := t.GetRun(c.RunID); err == nil && run.Status == model.RunRunning {
		_ = t.SetRunStatus(c.RunID, model.RunRunning, "draft pull request "+prURL+"; watching CI")
	}
	id := x.ID
	t.After(func() { go c.WatchCI(context.Background(), id) })
	return nil
}

// saveCI stores a CI status as the watch's result and, with a summary,
// announces it.
func (t *Txn) saveCI(id, status string, st *model.CIStatus, summary string) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := t.SetExternalStatus(id, status, string(t.c.Red.Bytes(b))); err != nil {
		return err
	}
	if summary != "" {
		t.Emit(model.EvCI, "", "", "ci", summary, st)
	}
	return nil
}

func decodeCI(x *model.ExternalAction) *model.CIStatus {
	var st model.CIStatus
	if json.Unmarshal([]byte(x.Result), &st) != nil || st.Commit == "" {
		var req struct {
			PRURL   string `json:"pr_url"`
			Commit  string `json:"commit"`
			Attempt int    `json:"attempt"`
		}
		_ = json.Unmarshal(x.Request, &req)
		st = model.CIStatus{PRURL: req.PRURL, PR: prNumber(req.PRURL), Commit: req.Commit, Attempt: req.Attempt,
			State: model.CIWaiting, StartedAt: x.CreatedAt, UpdatedAt: x.UpdatedAt}
	}
	return &st
}

// LatestCI returns the CI status of the most recently published commit, or
// nil when nothing was watched.
func LatestCI(q *store.Q, runID string) *model.CIStatus {
	ext, _ := q.ListExternal(runID)
	for i := len(ext) - 1; i >= 0; i-- {
		if ext[i].Kind == "ci" {
			return decodeCI(ext[i])
		}
	}
	return nil
}

// PendingCI returns the id of a CI watch that was in progress when the
// runner stopped.
func (c *Coordinator) PendingCI() string {
	ext, _ := c.St.ListExternal(c.RunID)
	for _, x := range ext {
		if x.Kind == "ci" && x.Status == "in_progress" {
			return x.ID
		}
	}
	return ""
}

// WatchingCI reports whether a CI watcher is running.
func (c *Coordinator) WatchingCI() bool { return c.ciActive.Load() }

func (c *Coordinator) external(id string) *model.ExternalAction {
	ext, _ := c.St.ListExternal(c.RunID)
	for _, x := range ext {
		if x.ID == id {
			return x
		}
	}
	return nil
}

// WatchCI follows a published commit's checks until they finish, the
// timeout passes or the run ends. Cancelling ctx (the runner stopping) leaves
// the watch in progress for the next runner.
func (c *Coordinator) WatchCI(ctx context.Context, id string) {
	if !c.ciMu.TryLock() {
		return
	}
	defer c.ciMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer c.trackOp("ci-"+id, cancel)()
	c.ciActive.Store(true)
	defer c.ciActive.Store(false)

	x := c.external(id)
	if x == nil || x.Status != "in_progress" {
		return
	}
	st := decodeCI(x)
	cfg := c.Cfg.Workflow.CI
	// With no CI time limit crew watches until the checks finish.
	var deadline time.Time
	if !cfg.TimeoutMinutes.Unlimited() {
		deadline = st.StartedAt.Add(cfg.TimeoutMinutes.Minutes())
	}
	poll := time.Duration(cfg.PollSeconds) * time.Second
	failures := 0
	for {
		run, err := c.Run()
		if err == nil && (run.Status.Terminal() || run.Status == model.RunCancelling) {
			st.State = model.CICancelled
			st.Summary = "stopped watching CI: the run is " + string(run.Status)
			c.finishCI(ctx, id, st)
			return
		}
		before := ciDigest(st)
		err = c.pollCI(ctx, st)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			st.Error = firstLine(err.Error(), 300)
			if failures >= 10 {
				st.State = model.CIError
				st.Summary = "could not read the pull request's checks: " + st.Error
				c.finishCI(ctx, id, st)
				return
			}
		} else {
			failures = 0
			st.Error = ""
		}
		now := time.Now().UTC()
		if !st.Done() {
			_, _, _, total := st.Counts()
			switch {
			case !deadline.IsZero() && now.After(deadline):
				st.State = model.CITimedOut
				st.Summary = fmt.Sprintf("CI on %s was still running after %d minutes; crew stopped watching", prLabel(st), cfg.TimeoutMinutes)
			case total == 0 && len(st.Checks) == 0 && len(cfg.Required) == 0 && cfg.CodeRabbit == "off" && now.Sub(st.StartedAt) > ciNoChecksAfter:
				st.State = model.CINoChecks
				st.Summary = fmt.Sprintf("no CI checks were reported on %s", prLabel(st))
			}
		}
		if st.Done() {
			c.finishCI(ctx, id, st)
			return
		}
		if d := ciDigest(st); d != before {
			st.UpdatedAt = now
			_ = c.Update(func(t *Txn) error { return t.saveCI(id, "in_progress", st, ciProgress(st)) })
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}

// finishCI records the final CI state and decides what happens next.
func (c *Coordinator) finishCI(ctx context.Context, id string, st *model.CIStatus) {
	now := time.Now().UTC()
	st.UpdatedAt, st.FinishedAt = now, &now
	if st.State == model.CIFailed && st.LogArtifact == "" && ctx.Err() == nil {
		st.LogArtifact = c.ciLogs(ctx, st)
	}
	if st.Summary == "" {
		st.Summary = ciProgress(st)
	}
	status := st.State
	switch st.State {
	case model.CIPassed, model.CINoChecks, model.CIMerged:
		status = "succeeded"
	case model.CIFailed, model.CIError:
		status = "failed"
	}
	_ = c.Update(func(t *Txn) error {
		if err := t.saveCI(id, status, st, st.Summary); err != nil {
			return err
		}
		return t.afterCI(st)
	})
}

// afterCI finishes the run, or sends a failure back to the developer, once
// the CI watch ends. Work started in the meantime (a task the human added)
// keeps the run going; the workflow decides when it finishes.
func (t *Txn) afterCI(st *model.CIStatus) error {
	c := t.c
	run, err := t.GetRun(c.RunID)
	if err != nil || run.Status.Terminal() || run.Status == model.RunCancelling || st.State == model.CICancelled {
		return err
	}
	tasks, err := t.ListTasks(c.RunID)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if !task.State.Terminal() {
			return nil
		}
	}
	pr := "draft pull request " + st.PRURL
	if st.State != model.CIFailed {
		return t.finishRun(model.RunCompleted, "completed; "+pr+"; "+ciOutcome(st))
	}
	cfg := c.Cfg.Workflow.CI
	why := ciOutcome(st)
	fixes := 0
	for _, task := range tasks {
		if task.Kind == model.KindImplement && strings.HasPrefix(task.Title, ciFixPrefix) {
			fixes++
		}
	}
	switch {
	case cfg.OnFailure == "off":
		return t.finishRun(model.RunCompleted, "completed; "+pr+"; "+why)
	case cfg.MaxFixAttempts.Reached(fixes):
		reason := fmt.Sprintf("CI fix attempt limit reached (%d)", cfg.MaxFixAttempts)
		t.Emit(model.EvLimit, "", "", "coordinator", reason, map[string]any{"limit": "workflow.ci.max_fix_attempts", "ci": st})
		return t.finishRun(model.RunCompleted, "completed; "+pr+"; "+why+"; "+reason)
	case cfg.OnFailure == "auto":
		return t.createCIFix(st)
	}
	dev := "a worker"
	if names := c.Cfg.AgentsByRole(config.RoleWorker); len(names) > 0 {
		dev = names[0]
	}
	taskID := ""
	if last := lastImplementation(tasks); last != nil {
		taskID = last.ID
	}
	args, _ := json.Marshal(map[string]any{"commit": st.Commit, "attempt": st.Attempt, "failed": ciFailedNames(st), "comments": len(st.Comments)})
	ap := &model.Approval{ID: ids.New("ap"), RunID: c.RunID, TaskID: taskID, Kind: model.ApproveCIFix,
		Action: fmt.Sprintf("Send the CI failure on %s (%s) to %s for a fix", prLabel(st), ciFailureList(st), dev),
		Target: st.PRURL, Args: args, Revision: st.Commit, Requester: "ci", Status: model.ApprovalPending}
	if err := t.requestApproval(ap, 24*time.Hour); err != nil {
		return err
	}
	return t.SetRunStatus(c.RunID, run.Status, why+"; waiting for your decision")
}

// createCIFix gives a worker a task to fix a CI failure on the pull
// request, with the failure and the log attached.
func (t *Txn) createCIFix(st *model.CIStatus) error {
	c := t.c
	names := c.Cfg.AgentsByRole(config.RoleWorker)
	if len(names) == 0 {
		return errors.New("no worker configured")
	}
	dev, err := t.GetAgentByName(c.RunID, names[0])
	if err != nil {
		return err
	}
	tasks, err := t.ListTasks(c.RunID)
	if err != nil {
		return err
	}
	prev := lastImplementation(tasks)
	if prev == nil {
		return errors.New("no completed implementation task to fix")
	}
	seq, err := t.NextTaskSeq(c.RunID)
	if err != nil {
		return err
	}
	goal := strings.TrimPrefix(strings.TrimPrefix(prev.Title, "Implement: "), ciFixPrefix)
	log := readArtifactText(t, st.LogArtifact, docref.MaxFileBytes)
	task := &model.Task{ID: ids.New("t"), RunID: c.RunID, ParentID: prev.ID, Seq: seq, Kind: model.KindImplement,
		Title: ciFixPrefix + goal, Description: ciFailureReport(st, log), State: model.TaskQueued,
		OwnerAgentID: dev.ID, PlanVersion: prev.PlanVersion}
	if err := t.InsertTask(task); err != nil {
		return err
	}
	if err := t.InsertAssignment(ids.New("asg"), c.RunID, task.ID, dev.ID, "CI failed", "ci"); err != nil {
		return err
	}
	t.Emit(model.EvTaskCreated, task.ID, dev.ID, "ci", fmt.Sprintf("#%d CI fix created for %s", seq, dev.Name), task)
	if strings.TrimSpace(log) != "" {
		name := fmt.Sprintf("ci-log-pr%d-attempt%d.txt", st.PR, st.Attempt)
		if _, err := t.AttachDocuments(task.ID, []docref.Doc{{Name: name, Content: log}}, "ci"); err != nil {
			return err
		}
	}
	body := fmt.Sprintf("CI failed on %s at commit %s: %s. Task #%d has the details; fix it on the run branch and submit it for review. The reviewed fix is pushed to the same pull request.",
		st.PRURL, short(st.Commit), ciFailureList(st), seq)
	if _, _, err := t.postMessage(&model.Message{TaskID: task.ID, Sender: "ci", Recipient: dev.Name, Type: model.MsgMessage,
		Body: body, IdempotencyKey: "ci-fix-" + st.Commit}); err != nil {
		return err
	}
	// Waiting on publication, CI and decisions is not agent work: give the
	// fix the time the run spent waiting since the last task finished.
	idle := time.Duration(0)
	if !prev.UpdatedAt.IsZero() {
		idle = time.Since(prev.UpdatedAt)
	}
	if mins := int(math.Ceil(idle.Minutes())); mins > 0 && !c.Cfg.Limits.MaxRunMinutes.Unlimited() {
		c.Cfg.Limits.MaxRunMinutes = c.Cfg.Limits.MaxRunMinutes.Plus(mins)
		c.Cfg.Sources["limits.max_run_minutes"] = "extended while waiting on CI"
		if b, _, err := c.Cfg.Snapshot(); err == nil {
			_ = t.SetRunConfig(c.RunID, b)
		}
		t.Emit(model.EvLimit, "", "", "coordinator", fmt.Sprintf("time limit extended by %d minute(s), the time the run waited on publication and CI", mins),
			map[string]any{"max_run_minutes": c.Cfg.Limits.MaxRunMinutes})
	}
	if run, err := t.GetRun(c.RunID); err == nil && !run.Status.Terminal() {
		_ = t.SetRunStatus(c.RunID, run.Status, fmt.Sprintf("CI failed on %s; %s is fixing it", prLabel(st), dev.Name))
	}
	return nil
}

// lastImplementation returns the most recent completed implementation task.
func lastImplementation(tasks []*model.Task) *model.Task {
	var out *model.Task
	for _, task := range tasks {
		if task.Kind == model.KindImplement && task.State == model.TaskCompleted {
			out = task
		}
	}
	return out
}

// lastPushed returns the commit most recently pushed for the pull request.
func (t *Txn) lastPushed() string {
	ext, _ := t.ListExternal(t.c.RunID)
	pushed := ""
	for _, x := range ext {
		if x.Kind != "push" || x.Status != "succeeded" {
			continue
		}
		var req struct {
			Commit string `json:"commit"`
		}
		if json.Unmarshal(x.Request, &req) == nil && req.Commit != "" {
			pushed = req.Commit
		}
	}
	return pushed
}

// ciFixFor reports a CI failure decided by an approval: it reads the watch
// for the approved commit and creates the fix task.
func (t *Txn) ciFixFor(commit string) error {
	ext, err := t.ListExternal(t.c.RunID)
	if err != nil {
		return err
	}
	for i := len(ext) - 1; i >= 0; i-- {
		if ext[i].Kind == "ci" {
			st := decodeCI(ext[i])
			if st.Commit == commit {
				return t.createCIFix(st)
			}
		}
	}
	return fmt.Errorf("no CI result is recorded for %s", short(commit))
}

// readArtifactText reads the end of an artifact. Inside a transaction pass
// the transaction: the store has a single connection.
func readArtifactText(q interface {
	GetArtifact(string) (*model.Artifact, error)
}, id string, max int) string {
	if id == "" {
		return ""
	}
	a, err := q.GetArtifact(id)
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(a.Path)
	if err != nil {
		return ""
	}
	if len(b) > max {
		b = append([]byte("… (earlier output omitted)\n"), b[len(b)-max:]...)
	}
	return string(b)
}

// ---- reading the pull request ---------------------------------------------

// rollupItem is one entry of `gh pr view --json statusCheckRollup`: a check
// run (GitHub Actions and other GitHub Apps) or a commit status (most other
// CI systems).
type rollupItem struct {
	Typename     string     `json:"__typename"`
	Name         string     `json:"name"`
	Context      string     `json:"context"`
	WorkflowName string     `json:"workflowName"`
	Status       string     `json:"status"`
	Conclusion   string     `json:"conclusion"`
	State        string     `json:"state"`
	DetailsURL   string     `json:"detailsUrl"`
	TargetURL    string     `json:"targetUrl"`
	Description  string     `json:"description"`
	StartedAt    *time.Time `json:"startedAt"`
	CompletedAt  *time.Time `json:"completedAt"`
}

type prView struct {
	Number            int          `json:"number"`
	State             string       `json:"state"`
	HeadRefOid        string       `json:"headRefOid"`
	StatusCheckRollup []rollupItem `json:"statusCheckRollup"`
}

// pollCI reads the pull request once and updates st.
func (c *Coordinator) pollCI(ctx context.Context, st *model.CIStatus) error {
	out, err := c.publishCmd(ctx, ghBin(), "pr", "view", st.PRURL, "--json", "number,state,headRefOid,statusCheckRollup")
	if err != nil {
		return fmt.Errorf("gh pr view: %s", firstLine(out, 300))
	}
	var pr prView
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return fmt.Errorf("gh pr view: unexpected output: %s", firstLine(out, 200))
	}
	if pr.Number > 0 {
		st.PR = pr.Number
	}
	switch strings.ToUpper(pr.State) {
	case "MERGED":
		st.State, st.Summary = model.CIMerged, prLabel(st)+" was merged"
		return nil
	case "CLOSED":
		st.State, st.Summary = model.CIClosed, prLabel(st)+" was closed"
		return nil
	}
	if pr.HeadRefOid != "" && !strings.EqualFold(pr.HeadRefOid, st.Commit) {
		st.State = model.CISuperseded
		st.Summary = fmt.Sprintf("%s moved to %s, which crew did not push; stopped watching CI", prLabel(st), short(pr.HeadRefOid))
		return nil
	}
	st.Checks = normalizeChecks(pr.StatusCheckRollup)
	if c.Cfg.Workflow.CI.CodeRabbit != "off" {
		if err := c.pollCodeRabbit(ctx, st); err != nil {
			return err
		}
	}
	st.State = evaluateCI(st, c.Cfg.Workflow.CI.Required, c.Cfg.Workflow.CI.CodeRabbit != "off")
	return nil
}

// normalizeChecks maps GitHub's check runs and commit statuses to CI checks,
// keeping the latest run of each.
func normalizeChecks(items []rollupItem) []model.CICheck {
	byKey := map[string]model.CICheck{}
	for _, it := range items {
		ch := model.CICheck{StartedAt: nonZero(it.StartedAt), CompletedAt: nonZero(it.CompletedAt), Description: it.Description}
		if strings.EqualFold(it.Typename, "StatusContext") || (it.Context != "" && it.Name == "") {
			ch.Name, ch.Link, ch.Conclusion = it.Context, it.TargetURL, strings.ToUpper(it.State)
			switch ch.Conclusion {
			case "SUCCESS":
				ch.Status = model.CICheckPassed
			case "FAILURE", "ERROR":
				ch.Status = model.CICheckFailed
			case "EXPECTED":
				ch.Status = model.CICheckQueued
			default:
				ch.Status = model.CICheckRunning
			}
		} else {
			ch.Name, ch.Workflow, ch.Link = it.Name, it.WorkflowName, it.DetailsURL
			if strings.ToUpper(it.Status) != "COMPLETED" {
				ch.Conclusion = strings.ToUpper(it.Status)
				if ch.Conclusion == "IN_PROGRESS" {
					ch.Status = model.CICheckRunning
				} else {
					ch.Status = model.CICheckQueued
				}
			} else {
				ch.Conclusion = strings.ToUpper(it.Conclusion)
				switch ch.Conclusion {
				case "SUCCESS", "NEUTRAL":
					ch.Status = model.CICheckPassed
				case "SKIPPED":
					ch.Status = model.CICheckSkipped
				case "CANCELLED":
					ch.Status = model.CICheckCancelled
				case "":
					ch.Status = model.CICheckRunning
				default: // FAILURE, TIMED_OUT, ACTION_REQUIRED, STARTUP_FAILURE, STALE
					ch.Status = model.CICheckFailed
				}
			}
		}
		if ch.Name == "" {
			continue
		}
		key := ch.Workflow + "\x00" + ch.Name
		if prev, ok := byKey[key]; ok && prev.StartedAt != nil && (ch.StartedAt == nil || ch.StartedAt.Before(*prev.StartedAt)) {
			continue
		}
		byKey[key] = ch
	}
	out := make([]model.CICheck, 0, len(byKey))
	for _, ch := range byKey {
		out = append(out, ch)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Workflow != out[j].Workflow {
			return out[i].Workflow < out[j].Workflow
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func nonZero(t *time.Time) *time.Time {
	if t == nil || t.IsZero() || t.Year() < 2000 {
		return nil
	}
	return t
}

// evaluateCI marks the deciding checks and returns the CI state. Every
// deciding check must finish before the result is known, so one fix
// addresses every failure.
func evaluateCI(st *model.CIStatus, required []string, coderabbit bool) string {
	missing := map[string]bool{}
	for _, r := range required {
		missing[strings.ToLower(r)] = true
	}
	for i := range st.Checks {
		ch := &st.Checks[i]
		if len(required) == 0 {
			ch.Required = ch.Status != model.CICheckSkipped
			continue
		}
		ch.Required = false
		for _, name := range []string{ch.Name, ch.Workflow + " / " + ch.Name} {
			if missing[strings.ToLower(name)] {
				ch.Required = true
				delete(missing, strings.ToLower(name))
			}
		}
	}
	_, failed, pending, total := st.Counts()
	switch {
	case total == 0 && len(missing) == 0 && !coderabbit:
		return model.CIWaiting
	case total == 0 && len(st.Checks) == 0 && len(missing) > 0:
		return model.CIWaiting
	case pending > 0 || len(missing) > 0:
		return model.CIRunning
	case coderabbit && st.CodeRabbit != "reviewed":
		if total == 0 {
			return model.CIWaiting
		}
		return model.CIRunning
	case failed > 0 || len(st.Comments) > 0:
		return model.CIFailed
	}
	return model.CIPassed
}

// ---- CodeRabbit's pull request review ---------------------------------------

type ghUser struct {
	Login string `json:"login"`
}

type ghReview struct {
	User     ghUser `json:"user"`
	CommitID string `json:"commit_id"`
	State    string `json:"state"`
}

type ghComment struct {
	ID           int64  `json:"id"`
	User         ghUser `json:"user"`
	CommitID     string `json:"commit_id"`
	Path         string `json:"path"`
	Line         int    `json:"line"`
	OriginalLine int    `json:"original_line"`
	Body         string `json:"body"`
	InReplyTo    int64  `json:"in_reply_to_id"`
}

// pollCodeRabbit asks for CodeRabbit's review when configured, notices when
// it has reviewed the commit, and collects its comments as findings.
func (c *Coordinator) pollCodeRabbit(ctx context.Context, st *model.CIStatus) error {
	if st.CodeRabbit == "reviewed" {
		return nil
	}
	if st.CodeRabbit == "" {
		st.CodeRabbit = "waiting"
	}
	if c.Cfg.Workflow.CI.CodeRabbit == "request" && st.CodeRabbit == "waiting" {
		// Recorded first so a restart never asks twice.
		st.CodeRabbit = "requested"
		if out, err := c.publishCmd(ctx, ghBin(), "pr", "comment", st.PRURL, "--body", "@coderabbitai review"); err != nil {
			return fmt.Errorf("asking CodeRabbit for a review: %s", firstLine(out, 200))
		}
	}
	reviewed := false
	for _, ch := range st.Checks {
		if strings.Contains(strings.ToLower(ch.Name), "coderabbit") && ch.Status != model.CICheckQueued && ch.Status != model.CICheckRunning {
			reviewed = true
		}
	}
	if !reviewed {
		var reviews []ghReview
		if err := c.ghAPI(ctx, fmt.Sprintf("repos/{owner}/{repo}/pulls/%d/reviews?per_page=100", st.PR), &reviews); err != nil {
			return err
		}
		for _, r := range reviews {
			if strings.EqualFold(r.User.Login, coderabbitLogin) && strings.EqualFold(r.CommitID, st.Commit) {
				reviewed = true
			}
		}
	}
	if !reviewed {
		return nil
	}
	var comments []ghComment
	if err := c.ghAPI(ctx, fmt.Sprintf("repos/{owner}/{repo}/pulls/%d/comments?per_page=100", st.PR), &comments); err != nil {
		return err
	}
	st.Comments = nil
	for _, cm := range comments {
		if !strings.EqualFold(cm.User.Login, coderabbitLogin) || cm.InReplyTo != 0 || !strings.EqualFold(cm.CommitID, st.Commit) {
			continue
		}
		line := cm.Line
		if line == 0 {
			line = cm.OriginalLine
		}
		st.Comments = append(st.Comments, model.Finding{Severity: coderabbitSeverity(cm.Body), File: cm.Path, Line: line, Text: cleanCommentBody(cm.Body)})
	}
	st.CodeRabbit = "reviewed"
	return nil
}

// ghAPI calls the GitHub REST API through gh and decodes the JSON array
// pages it prints.
func (c *Coordinator) ghAPI(ctx context.Context, path string, out any) error {
	text, err := c.publishCmd(ctx, ghBin(), "api", path)
	if err != nil {
		return fmt.Errorf("gh api %s: %s", path, firstLine(text, 200))
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		return fmt.Errorf("gh api %s: unexpected output: %s", path, firstLine(text, 200))
	}
	return nil
}

var (
	reHTMLComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reTags        = regexp.MustCompile(`</?(details|summary|blockquote|sub|sup|b|i|p|br)\s*/?>`)
	reBlankRuns   = regexp.MustCompile(`\n{3,}`)
)

// coderabbitSeverity reads the label CodeRabbit puts at the top of a comment.
func coderabbitSeverity(body string) string {
	head := strings.ToLower(firstLine(strings.TrimSpace(body), 200))
	switch {
	case strings.Contains(head, "critical"):
		return "critical"
	case strings.Contains(head, "potential issue"), strings.Contains(head, "major"):
		return "major"
	case strings.Contains(head, "nitpick"), strings.Contains(head, "trivial"):
		return "trivial"
	}
	return "minor"
}

func cleanCommentBody(body string) string {
	s := reHTMLComment.ReplaceAllString(body, "")
	s = reTags.ReplaceAllString(s, "")
	s = reBlankRuns.ReplaceAllString(strings.TrimSpace(s), "\n\n")
	return limit(s, 3000)
}

// ---- failure details ----------------------------------------------------------

var reActionsRun = regexp.MustCompile(`/actions/runs/(\d+)`)

// ciLogs saves the failed checks' logs as an artifact and returns its id.
// GitHub Actions logs come from `gh run view --log-failed`; other CI systems
// are linked.
func (c *Coordinator) ciLogs(ctx context.Context, st *model.CIStatus) string {
	var b strings.Builder
	seen := map[string]bool{}
	for _, ch := range st.Checks {
		if !ch.Required || (ch.Status != model.CICheckFailed && ch.Status != model.CICheckCancelled) {
			continue
		}
		fmt.Fprintf(&b, "==== %s: %s", checkLabel(ch), strings.ToLower(ch.Conclusion))
		if ch.Link != "" {
			fmt.Fprintf(&b, " (%s)", ch.Link)
		}
		b.WriteString("\n")
		m := reActionsRun.FindStringSubmatch(ch.Link)
		switch {
		case m != nil && seen[m[1]]:
			b.WriteString("(the log of this workflow run is above)\n\n")
		case m != nil:
			seen[m[1]] = true
			out, err := c.publishCmd(ctx, ghBin(), "run", "view", m[1], "--log-failed")
			if err != nil {
				fmt.Fprintf(&b, "could not read the log: %s\n\n", firstLine(out, 300))
				continue
			}
			if len(out) > 400<<10 {
				out = "… (earlier output omitted)\n" + out[len(out)-400<<10:]
			}
			b.WriteString(out)
			b.WriteString("\n\n")
		default:
			if ch.Description != "" {
				b.WriteString(ch.Description + "\n")
			}
			b.WriteString("The log is not available through gh; open the link above")
			if len(c.Cfg.MCPServers) > 0 {
				b.WriteString(" or read it with the team's MCP tools (for example Jenkins)")
			}
			b.WriteString(".\n\n")
		}
	}
	if b.Len() == 0 {
		return ""
	}
	a, err := c.saveNamedArtifact(c.St, "", "ci_log", fmt.Sprintf("CI log, %s attempt %d", prLabel(st), st.Attempt), st.Commit, []byte(b.String()))
	if err != nil {
		return ""
	}
	return a.ID
}

// ciFailureReport is the request of a CI fix task.
func ciFailureReport(st *model.CIStatus, log string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CI failed on the published pull request %s at commit %s (attempt %d).\n", st.PRURL, st.Commit, st.Attempt)
	var failed []string
	for _, ch := range st.Checks {
		if ch.Required && (ch.Status == model.CICheckFailed || ch.Status == model.CICheckCancelled) {
			s := fmt.Sprintf("- %s: %s", checkLabel(ch), strings.ToLower(ch.Conclusion))
			if ch.Link != "" {
				s += " — " + ch.Link
			}
			failed = append(failed, s)
		}
	}
	if len(failed) > 0 {
		b.WriteString("\n### Failed checks\n" + strings.Join(failed, "\n") + "\n")
	}
	if len(st.Comments) > 0 {
		fmt.Fprintf(&b, "\n### CodeRabbit review comments (%d)\n", len(st.Comments))
		for i, f := range st.Comments {
			loc := f.File
			if f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", f.File, f.Line)
			}
			fmt.Fprintf(&b, "%d. [%s] %s\n%s\n\n", i+1, f.Severity, loc, indent(limit(f.Text, 1500)))
		}
	}
	if strings.TrimSpace(log) != "" {
		excerpt := log
		if len(excerpt) > 6000 {
			excerpt = "…\n" + excerpt[len(excerpt)-6000:]
		}
		fmt.Fprintf(&b, "\n### End of the CI log\nThe full log is attached as a document; read it with read_document.\n```text\n%s\n```\n", excerpt)
	}
	b.WriteString("\nFix the failures on the run branch, run the relevant checks with run_check, then call submit_for_review. If a failure is unrelated to this change (a flaky test or broken CI infrastructure), say so with report_blocked instead of changing unrelated code.\n")
	return b.String()
}

func indent(s string) string {
	return "   " + strings.ReplaceAll(s, "\n", "\n   ")
}

func checkLabel(ch model.CICheck) string {
	if ch.Workflow != "" {
		return ch.Workflow + " / " + ch.Name
	}
	return ch.Name
}

func ciFailedNames(st *model.CIStatus) []string {
	var out []string
	for _, ch := range st.Checks {
		if ch.Required && (ch.Status == model.CICheckFailed || ch.Status == model.CICheckCancelled) {
			out = append(out, ch.Name)
		}
	}
	return out
}

// ciFailureList names what failed: checks, then CodeRabbit's comments.
func ciFailureList(st *model.CIStatus) string {
	parts := ciFailedNames(st)
	if len(parts) > 4 {
		parts = append(parts[:4], fmt.Sprintf("%d more", len(parts)-4))
	}
	if n := len(st.Comments); n > 0 {
		parts = append(parts, fmt.Sprintf("%d CodeRabbit comment(s)", n))
	}
	if len(parts) == 0 {
		return "no details"
	}
	return strings.Join(parts, ", ")
}

// ciOutcome describes a finished CI watch for the run's status reason.
func ciOutcome(st *model.CIStatus) string {
	passed, _, _, total := st.Counts()
	switch st.State {
	case model.CIPassed:
		s := fmt.Sprintf("CI passed (%d of %d checks)", passed, total)
		if st.CodeRabbit == "reviewed" {
			s += ", no CodeRabbit comments"
		}
		return s
	case model.CIFailed:
		return "CI failed: " + ciFailureList(st)
	case model.CINoChecks:
		return "no CI checks reported"
	case model.CITimedOut:
		return "CI still running when crew stopped watching"
	case model.CIMerged:
		return "the pull request was merged"
	case model.CIClosed:
		return "the pull request was closed"
	case model.CISuperseded:
		return "the branch moved on, so crew stopped watching CI"
	case model.CIError:
		return "CI status unknown: " + st.Error
	}
	return st.State
}

// ciProgress is the one-line summary of a CI status.
func ciProgress(st *model.CIStatus) string {
	if st.Done() {
		return ciOutcome(st) + " on " + prLabel(st)
	}
	passed, failed, pending, total := st.Counts()
	if total == 0 {
		if st.CodeRabbit != "" && st.CodeRabbit != "reviewed" {
			return "waiting for CodeRabbit's review of " + prLabel(st)
		}
		return "waiting for CI checks on " + prLabel(st)
	}
	s := fmt.Sprintf("CI on %s: %d of %d checks passed", prLabel(st), passed, total)
	if failed > 0 {
		s += fmt.Sprintf(", %d failed", failed)
	}
	if pending > 0 {
		s += fmt.Sprintf(", %d running", pending)
	} else if st.CodeRabbit != "" && st.CodeRabbit != "reviewed" {
		s += "; waiting for CodeRabbit"
	}
	return s
}

func ciDigest(st *model.CIStatus) string {
	var b strings.Builder
	b.WriteString(st.State + "|" + st.CodeRabbit + "|" + st.Error + "|" + strconv.Itoa(len(st.Comments)))
	for _, ch := range st.Checks {
		b.WriteString("|" + ch.Workflow + "/" + ch.Name + "=" + ch.Status)
	}
	return b.String()
}

var rePRNumber = regexp.MustCompile(`/pull/(\d+)`)

func prNumber(url string) int {
	if m := rePRNumber.FindStringSubmatch(url); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

func prLabel(st *model.CIStatus) string {
	if st.PR > 0 {
		return fmt.Sprintf("PR #%d", st.PR)
	}
	return "the pull request"
}
