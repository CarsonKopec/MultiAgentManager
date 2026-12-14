package discordbot

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"crew/internal/coord"
	"crew/internal/model"
)

// Crew is what the bot asks of crew: the sessions, their events, and the
// operator's actions. crew discord implements it with the editor API.
type Crew interface {
	// Sessions lists sessions, newest first, finished ones included.
	Sessions() ([]Session, error)
	// Projects lists the repositories crew knows.
	Projects() ([]Project, error)
	// Supervisors lists the supervisors a project's team can start a
	// session with, the default first.
	Supervisors(repo string) ([]string, error)
	Snapshot(run string) (*coord.Snapshot, error)
	// Events returns a run's events after the cursor, oldest first.
	Events(run string, after int64) ([]*model.Event, error)
	// Say sends the human's message to an agent; key makes it idempotent.
	Say(run, to, text, key string) error
	Reply(run, questionID, text, key string) error
	Decide(run, approvalID string, approve bool, note string) error
	// Start opens a session and returns its run id and any warnings.
	Start(repo, supervisor, message string) (string, []string, error)
	// Act runs end_session, publish, apply, pause, resume or cancel and
	// returns what crew said, if anything.
	Act(run, action string) (string, error)
}

// Queued is the error a backend returns when it kept a request for a
// machine that is off; the request is carried out when the machine is back.
type Queued struct{ Machine string }

func (q *Queued) Error() string {
	return "**" + q.Machine + "** is off; this waits on the server and reaches it when it is back on"
}

// Settled is queued work that has now run on its machine, or failed.
type Settled struct {
	Run   string // the session it was for; empty for a session start
	Key   string // the idempotency key it was sent with, if any
	Kind  string // start, message, reply, decide or act
	Label string // what it was, in words
	Err   string // why it failed; empty when it ran
}

// Queue is implemented by a backend that keeps work for machines that are
// off. Settled returns each finished item once.
type Queue interface {
	Settled() []Settled
}

// Session is a session as the bot sees it.
type Session struct {
	ID        string
	Title     string
	Repo      string
	Lead      string
	Status    model.RunStatus
	Live      bool // a runner serves it
	CreatedAt time.Time
}

// Project is a repository crew has worked in.
type Project struct {
	Name string
	Repo string
}

// keyPrefix marks messages the bot wrote into crew, so they are not posted
// back to Discord.
const keyPrefix = "discord-"

// ---- persisted state ------------------------------------------------------

// State is what the bot remembers between starts: the channels and roles it
// made and how far it has posted each session.
type State struct {
	Guild        string                   `json:"guild"`
	Operator     string                   `json:"operator_role"`
	ControlGroup string                   `json:"control_category"`
	Control      string                   `json:"control_channel"`
	Roles        map[string]string        `json:"roles"`    // agent name → role id
	Projects     map[string]*ProjectState `json:"projects"` // repository key → categories
	Sessions     map[string]*SessionState `json:"sessions"` // run id → channel
}

// ProjectState holds a project's categories.
type ProjectState struct {
	Name     string   `json:"name"`
	Repo     string   `json:"repo"`
	Category string   `json:"category"`
	Ended    []string `json:"ended,omitempty"` // archive categories, the last in use
}

// SessionState is a session's channel and how far it has been posted.
type SessionState struct {
	Repo     string            `json:"repo"`
	Lead     string            `json:"lead"`
	Agents   []string          `json:"agents"`
	Kinds    map[string]string `json:"agent_roles,omitempty"` // agent name → its crew role, which picks its picture
	Channel  string            `json:"channel"`
	Webhook  string            `json:"webhook"`
	Token    string            `json:"webhook_token"`
	Thread   string            `json:"activity_thread,omitempty"`
	Cursor   int64             `json:"cursor"`
	Archived bool              `json:"archived,omitempty"`
	Cards    map[string]string `json:"cards,omitempty"` // "q:<id>" / "a:<id>" → Discord message id
	Asks     map[string]string `json:"asks,omitempty"`  // Discord message id → question id
}

func newState() *State {
	return &State{Roles: map[string]string{}, Projects: map[string]*ProjectState{}, Sessions: map[string]*SessionState{}}
}

// LoadState reads the state file; a missing file is an empty state.
func LoadState(path string) (*State, error) {
	st := newState()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, err
	}
	if st.Roles == nil {
		st.Roles = map[string]string{}
	}
	if st.Projects == nil {
		st.Projects = map[string]*ProjectState{}
	}
	if st.Sessions == nil {
		st.Sessions = map[string]*SessionState{}
	}
	return st, nil
}

// Save writes the state file. It holds webhook tokens, so only the owner
// may read it.
func (st *State) Save(path string) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
