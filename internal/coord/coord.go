// Package coord is the run coordinator: it owns task transitions, message
// delivery, approvals, policy enforcement and the workflow gates. All
// mutations are serialized and committed together with their events.
package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"crew/internal/config"
	"crew/internal/events"
	"crew/internal/ids"
	"crew/internal/integrations"
	"crew/internal/model"
	"crew/internal/redact"
	"crew/internal/store"
	"crew/internal/workspace"
)

// Coordinator is the single authoritative coordinator for one run.
type Coordinator struct {
	St       *store.Store
	RunID    string
	Cfg      *config.Team
	Bus      *events.Bus
	Red      *redact.Redactor
	WS       *workspace.Manager
	RunDir   string
	Instance string
	Repo     string
	Base     string
	Branch   string
	// lead is the supervisor a session talks with; empty for a run.
	lead string
	// Ext holds the external MCP servers; nil when the team lists none.
	Ext *integrations.Manager

	mu     sync.Mutex
	wakeFn func()

	checksMu sync.Mutex
	checks   map[string]context.CancelFunc // running check/command operations

	approvalWaitMu sync.Mutex
	approvalWait   map[string]chan struct{}

	pubLock sync.Mutex // serializes publication attempts

	ciMu     sync.Mutex  // one CI watcher at a time
	ciActive atomic.Bool // a CI watcher is running

	applyMu     sync.Mutex // one merge into the operator's repository at a time
	integrateMu sync.Mutex // one change to the run worktree's branch at a time (parallel parts)
}

// New builds a coordinator for a run loaded from the store.
func New(st *store.Store, run *model.Run, cfg *config.Team, bus *events.Bus, red *redact.Redactor, runDir, instance string) *Coordinator {
	c := &Coordinator{
		St: st, RunID: run.ID, Cfg: cfg, Bus: bus, Red: red, RunDir: runDir, Instance: instance,
		Repo: run.RepoPath, Base: run.BaseCommit, Branch: run.Branch, lead: run.SessionLead(),
		checks:       map[string]context.CancelFunc{},
		approvalWait: map[string]chan struct{}{},
	}
	c.WS = workspace.New(run.RepoPath, runDir, run.Branch, run.WorktreePath, run.BaseCommit)
	return c
}

// SetWake registers the scheduler's wake function.
func (c *Coordinator) SetWake(fn func()) { c.wakeFn = fn }

func (c *Coordinator) wake() {
	if c.wakeFn != nil {
		c.wakeFn()
	}
}

// Txn is a coordinator transaction that collects events for publication
// after commit.
type Txn struct {
	*store.Tx
	c      *Coordinator
	events []*model.Event
	after  []func()
}

// Update runs fn under the coordinator lock in one database transaction.
// Events are published only after a successful commit.
func (c *Coordinator) Update(fn func(t *Txn) error) error {
	c.mu.Lock()
	var evs []*model.Event
	var after []func()
	err := c.St.Tx(func(tx *store.Tx) error {
		t := &Txn{Tx: tx, c: c}
		if err := fn(t); err != nil {
			return err
		}
		evs, after = t.events, t.after
		return nil
	})
	c.mu.Unlock()
	if err != nil {
		return err
	}
	for _, e := range evs {
		c.Bus.Publish(e)
	}
	for _, f := range after {
		f()
	}
	c.wake()
	return nil
}

// After schedules fn to run after the transaction commits.
func (t *Txn) After(fn func()) { t.after = append(t.after, fn) }

// Emit records an event inside the transaction. Text is redacted before it
// is persisted.
func (t *Txn) Emit(typ, taskID, agentID, actor, summary string, payload any) {
	e := &model.Event{RunID: t.c.RunID, Type: typ, TaskID: taskID, AgentID: agentID, Actor: actor,
		Summary: t.c.Red.String(summary), CreatedAt: time.Now().UTC()}
	if payload != nil {
		if b, err := json.Marshal(payload); err == nil {
			e.Payload = json.RawMessage(t.c.Red.Bytes(b))
		}
	}
	if err := t.InsertEvent(e); err == nil {
		t.events = append(t.events, e)
	}
}

// Transition validates and records a task state change.
func (t *Txn) Transition(task *model.Task, to model.TaskState, reason, actor string) error {
	if task.State == to {
		if reason != "" && task.StateReason != reason {
			task.StateReason = reason
			return t.UpdateTask(task)
		}
		return nil
	}
	if !model.CanTransition(task.State, to) {
		return &model.ErrTransition{TaskID: task.ID, From: task.State, To: to}
	}
	from := task.State
	task.State = to
	task.StateReason = reason
	if to != model.TaskRunning {
		task.LeaseOwner = ""
		task.LeaseExpires = nil
	}
	if err := t.UpdateTask(task); err != nil {
		return err
	}
	summary := fmt.Sprintf("#%d %s: %s → %s", task.Seq, task.Kind, from.Label(), to.Label())
	if reason != "" {
		summary += " (" + reason + ")"
	}
	t.Emit(model.EvTaskTransition, task.ID, task.OwnerAgentID, actor, summary,
		map[string]any{"from": from, "to": to, "reason": reason, "version": task.Version})
	return nil
}

// SetAgentState records an agent state change with an event.
func (t *Txn) SetAgentState(a *model.Agent, st model.AgentState, reason, task string) error {
	if a.State == st && a.StateReason == reason && a.CurrentTask == task {
		return nil
	}
	a.State, a.StateReason, a.CurrentTask = st, reason, task
	if err := t.Tx.SetAgentState(a.ID, st, reason, task); err != nil {
		return err
	}
	t.Emit(model.EvAgentState, task, a.ID, a.Name, fmt.Sprintf("%s is %s", a.Name, st), map[string]any{"state": st, "reason": reason})
	return nil
}

// ---- lookups ------------------------------------------------------------

// Agent returns an agent by name.
func (c *Coordinator) Agent(name string) (*model.Agent, error) {
	a, err := c.St.GetAgentByName(c.RunID, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("unknown agent %q", name)
	}
	return a, err
}

// AgentName returns a display name for an agent id.
func (c *Coordinator) AgentName(id string) string {
	if id == "" {
		return ""
	}
	if a, err := c.St.GetAgent(id); err == nil {
		return a.Name
	}
	return id
}

// AgentCfg returns the pinned configuration for an agent.
func (c *Coordinator) AgentCfg(name string) *config.Agent {
	return c.Cfg.Agents[name]
}

// FirstAgent returns the first agent with a role.
func (c *Coordinator) FirstAgent(role string) (*model.Agent, error) {
	names := c.Cfg.AgentsByRole(role)
	if len(names) == 0 {
		return nil, fmt.Errorf("no %s agent configured", role)
	}
	return c.Agent(names[0])
}

// Run returns the current run record.
func (c *Coordinator) Run() (*model.Run, error) { return c.St.GetRun(c.RunID) }

// ArtifactsDir is where large artifacts are stored.
func (c *Coordinator) ArtifactsDir() string { return filepath.Join(c.RunDir, "artifacts") }

// SaveArtifact writes content to the managed artifact directory and records
// it with a stable id and hash. Content is redacted first.
func (t *Txn) SaveArtifact(taskID, kind, revision string, content []byte) (*model.Artifact, error) {
	return t.c.saveArtifact(t.Tx, taskID, kind, revision, content)
}

func (c *Coordinator) saveArtifact(q interface{ InsertArtifact(*model.Artifact) error }, taskID, kind, revision string, content []byte) (*model.Artifact, error) {
	return c.saveNamedArtifact(q, taskID, kind, "", revision, content)
}

func (c *Coordinator) saveNamedArtifact(q interface{ InsertArtifact(*model.Artifact) error }, taskID, kind, name, revision string, content []byte) (*model.Artifact, error) {
	a, err := WriteArtifact(c.RunDir, c.RunID, taskID, kind, name, revision, c.Red.Bytes(content))
	if err != nil {
		return nil, err
	}
	return a, q.InsertArtifact(a)
}

// WriteArtifact stores content under the run's artifact directory and returns
// the record to insert. Callers redact the content first.
func WriteArtifact(runDir, runID, taskID, kind, name, revision string, content []byte) (*model.Artifact, error) {
	id := ids.New("art")
	dir := filepath.Join(runDir, "artifacts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, id+".txt")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		return nil, err
	}
	return &model.Artifact{ID: id, RunID: runID, TaskID: taskID, Kind: kind, Name: name, Path: path, SHA256: sha(content),
		Size: int64(len(content)), Revision: revision, CreatedAt: time.Now().UTC()}, nil
}

// ReadArtifact returns a page of an artifact's content.
func (c *Coordinator) ReadArtifact(id string, offset, limit int) (string, int64, error) {
	a, err := c.St.GetArtifact(id)
	if err != nil {
		return "", 0, err
	}
	if a.RunID != c.RunID {
		return "", 0, fmt.Errorf("artifact %s belongs to another run", id)
	}
	f, err := os.Open(a.Path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	if limit <= 0 || limit > 1<<20 {
		limit = 64 << 10
	}
	buf := make([]byte, limit)
	n, _ := f.ReadAt(buf, int64(offset))
	return string(buf[:n]), a.Size, nil
}

// LogEvent records a free-form event outside other mutations.
func (c *Coordinator) LogEvent(typ, taskID, agentID, actor, summary string, payload any) {
	_ = c.Update(func(t *Txn) error {
		t.Emit(typ, taskID, agentID, actor, summary, payload)
		return nil
	})
}

// agentName resolves an agent id inside a transaction. Never call c.St from
// inside Update: the store has a single connection held by the transaction.
func (t *Txn) agentName(id string) string {
	if id == "" {
		return ""
	}
	if a, err := t.GetAgent(id); err == nil {
		return a.Name
	}
	return id
}
