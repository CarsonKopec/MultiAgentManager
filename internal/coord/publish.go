package coord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"crew/internal/execm"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/workspace"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// Publish pushes the reviewed branch and opens a draft pull request. Every
// step is recorded as an external action and reconciled against the remote
// before it is repeated, so restarts never duplicate pushes or PRs.
func (c *Coordinator) Publish(ctx context.Context, approvalID string) {
	c.pubLock.Lock()
	defer c.pubLock.Unlock()
	fail := func(status, reason string) {
		_ = c.Update(func(t *Txn) error {
			t.Emit(model.EvExternal, "", "", "coordinator", "publication blocked: "+reason, map[string]any{"status": status, "reason": reason})
			run, err := t.GetRun(c.RunID)
			if err != nil || run.Status.Terminal() {
				return err
			}
			return t.SetRunStatus(c.RunID, model.RunBlocked, "publication blocked: "+reason)
		})
	}
	ap, err := c.St.GetApproval(approvalID)
	if err != nil || ap.Status != model.ApprovalApproved || ap.Kind != model.ApprovePublish {
		fail("invalid", "publication approval is missing or not approved")
		return
	}
	var args struct {
		Remote string `json:"remote"`
		Branch string `json:"branch"`
		Base   string `json:"base"`
		Title  string `json:"title"`
	}
	_ = json.Unmarshal(ap.Args, &args)
	// Policy is checked again immediately before execution.
	if c.Cfg.DataPolicy == "local_only" {
		fail("denied", "data policy local_only forbids publication")
		return
	}
	if !c.Cfg.Workflow.DraftPullRequest {
		fail("denied", "workflow.draft_pull_request is disabled")
		return
	}
	head, _ := c.WS.Head(ctx)
	if dirty, _ := c.WS.Dirty(ctx); dirty || head != ap.Revision {
		fail("stale", fmt.Sprintf("branch head %s or workspace changed after the approved revision %s; a new review is required", short(head), short(ap.Revision)))
		return
	}
	if args.Branch != c.Branch || args.Remote == "" {
		fail("invalid", "approval does not match the run branch or remote")
		return
	}
	if _, err := workspace.RemoteURL(ctx, c.Repo, args.Remote); err != nil {
		fail("failed", fmt.Sprintf("remote %q is not configured: %v", args.Remote, err))
		return
	}

	// Step 1: push, reconciled with ls-remote.
	pushReq, _ := json.Marshal(map[string]any{"approval_id": approvalID, "remote": args.Remote, "branch": args.Branch, "commit": ap.Revision})
	push, err := c.St.UpsertExternal(&model.ExternalAction{ID: ids.New("ext"), RunID: c.RunID, Kind: "push",
		IdempotencyKey: ids.Hash(c.RunID, "push", args.Branch, ap.Revision), Status: "pending", Request: pushReq})
	if err != nil {
		fail("failed", err.Error())
		return
	}
	if push.Status != "succeeded" {
		remoteHead := c.remoteHead(ctx, args.Remote, args.Branch)
		if remoteHead == ap.Revision {
			c.recordExternal(push, "succeeded", "remote already at "+short(remoteHead)+" (reconciled)")
		} else {
			c.recordExternal(push, "in_progress", "pushing")
			out, err := c.publishCmd(ctx, "git", "push", args.Remote, fmt.Sprintf("%s:refs/heads/%s", ap.Revision, args.Branch))
			if err != nil {
				if c.remoteHead(ctx, args.Remote, args.Branch) == ap.Revision {
					c.recordExternal(push, "succeeded", "push reported an error but the remote has the commit: "+out)
				} else {
					c.recordExternal(push, "failed", out)
					fail("failed", "push failed: "+firstLine(out, 200))
					return
				}
			} else {
				c.recordExternal(push, "succeeded", "pushed "+short(ap.Revision))
			}
		}
	}

	// Step 2: draft PR, reconciled by searching for an existing PR on the head branch.
	prReq, _ := json.Marshal(map[string]any{"approval_id": approvalID, "branch": args.Branch, "base": args.Base, "title": args.Title})
	pr, err := c.St.UpsertExternal(&model.ExternalAction{ID: ids.New("ext"), RunID: c.RunID, Kind: "pull_request",
		IdempotencyKey: ids.Hash(c.RunID, "pr", args.Branch), Status: "pending", Request: prReq})
	if err != nil {
		fail("failed", err.Error())
		return
	}
	url := ""
	if pr.Status == "succeeded" && strings.HasPrefix(pr.Result, "http") {
		url = pr.Result
	} else if existing := c.findPR(ctx, args.Branch); existing != "" {
		url = existing
		c.recordExternal(pr, "succeeded", url)
	} else {
		c.recordExternal(pr, "in_progress", "creating draft pull request")
		body := c.prBody(ap.Revision)
		ghArgs := []string{"pr", "create", "--draft", "--head", args.Branch, "--title", args.Title, "--body", body}
		if args.Base != "" {
			ghArgs = append(ghArgs, "--base", args.Base)
		}
		out, err := c.publishCmd(ctx, ghBin(), ghArgs...)
		if err != nil {
			if existing := c.findPR(ctx, args.Branch); existing != "" {
				url = existing
				c.recordExternal(pr, "succeeded", url)
			} else {
				c.recordExternal(pr, "uncertain", out)
				fail("uncertain", "draft PR creation failed or is uncertain: "+firstLine(out, 200))
				return
			}
		} else {
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "http") {
					url = strings.TrimSpace(line)
				}
			}
			c.recordExternal(pr, "succeeded", url)
		}
	}
	_ = c.Update(func(t *Txn) error {
		if err := t.SetRunPR(c.RunID, url); err != nil {
			return err
		}
		t.Emit(model.EvExternal, "", "", "coordinator", "draft pull request: "+url, map[string]any{"url": url, "commit": ap.Revision})
		if c.Cfg.Workflow.Watching() {
			return t.startCI(url, ap.Revision)
		}
		return t.finishRun(model.RunCompleted, "completed; draft pull request "+url)
	})
}

func (c *Coordinator) recordExternal(x *model.ExternalAction, status, result string) {
	result = c.Red.String(result)
	_ = c.Update(func(t *Txn) error {
		if err := t.SetExternalStatus(x.ID, status, result); err != nil {
			return err
		}
		t.Emit(model.EvExternal, "", "", "coordinator", fmt.Sprintf("%s %s: %s", x.Kind, status, firstLine(result, 160)),
			map[string]any{"id": x.ID, "kind": x.Kind, "status": status})
		return nil
	})
	x.Status, x.Result = status, result
}

// publishCmd runs git/gh with the narrowly scoped publishing credential.
// Agents never receive this credential.
func (c *Coordinator) publishCmd(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = c.Repo
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	// The runner has no console: without this every gh or git call (the CI
	// watcher polls) would open a console window on Windows.
	execm.Background(cmd)
	if env := c.Cfg.Publish.TokenEnv; env != "" {
		if v := os.Getenv(env); v != "" {
			cmd.Env = append(cmd.Env, "GH_TOKEN="+v)
			c.Red.Add(v)
		}
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return c.Red.String(strings.TrimSpace(out.String())), err
}

func (c *Coordinator) remoteHead(ctx context.Context, remote, branch string) string {
	out, err := c.publishCmd(ctx, "git", "ls-remote", remote, "refs/heads/"+branch)
	if err != nil {
		return ""
	}
	if f := strings.Fields(out); len(f) > 0 {
		return f[0]
	}
	return ""
}

func (c *Coordinator) findPR(ctx context.Context, branch string) string {
	out, err := c.publishCmd(ctx, ghBin(), "pr", "list", "--head", branch, "--state", "all", "--json", "url", "--limit", "1")
	if err != nil {
		return ""
	}
	var prs []struct {
		URL string `json:"url"`
	}
	if json.Unmarshal([]byte(out), &prs) == nil && len(prs) > 0 {
		return prs[0].URL
	}
	return ""
}

func (c *Coordinator) prBody(revision string) string {
	var b strings.Builder
	run, _ := c.St.GetRun(c.RunID)
	if run != nil {
		fmt.Fprintf(&b, "## Goal\n%s\n\n", run.Goal)
	}
	if p, _ := c.St.ApprovedPlan(c.RunID); p != nil {
		fmt.Fprintf(&b, "## Plan v%d\n%s\n\n### Acceptance criteria\n", p.Version, p.Summary)
		for _, cr := range p.Criteria {
			fmt.Fprintf(&b, "- %s\n", cr)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "## Evidence for %s\n", revision)
	reviews, _ := c.St.ListReviews(c.RunID)
	for _, r := range reviews {
		if r.Revision == revision {
			fmt.Fprintf(&b, "- Review by %s: **%s** — %s\n", r.Reviewer, r.Verdict, firstLine(r.Summary, 300))
		}
	}
	checks, _ := c.St.ListChecks(c.RunID)
	for _, ch := range checks {
		if ch.Revision == revision {
			fmt.Fprintf(&b, "- Check `%s`: %s (%s, %dms)\n", ch.Command, ch.Status, ch.Environment, ch.DurationMS)
		}
	}
	fmt.Fprintf(&b, "\n_Opened as a draft by crew run %s._\n", c.RunID)
	return c.Red.String(b.String())
}
