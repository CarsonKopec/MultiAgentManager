// Package model defines the durable records shared by the runner, store,
// RPC layer, and TUI.
package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// SchemaVersion of message envelopes and RPC payloads.
const SchemaVersion = 1

// HumanName is the reserved recipient and sender name for the operator.
const HumanName = "human"

// ---- Runs ---------------------------------------------------------------

type RunStatus string

const (
	RunCreated    RunStatus = "created"
	RunRunning    RunStatus = "running"
	RunPaused     RunStatus = "paused"
	RunBlocked    RunStatus = "blocked" // a run-level limit stopped scheduling
	RunCancelling RunStatus = "cancelling"
	RunCancelled  RunStatus = "cancelled"
	RunCompleted  RunStatus = "completed"
	RunFailed     RunStatus = "failed"
)

func (s RunStatus) Terminal() bool {
	return s == RunCancelled || s == RunCompleted || s == RunFailed
}

type Run struct {
	ID           string          `json:"id"`
	Status       RunStatus       `json:"status"`
	Goal         string          `json:"goal"`
	IssueRef     string          `json:"issue_ref,omitempty"`
	RepoPath     string          `json:"repo_path"`
	BaseCommit   string          `json:"base_commit"`
	Branch       string          `json:"branch"`
	WorktreePath string          `json:"worktree_path"`
	DataPolicy   string          `json:"data_policy"`
	ConfigJSON   json.RawMessage `json:"config"`
	ConfigHash   string          `json:"config_hash"`
	TotalTurns   int             `json:"total_turns"`
	StatusReason string          `json:"status_reason,omitempty"`
	RunnerPID    int             `json:"runner_pid,omitempty"`
	RunnerBeat   *time.Time      `json:"runner_heartbeat,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	StartedAt    *time.Time      `json:"started_at,omitempty"`
	FinishedAt   *time.Time      `json:"finished_at,omitempty"`
	CostUSD      float64         `json:"cost_usd"`
	CostKnown    bool            `json:"cost_known"`
	InputTokens  int64           `json:"input_tokens"`
	OutputTokens int64           `json:"output_tokens"`
	PausedMillis int64           `json:"paused_ms"`
	PausedAt     *time.Time      `json:"paused_at,omitempty"`
	PRURL        string          `json:"pr_url,omitempty"`
	// Source labels runs that were not started by hand, for example
	// "automation:marketing", and sessions: "session:<supervisor>".
	Source string `json:"source,omitempty"`
	// WaitingMillis and WaitingAt record time when no agent worked and none
	// could start: the run waited on the operator, CI or a limit.
	WaitingMillis int64      `json:"waiting_ms"`
	WaitingAt     *time.Time `json:"waiting_at,omitempty"`
}

// SessionPrefix starts the source of a session: a run that is a
// conversation with one supervisor. It has no fixed goal; each request the
// supervisor takes on is planned, built, reviewed and checked like a run's,
// and the session stays open for the next until the human ends it.
const SessionPrefix = "session:"

// IsSession reports whether the run is a session.
func (r *Run) IsSession() bool { return strings.HasPrefix(r.Source, SessionPrefix) }

// SessionLead is the supervisor a session talks with; empty for a run.
func (r *Run) SessionLead() string {
	if !r.IsSession() {
		return ""
	}
	return strings.TrimPrefix(r.Source, SessionPrefix)
}

// StaleBeat is how old a runner's heartbeat gets before the runner counts
// as gone (it beats every 5 seconds).
const StaleBeat = 30 * time.Second

// Interrupted reports whether the run should be making progress but no
// runner has served it for StaleBeat: it is running, cancelling or not yet
// started, and its runner stopped or died. A running run that waits for the
// human (needsHuman) is not interrupted: crew starts a runner when the
// human answers.
func (r *Run) Interrupted(now time.Time, needsHuman bool) bool {
	switch r.Status {
	case RunRunning, RunCancelling, RunCreated:
	default:
		return false
	}
	if needsHuman && r.Status == RunRunning {
		return false
	}
	last := r.CreatedAt
	if r.RunnerBeat != nil && r.RunnerBeat.After(last) {
		last = *r.RunnerBeat
	}
	return now.Sub(last) > StaleBeat
}

// Elapsed returns the time the run's agents could work: paused and waiting
// time, and time with no runner, are left out. It is what
// limits.max_run_minutes bounds.
func (r *Run) Elapsed(now time.Time) time.Duration {
	if r.StartedAt == nil {
		return 0
	}
	end := now
	if r.FinishedAt != nil {
		end = *r.FinishedAt
	} else if r.WaitingAt == nil && r.PausedAt == nil && r.RunnerBeat != nil && now.Sub(*r.RunnerBeat) > StaleBeat {
		// The runner stopped without saying so (it crashed or was killed):
		// the clock stopped with its last heartbeat.
		end = *r.RunnerBeat
	}
	d := end.Sub(*r.StartedAt) - time.Duration(r.PausedMillis+r.WaitingMillis)*time.Millisecond
	if r.PausedAt != nil && r.FinishedAt == nil {
		d -= now.Sub(*r.PausedAt)
	}
	if r.WaitingAt != nil && end.After(*r.WaitingAt) {
		d -= end.Sub(*r.WaitingAt)
	}
	if d < 0 {
		return 0
	}
	return d
}

// ---- Agents -------------------------------------------------------------

type AgentState string

const (
	AgentIdle            AgentState = "idle"
	AgentRunning         AgentState = "running"
	AgentWaitingReply    AgentState = "waiting_reply"
	AgentWaitingApproval AgentState = "waiting_approval"
	AgentBlocked         AgentState = "blocked"
	AgentStopped         AgentState = "stopped"

	// AgentWaitingLimit: the agent's backend refused a turn for a usage or
	// rate limit; it continues once the limit resets (EvAgentLimited says when).
	AgentWaitingLimit AgentState = "waiting_limit"
)

type Agent struct {
	ID          string     `json:"id"`
	RunID       string     `json:"run_id"`
	Name        string     `json:"name"`
	Role        string     `json:"role"`
	Backend     string     `json:"backend"`
	Model       string     `json:"model,omitempty"`
	Endpoint    string     `json:"endpoint,omitempty"`
	Location    string     `json:"location"` // local | cloud
	Permissions string     `json:"permissions"`
	State       AgentState `json:"state"`
	StateReason string     `json:"state_reason,omitempty"`
	CurrentTask string     `json:"current_task,omitempty"`
	SessionID   string     `json:"session_id,omitempty"`
	TurnCount   int        `json:"turn_count"`
	CostUSD     float64    `json:"cost_usd"`
	CostKnown   bool       `json:"cost_known"`
	Tokens      int64      `json:"tokens"`
}

// ---- Tasks --------------------------------------------------------------

type TaskKind string

const (
	KindPlan      TaskKind = "plan"
	KindImplement TaskKind = "implement"
	KindReview    TaskKind = "review"
	KindGeneral   TaskKind = "general"
	// KindCheck is a supervisor's check of the combined result of its
	// plan's parts, which accepts the work or sends follow-up parts.
	KindCheck TaskKind = "check"
)

type TaskState string

const (
	TaskQueued           TaskState = "queued"
	TaskRunning          TaskState = "running"
	TaskWaiting          TaskState = "waiting"
	TaskReadyForReview   TaskState = "ready_for_review"
	TaskReviewing        TaskState = "reviewing"
	TaskChangesRequested TaskState = "changes_requested"
	TaskBlocked          TaskState = "blocked"
	TaskCompleted        TaskState = "completed"
	TaskFailed           TaskState = "failed"
	TaskCancelled        TaskState = "cancelled"
)

func (s TaskState) Terminal() bool {
	return s == TaskCompleted || s == TaskFailed || s == TaskCancelled
}

// Label is the text shown when color is unavailable.
func (s TaskState) Label() string {
	switch s {
	case TaskReadyForReview:
		return "READY FOR REVIEW"
	case TaskChangesRequested:
		return "CHANGES REQUESTED"
	}
	return upper(string(s))
}

func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
		if c == '_' {
			b[i] = ' '
		}
	}
	return string(b)
}

// transitions lists the allowed task state changes. Every non-terminal state
// may also move to Cancelled. Waiting may complete directly when the awaited
// decision is the task's final gate (plan approval).
var transitions = map[TaskState][]TaskState{
	TaskQueued:           {TaskRunning, TaskWaiting, TaskBlocked, TaskReadyForReview},
	TaskRunning:          {TaskQueued, TaskWaiting, TaskReadyForReview, TaskCompleted, TaskBlocked, TaskFailed},
	TaskWaiting:          {TaskQueued, TaskBlocked, TaskCompleted},
	TaskReadyForReview:   {TaskReviewing, TaskQueued, TaskBlocked},
	TaskReviewing:        {TaskChangesRequested, TaskCompleted, TaskBlocked, TaskReadyForReview},
	TaskChangesRequested: {TaskQueued, TaskBlocked},
	TaskBlocked:          {TaskQueued, TaskFailed, TaskReadyForReview, TaskWaiting},
}

// CanTransition reports whether from -> to is a valid task transition.
func CanTransition(from, to TaskState) bool {
	if from.Terminal() {
		return false
	}
	if to == TaskCancelled {
		return true
	}
	for _, t := range transitions[from] {
		if t == to {
			return true
		}
	}
	return false
}

// ErrTransition is returned for invalid task transitions.
type ErrTransition struct {
	TaskID   string
	From, To TaskState
}

func (e *ErrTransition) Error() string {
	return fmt.Sprintf("task %s: invalid transition %s -> %s", e.TaskID, e.From, e.To)
}

type Task struct {
	ID              string     `json:"id"`
	RunID           string     `json:"run_id"`
	ParentID        string     `json:"parent_id,omitempty"`
	Seq             int        `json:"seq"`
	Kind            TaskKind   `json:"kind"`
	Title           string     `json:"title"`
	Description     string     `json:"description"`
	State           TaskState  `json:"state"`
	StateReason     string     `json:"state_reason,omitempty"`
	OwnerAgentID    string     `json:"owner_agent_id,omitempty"`
	Version         int        `json:"version"`
	LeaseOwner      string     `json:"lease_owner,omitempty"`
	LeaseExpires    *time.Time `json:"lease_expires,omitempty"`
	CandidateCommit string     `json:"candidate_commit,omitempty"`
	ReviewedCommit  string     `json:"reviewed_commit,omitempty"`
	Revision        int        `json:"revision"`
	PlanVersion     int        `json:"plan_version"`
	IdleTurns       int        `json:"idle_turns"`
	Attempts        int        `json:"attempts"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// ---- Messages -----------------------------------------------------------

type MessageType string

const (
	MsgMessage  MessageType = "message"
	MsgQuestion MessageType = "question"
	MsgReply    MessageType = "reply"
	MsgHandoff  MessageType = "handoff"
	MsgDecision MessageType = "decision"
	MsgSystem   MessageType = "system"
)

// Message is the durable envelope for all agent and human communication.
type Message struct {
	SchemaVersion  int         `json:"schema_version"`
	ID             string      `json:"id"`
	RunID          string      `json:"run_id"`
	TaskID         string      `json:"task_id,omitempty"`
	Seq            int         `json:"seq"` // per task, runner-assigned
	Sender         string      `json:"sender"`
	Recipient      string      `json:"recipient"`
	Type           MessageType `json:"type"`
	Body           string      `json:"body"`
	ReplyTo        string      `json:"reply_to,omitempty"`
	QuestionID     string      `json:"question_id,omitempty"`
	Artifacts      []string    `json:"artifacts,omitempty"`
	IdempotencyKey string      `json:"idempotency_key"`
	CreatedAt      time.Time   `json:"created_at"`
	InboxSeq       int64       `json:"inbox_seq,omitempty"`
}

type QuestionStatus string

const (
	QuestionOpen     QuestionStatus = "open"
	QuestionAnswered QuestionStatus = "answered"
	QuestionExpired  QuestionStatus = "expired"
)

type Question struct {
	ID          string         `json:"id"`
	RunID       string         `json:"run_id"`
	TaskID      string         `json:"task_id,omitempty"`
	Asker       string         `json:"asker"`
	Addressee   string         `json:"addressee"`
	Text        string         `json:"text"`
	Status      QuestionStatus `json:"status"`
	Answer      string         `json:"answer,omitempty"`
	AnsweredBy  string         `json:"answered_by,omitempty"`
	MessageID   string         `json:"message_id"`
	Deadline    *time.Time     `json:"deadline,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	AnsweredAt  *time.Time     `json:"answered_at,omitempty"`
	AskerTurnID string         `json:"asker_turn_id,omitempty"`
	// RoutedFrom is the original destination when the question was routed to
	// a delegate (workflow.human_question_agent); Addressee is who holds it
	// now. Escalated is set once the delegate returned it to the human, with
	// the delegate's reason in EscalationReason.
	RoutedFrom       string `json:"routed_from,omitempty"`
	Escalated        bool   `json:"escalated,omitempty"`
	EscalationReason string `json:"escalation_reason,omitempty"`
}

// ---- Approvals ----------------------------------------------------------

type ApprovalKind string

const (
	ApprovePlan    ApprovalKind = "plan"
	ApprovePublish ApprovalKind = "publish"
	ApproveTool    ApprovalKind = "tool"
	// ApproveCIFix sends a failed CI run on the pull request back to the
	// developer.
	ApproveCIFix ApprovalKind = "ci_fix"
)

type ApprovalStatus string

const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalRejected ApprovalStatus = "rejected"
	ApprovalExpired  ApprovalStatus = "expired"
)

// Approval binds a human decision to an exact action, arguments, target and
// revision. Any change to those values requires a new approval.
type Approval struct {
	ID        string          `json:"id"`
	RunID     string          `json:"run_id"`
	TaskID    string          `json:"task_id,omitempty"`
	Kind      ApprovalKind    `json:"kind"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	Args      json.RawMessage `json:"args,omitempty"`
	Revision  string          `json:"revision,omitempty"`
	Requester string          `json:"requester"`
	Status    ApprovalStatus  `json:"status"`
	DecidedBy string          `json:"decided_by,omitempty"`
	Note      string          `json:"note,omitempty"`
	Edited    string          `json:"edited,omitempty"`
	Binding   string          `json:"binding"` // hash of action+args+target+revision
	ExpiresAt *time.Time      `json:"expires_at,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	DecidedAt *time.Time      `json:"decided_at,omitempty"`
}

// ---- Plans, reviews, checks, artifacts ---------------------------------

type Plan struct {
	ID        string    `json:"id"`
	RunID     string    `json:"run_id"`
	TaskID    string    `json:"task_id"`
	Version   int       `json:"version"`
	Author    string    `json:"author"`
	Summary   string    `json:"summary"`
	Body      string    `json:"body"`
	Criteria  []string  `json:"acceptance_criteria"`
	Status    string    `json:"status"` // proposed | approved | rejected | superseded
	EditedBy  string    `json:"edited_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type Review struct {
	ID        string    `json:"id"`
	RunID     string    `json:"run_id"`
	TaskID    string    `json:"task_id"`
	Revision  string    `json:"revision"`
	Reviewer  string    `json:"reviewer"`
	Verdict   string    `json:"verdict"` // approve | changes_requested
	Summary   string    `json:"summary"`
	Findings  []Finding `json:"findings"`
	CreatedAt time.Time `json:"created_at"`
}

type Finding struct {
	Severity string `json:"severity"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Text     string `json:"text"`
}

type CheckStatus string

const (
	CheckRunning   CheckStatus = "running"
	CheckPassed    CheckStatus = "passed"
	CheckFailed    CheckStatus = "failed"
	CheckError     CheckStatus = "error"
	CheckCancelled CheckStatus = "cancelled"
)

type Check struct {
	ID          string      `json:"id"`
	RunID       string      `json:"run_id"`
	TaskID      string      `json:"task_id"`
	Revision    string      `json:"revision"`
	Command     string      `json:"command"`
	Environment string      `json:"environment"`
	Required    bool        `json:"required"`
	RequestedBy string      `json:"requested_by"`
	Status      CheckStatus `json:"status"`
	ExitCode    *int        `json:"exit_code,omitempty"`
	StartedAt   time.Time   `json:"started_at"`
	FinishedAt  *time.Time  `json:"finished_at,omitempty"`
	DurationMS  int64       `json:"duration_ms"`
	OutputID    string      `json:"output_artifact_id,omitempty"`
	Summary     string      `json:"summary,omitempty"`
}

type Artifact struct {
	ID        string    `json:"id"`
	RunID     string    `json:"run_id"`
	TaskID    string    `json:"task_id,omitempty"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name,omitempty"`
	Path      string    `json:"path"`
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
	Revision  string    `json:"revision,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ---- Turns, tools, external actions --------------------------------------

type Turn struct {
	ID          string     `json:"id"`
	RunID       string     `json:"run_id"`
	AgentID     string     `json:"agent_id"`
	TaskID      string     `json:"task_id,omitempty"`
	Purpose     string     `json:"purpose"` // owner | inbox
	Status      string     `json:"status"`  // running | completed | failed | cancelled | interrupted
	Disposition string     `json:"disposition,omitempty"`
	Error       string     `json:"error,omitempty"`
	FailureKind string     `json:"failure_kind,omitempty"`
	PID         int        `json:"pid,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	CostUSD     float64    `json:"cost_usd"`
	Tokens      int64      `json:"tokens"`
}

type ToolCall struct {
	ID        string          `json:"id"` // operation ID
	RunID     string          `json:"run_id"`
	TurnID    string          `json:"turn_id"`
	AgentID   string          `json:"agent_id"`
	Name      string          `json:"name"`
	Args      json.RawMessage `json:"args"`
	Status    string          `json:"status"` // started | completed | failed | denied | uncertain
	Result    string          `json:"result,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

type ExternalAction struct {
	ID             string          `json:"id"`
	RunID          string          `json:"run_id"`
	Kind           string          `json:"kind"` // push | pull_request | ci
	IdempotencyKey string          `json:"idempotency_key"`
	Status         string          `json:"status"` // pending | in_progress | succeeded | failed | uncertain
	Request        json.RawMessage `json:"request"`
	Result         string          `json:"result,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// ---- Events -------------------------------------------------------------

// Event is an ordered, durable record of something that happened in a run.
type Event struct {
	Seq       int64           `json:"seq"`
	RunID     string          `json:"run_id"`
	Type      string          `json:"type"`
	TaskID    string          `json:"task_id,omitempty"`
	AgentID   string          `json:"agent_id,omitempty"`
	Actor     string          `json:"actor,omitempty"`
	Summary   string          `json:"summary,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

// Event types.
const (
	EvRunCreated       = "run.created"
	EvRunStatus        = "run.status"
	EvRunReconciled    = "run.reconciled"
	EvTaskCreated      = "task.created"
	EvTaskTransition   = "task.transition"
	EvTaskAssigned     = "task.assigned"
	EvAgentState       = "agent.state"
	EvAgentLimited     = "agent.limited"
	EvMessage          = "message.created"
	EvQuestion         = "question.created"
	EvQuestionAnswered = "question.answered"
	EvQuestionExpired  = "question.expired"
	EvApprovalRequest  = "approval.requested"
	EvApprovalDecided  = "approval.decided"
	EvPlanProposed     = "plan.proposed"
	EvPlanApproved     = "plan.approved"
	EvTurnStarted      = "turn.started"
	EvTurnText         = "turn.text"
	EvTurnTool         = "turn.tool"
	EvTurnEnded        = "turn.ended"
	EvUsage            = "usage.updated"
	EvCommit           = "commit.created"
	EvReport           = "report.submitted"
	EvDocument         = "document.attached"
	EvCheckStarted     = "check.started"
	EvCheckDone        = "check.completed"
	EvReview           = "review.recorded"
	EvPolicyDenied     = "policy.denied"
	EvExternal         = "external.action"
	EvCI               = "ci.status"
	EvWorkspace        = "workspace.state"
	EvLimit            = "limit.reached"
	EvApplied          = "run.applied"      // approved work merged into the operator's repository
	EvApplyFailed      = "run.apply_failed" // the merge changed nothing; the payload says why
	EvIntegrated       = "task.integrated"  // an approved part merged into the run branch
	EvSession          = "session.request"  // a session's request finished, failed or was published
	EvLog              = "log"
)

// TurnToolPayload describes a tool invocation for expandable details.
type TurnToolPayload struct {
	Name   string `json:"name"`
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty"`
	Status string `json:"status,omitempty"`
	CallID string `json:"call_id,omitempty"`
}

// ---- CI on the published pull request -------------------------------------

// CI states.
const (
	CIWaiting    = "waiting"    // no checks reported yet
	CIRunning    = "running"    // checks in progress
	CIPassed     = "passed"     // every deciding check passed
	CIFailed     = "failed"     // a deciding check failed, or CodeRabbit left comments
	CITimedOut   = "timed_out"  // still running when workflow.ci.timeout_minutes passed
	CINoChecks   = "no_checks"  // no check appeared on the pull request
	CIMerged     = "merged"     // the pull request was merged while watching
	CIClosed     = "closed"     // the pull request was closed while watching
	CISuperseded = "superseded" // someone else pushed to the branch
	CICancelled  = "cancelled"
	CIError      = "error" // the checks could not be read
)

// CI check statuses.
const (
	CICheckQueued    = "queued"
	CICheckRunning   = "running"
	CICheckPassed    = "passed"
	CICheckFailed    = "failed"
	CICheckCancelled = "cancelled"
	CICheckSkipped   = "skipped"
)

// CIStatus is the state of the CI checks on one published commit.
type CIStatus struct {
	PRURL   string `json:"pr_url"`
	PR      int    `json:"pr,omitempty"`
	Commit  string `json:"commit"`
	Attempt int    `json:"attempt"` // 1 for the first publication, +1 per CI fix
	State   string `json:"state"`
	Summary string `json:"summary,omitempty"`
	// Checks lists every check run and commit status on the commit.
	Checks []CICheck `json:"checks"`
	// CodeRabbit is "" (not used), requested, waiting or reviewed.
	CodeRabbit string `json:"coderabbit,omitempty"`
	// Comments are CodeRabbit's review comments on the commit.
	Comments    []Finding  `json:"comments,omitempty"`
	LogArtifact string     `json:"log_artifact,omitempty"`
	Error       string     `json:"error,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
}

// Done reports whether watching has ended.
func (s *CIStatus) Done() bool {
	switch s.State {
	case CIWaiting, CIRunning, "":
		return false
	}
	return true
}

// Counts tallies the deciding checks.
func (s *CIStatus) Counts() (passed, failed, pending, total int) {
	for _, c := range s.Checks {
		if !c.Required {
			continue
		}
		total++
		switch c.Status {
		case CICheckPassed, CICheckSkipped:
			passed++
		case CICheckFailed, CICheckCancelled:
			failed++
		default:
			pending++
		}
	}
	return
}

// CICheck is one check run or commit status on the pull request.
type CICheck struct {
	Name        string     `json:"name"`
	Workflow    string     `json:"workflow,omitempty"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion,omitempty"` // as GitHub reports it
	Link        string     `json:"link,omitempty"`
	Description string     `json:"description,omitempty"`
	Required    bool       `json:"required"` // decides the result
	StartedAt   *time.Time `json:"started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}
