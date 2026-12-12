package coord

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"crew/internal/model"
	"crew/internal/store"
)

// Snapshot is the full current state of a run for clients.
type Snapshot struct {
	Run        *model.Run        `json:"run"`
	Agents     []*model.Agent    `json:"agents"`
	Tasks      []*model.Task     `json:"tasks"`
	Questions  []*model.Question `json:"questions"`
	Approvals  []*model.Approval `json:"approvals"`
	Plans      []*model.Plan     `json:"plans"`
	Checks     []*model.Check    `json:"checks"`
	Reviews    []*model.Review   `json:"reviews"`
	CI         *model.CIStatus   `json:"ci,omitempty"`
	LastSeq    int64             `json:"last_seq"`
	ActiveOps  int               `json:"active_operations"`
	Limits     map[string]any    `json:"limits"`
	DataPolicy string            `json:"data_policy"`
	ExecMode   string            `json:"execution_mode"`
	Now        time.Time         `json:"now"`
	// ElapsedMS is the time limits.max_run_minutes counts (see
	// model.Run.Elapsed): paused and waiting time are left out.
	ElapsedMS int64 `json:"elapsed_ms"`
	// Apply: a finished run's approved work and whether the operator's
	// repository has it.
	Apply *ApplyState `json:"apply,omitempty"`
	// Conversation is a session's messages to and from the human, oldest
	// first (the latest 400).
	Conversation []*model.Message `json:"conversation,omitempty"`
}

// BuildSnapshot reads the current state of a run from the store.
func BuildSnapshot(q *store.Q, runID string) (*Snapshot, error) {
	s := &Snapshot{Now: time.Now().UTC()}
	var err error
	if s.Run, err = q.GetRun(runID); err != nil {
		return nil, err
	}
	s.LastSeq, _ = q.LastEventSeq(runID)
	s.Agents, _ = q.ListAgents(runID)
	s.Tasks, _ = q.ListTasks(runID)
	s.Questions, _ = q.ListQuestions(runID, true)
	s.Approvals, _ = q.ListApprovals(runID, true)
	s.Plans, _ = q.ListPlans(runID)
	s.Checks, _ = q.ListChecks(runID)
	s.Reviews, _ = q.ListReviews(runID)
	s.CI = LatestCI(q, runID)
	s.Apply = LatestApply(q, s.Run, s.Tasks)
	if s.Run.IsSession() {
		if msgs, err := q.ListRunMessages(runID); err == nil {
			for _, m := range msgs {
				if m.Recipient == model.HumanName || m.Sender == model.HumanName {
					s.Conversation = append(s.Conversation, m)
				}
			}
			if n := len(s.Conversation); n > 400 {
				s.Conversation = s.Conversation[n-400:]
			}
		}
	}
	var cfg struct {
		DataPolicy string `json:"data_policy"`
		Execution  struct {
			Mode string `json:"mode"`
		} `json:"execution"`
		Limits map[string]any `json:"limits"`
	}
	_ = json.Unmarshal(s.Run.ConfigJSON, &cfg)
	s.DataPolicy, s.ExecMode, s.Limits = cfg.DataPolicy, cfg.Execution.Mode, cfg.Limits
	s.ElapsedMS = s.Run.Elapsed(s.Now).Milliseconds()
	s.Run.ConfigJSON = nil
	return s, nil
}

// Snapshot returns the coordinator's current state.
func (c *Coordinator) Snapshot() (*Snapshot, error) {
	s, err := BuildSnapshot(&c.St.Q, c.RunID)
	if err == nil {
		s.ActiveOps = c.ActiveOperations()
	}
	return s, err
}

// DiffView describes a diff and the revision it was taken from.
type DiffView struct {
	Label    string `json:"label"`
	Revision string `json:"revision"`
	Diff     string `json:"diff"`
}

// Diff returns the candidate diff for a task, or the live workspace diff
// when no candidate exists yet.
func (c *Coordinator) Diff(ctx context.Context, taskRef string) (*DiffView, error) {
	var task *model.Task
	if taskRef != "" {
		t, err := c.St.FindTask(c.RunID, taskRef)
		if err != nil {
			return nil, err
		}
		task = t
	}
	ws := c.TaskWS(task)
	if task != nil && task.CandidateCommit != "" {
		d, err := ws.Diff(ctx, c.diffBase(ctx, task, task.CandidateCommit), task.CandidateCommit)
		if err != nil {
			return nil, err
		}
		return &DiffView{Label: "candidate commit (revision " + itoa(task.Revision) + ")", Revision: task.CandidateCommit, Diff: c.Red.String(d)}, nil
	}
	if _, err := ws.Head(ctx); err != nil {
		ws = c.WS // a part not started yet has no copy
	}
	head, _ := ws.Head(ctx)
	d, err := ws.WorkspaceDiff(ctx)
	if err != nil {
		return nil, err
	}
	label := "workspace snapshot"
	if dirty, _ := ws.Dirty(ctx); dirty {
		label += " (includes uncommitted changes)"
	}
	return &DiffView{Label: label, Revision: head, Diff: c.Red.String(d)}, nil
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Export is the machine-readable record of a run.
type Export struct {
	SchemaVersion int                     `json:"schema_version"`
	ExportedAt    time.Time               `json:"exported_at"`
	Run           *model.Run              `json:"run"`
	Agents        []*model.Agent          `json:"agents"`
	Tasks         []*model.Task           `json:"tasks"`
	Messages      []*model.Message        `json:"messages"`
	Questions     []*model.Question       `json:"questions"`
	Approvals     []*model.Approval       `json:"approvals"`
	Plans         []*model.Plan           `json:"plans"`
	Reviews       []*model.Review         `json:"reviews"`
	Checks        []*ExportCheck          `json:"checks"`
	Artifacts     []*model.Artifact       `json:"artifacts"`
	Turns         []*model.Turn           `json:"turns"`
	External      []*model.ExternalAction `json:"external_actions"`
	Events        []*model.Event          `json:"events"`
}

// ExportCheck includes a check's recorded output for revision-linked
// evidence.
type ExportCheck struct {
	*model.Check
	Output string `json:"output,omitempty"`
}

// BuildExport collects every record of a run. The caller redacts the result.
func BuildExport(q *store.Q, runID string) (*Export, error) {
	e := &Export{SchemaVersion: model.SchemaVersion, ExportedAt: time.Now().UTC()}
	var err error
	if e.Run, err = q.GetRun(runID); err != nil {
		return nil, err
	}
	e.Agents, _ = q.ListAgents(runID)
	e.Tasks, _ = q.ListTasks(runID)
	e.Messages, _ = q.ListRunMessages(runID)
	e.Questions, _ = q.ListQuestions(runID, false)
	e.Approvals, _ = q.ListApprovals(runID, false)
	e.Plans, _ = q.ListPlans(runID)
	e.Reviews, _ = q.ListReviews(runID)
	e.Artifacts, _ = q.ListArtifacts(runID)
	e.Turns, _ = q.ListTurns(runID, "")
	e.External, _ = q.ListExternal(runID)
	checks, _ := q.ListChecks(runID)
	for _, ch := range checks {
		ec := &ExportCheck{Check: ch}
		if ch.OutputID != "" {
			if a, err := q.GetArtifact(ch.OutputID); err == nil {
				if b, err := os.ReadFile(a.Path); err == nil {
					if len(b) > 64<<10 {
						b = append(b[:64<<10], []byte("\n… (truncated in export; see artifact)")...)
					}
					ec.Output = string(b)
				}
			}
		}
		e.Checks = append(e.Checks, ec)
	}
	var cursor int64
	for {
		evs, err := q.EventsAfter(runID, cursor, "", 1000)
		if err != nil || len(evs) == 0 {
			break
		}
		e.Events = append(e.Events, evs...)
		cursor = evs[len(evs)-1].Seq
	}
	return e, nil
}
