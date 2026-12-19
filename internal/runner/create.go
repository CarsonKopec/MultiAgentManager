package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/docref"
	"crew/internal/ids"
	"crew/internal/model"
	"crew/internal/redact"
	"crew/internal/store"
	"crew/internal/workspace"
)

// CreateOptions describe a new run.
type CreateOptions struct {
	Repo     string
	Goal     string
	IssueRef string
	BaseRef  string
	Team     *config.Team
	// Documents are files referenced in the goal with @path; every agent
	// sees them as part of the request.
	Documents []docref.Doc
	// Source labels a run that was not started by hand, such as
	// "automation:marketing".
	Source string
	// Planner names the planner agent that gets the first task. Empty: the
	// first planner that is not the agent answering the human's questions.
	Planner string
	// Session makes the run a session with the Planner supervisor: a
	// conversation with no plan task; Goal, if any, is its title. The
	// human's messages start the work (see model.SessionPrefix).
	Session bool
	// InTx runs inside the transaction that records the run, so a caller can
	// tie the run to its own records atomically. An error cancels the run.
	InTx func(tx *store.Tx, run *model.Run) error
}

// Created is the result of CreateRun.
type Created struct {
	Run      *model.Run
	Warnings []string
}

// CreateRun validates inputs, prepares the worktree and records a durable
// run with its agents and root planning task before any work is dispatched.
func CreateRun(ctx context.Context, st *store.Store, home string, opt CreateOptions) (*Created, error) {
	if strings.TrimSpace(opt.Goal) == "" && !opt.Session {
		return nil, fmt.Errorf("a task description or issue is required")
	}
	if err := opt.Team.Validate(); err != nil {
		return nil, err
	}
	if opt.Planner != "" {
		if a := opt.Team.Agents[opt.Planner]; a == nil || a.Role != config.RoleSupervisor || a.Permissions != config.PermPlan {
			return nil, fmt.Errorf("supervisor %q is not a supervisor with the plan profile in the team", opt.Planner)
		}
	}
	if opt.Session {
		if opt.Planner == "" {
			opt.Planner = opt.Team.DefaultPlanner()
		}
		if opt.Planner == "" {
			return nil, fmt.Errorf("a session needs a supervisor with the plan profile; the team has none")
		}
		if strings.TrimSpace(opt.Goal) == "" {
			opt.Goal = "Session with " + opt.Planner
		}
		opt.Source = model.SessionPrefix + opt.Planner
	}
	runID := ids.Run()
	dir := RunDir(home, runID)
	prep, err := workspace.Prepare(ctx, opt.Repo, runID, dir, opt.BaseRef)
	if err != nil {
		return nil, err
	}
	snap, hash, err := opt.Team.Snapshot()
	if err != nil {
		return nil, err
	}
	run := &model.Run{ID: runID, Status: model.RunCreated, Goal: opt.Goal, IssueRef: opt.IssueRef, RepoPath: prep.Repo,
		BaseCommit: prep.Base, Branch: prep.Branch, WorktreePath: prep.Worktree, DataPolicy: opt.Team.DataPolicy,
		ConfigJSON: snap, ConfigHash: hash, CreatedAt: time.Now().UTC(), Source: opt.Source}
	err = st.Tx(func(tx *store.Tx) error {
		if err := tx.InsertRun(run); err != nil {
			return err
		}
		var planner, fallback *model.Agent
		for _, name := range opt.Team.AgentOrder {
			a := opt.Team.Agents[name]
			ag := &model.Agent{ID: ids.New("ag"), RunID: runID, Name: name, Role: a.Role, Backend: a.Backend, Model: a.Model,
				Endpoint: a.Endpoint, Location: opt.Team.AgentLocation(name), Permissions: a.Permissions, State: model.AgentIdle}
			if err := tx.InsertAgent(ag); err != nil {
				return err
			}
			if a.Role != config.RoleSupervisor {
				continue
			}
			if fallback == nil {
				fallback = ag
			}
			want := opt.Planner
			if want == "" {
				want = opt.Team.DefaultPlanner()
			}
			if name == want {
				planner = ag
			}
		}
		if planner == nil {
			planner = fallback
		}
		if opt.Session {
			// A session waits for the human's first message.
			if err := tx.InsertEvent(&model.Event{RunID: runID, Type: model.EvRunCreated, AgentID: planner.ID, Actor: "human",
				Summary: fmt.Sprintf("session with %s created on %s from %s", planner.Name, prep.Branch, prep.Base[:10]), CreatedAt: time.Now().UTC()}); err != nil {
				return err
			}
			for _, w := range prep.Warnings {
				if err := tx.InsertEvent(&model.Event{RunID: runID, Type: model.EvWorkspace, Actor: "coordinator", Summary: w, CreatedAt: time.Now().UTC()}); err != nil {
					return err
				}
			}
			if err := attachSkills(tx, dir, runID, opt.Team.Skills); err != nil {
				return err
			}
			if opt.InTx != nil {
				return opt.InTx(tx, run)
			}
			return nil
		}
		task := &model.Task{ID: ids.New("t"), RunID: runID, Seq: 1, Kind: model.KindPlan, Title: "Plan: " + firstLine(opt.Goal, 80),
			Description: opt.Goal, State: model.TaskQueued, OwnerAgentID: planner.ID}
		if err := tx.InsertTask(task); err != nil {
			return err
		}
		if err := tx.InsertAssignment(ids.New("asg"), runID, task.ID, planner.ID, "run created", "human"); err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, ev := range []*model.Event{
			{RunID: runID, Type: model.EvRunCreated, Actor: "human", Summary: fmt.Sprintf("run created on %s from %s", prep.Branch, prep.Base[:10]) + sourceNote(opt.Source), CreatedAt: now},
			{RunID: runID, Type: model.EvTaskCreated, TaskID: task.ID, AgentID: planner.ID, Actor: "human", Summary: fmt.Sprintf("#1 plan created for %s", planner.Name), CreatedAt: now},
		} {
			if err := tx.InsertEvent(ev); err != nil {
				return err
			}
		}
		for _, w := range prep.Warnings {
			if err := tx.InsertEvent(&model.Event{RunID: runID, Type: model.EvWorkspace, Actor: "coordinator", Summary: w, CreatedAt: now}); err != nil {
				return err
			}
		}
		red := redact.New()
		for _, d := range opt.Documents {
			a, err := coord.WriteArtifact(dir, runID, "", coord.DocumentKind, d.Name, "", red.Bytes([]byte(d.Content)))
			if err != nil {
				return err
			}
			if err := tx.InsertArtifact(a); err != nil {
				return err
			}
			payload, _ := json.Marshal(map[string]any{"artifact": a.ID, "name": d.Name, "size": a.Size})
			if err := tx.InsertEvent(&model.Event{RunID: runID, Type: model.EvDocument, TaskID: task.ID, Actor: "human",
				Summary: fmt.Sprintf("document %s attached to the run (%s)", d.Name, docref.Size(int(a.Size))), Payload: payload, CreatedAt: now}); err != nil {
				return err
			}
		}
		if err := attachSkills(tx, dir, runID, opt.Team.Skills); err != nil {
			return err
		}
		if opt.InTx != nil {
			return opt.InTx(tx, run)
		}
		return nil
	})
	if err != nil {
		workspace.New(prep.Repo, dir, prep.Branch, prep.Worktree, prep.Base).Remove(ctx, prep.Worktree)
		_, _ = workspace.Git(ctx, prep.Repo, "branch", "-D", prep.Branch)
		_ = os.RemoveAll(dir) // nothing refers to this run
		return nil, err
	}
	if _, err := ClientToken(dir); err != nil {
		return nil, err
	}
	return &Created{Run: run, Warnings: prep.Warnings}, nil
}

// attachSkills saves the Agent Skill files of the team's plugins with the
// run, as it saves documents, so the agents each skill names read the text
// the team was loaded with for the whole run.
func attachSkills(tx *store.Tx, dir, runID string, skills []*config.Skill) error {
	red := redact.New()
	now := time.Now().UTC()
	for _, s := range skills {
		if s == nil || s.Content == "" {
			continue
		}
		a, err := coord.WriteArtifact(dir, runID, "", coord.SkillKind, s.Name, "", red.Bytes([]byte(s.Content)))
		if err != nil {
			return err
		}
		if err := tx.InsertArtifact(a); err != nil {
			return err
		}
		if s.Resource {
			continue // counted with its skill
		}
		who := "every agent"
		if len(s.Agents) > 0 {
			who = strings.Join(s.Agents, ", ")
		}
		files := ""
		switch n := skillFileCount(skills, s); {
		case n == 1:
			files = ", with 1 file it refers to"
		case n > 1:
			files = fmt.Sprintf(", with %d files it refers to", n)
		}
		payload, _ := json.Marshal(map[string]any{"artifact": a.ID, "name": s.Name, "size": a.Size, "plugin": s.Plugin, "agents": s.Agents})
		if err := tx.InsertEvent(&model.Event{RunID: runID, Type: model.EvDocument, Actor: "coordinator",
			Summary: fmt.Sprintf("skill %s from the %s plugin attached for %s (%s%s)", s.Name, s.Plugin, who, docref.Size(int(a.Size)), files), Payload: payload, CreatedAt: now}); err != nil {
			return err
		}
	}
	return nil
}

// skillFileCount counts the files that come with a skill: those in its folder.
func skillFileCount(skills []*config.Skill, skill *config.Skill) int {
	dir := path.Dir(skill.Name) + "/"
	n := 0
	for _, s := range skills {
		if s != nil && s.Resource && s.Plugin == skill.Plugin && strings.HasPrefix(s.Name, dir) {
			n++
		}
	}
	return n
}

func sourceNote(source string) string {
	if source == "" {
		return ""
	}
	return " (started by " + source + ")"
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len([]rune(s)) > n {
		s = string([]rune(s)[:n-1]) + "…"
	}
	return s
}
