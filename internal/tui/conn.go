package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"crew/internal/coord"
	"crew/internal/model"
	"crew/internal/rpc"
	"crew/internal/runner"
)

// Messages delivered to the Bubble Tea program.
type (
	connectedMsg struct {
		client *rpc.Client
		snap   *coord.Snapshot
	}
	offlineMsg struct {
		snap *coord.Snapshot
		err  error
	}
	snapshotMsg struct{ snap *coord.Snapshot }
	eventMsg    struct{ ev *model.Event }
	resetMsg    struct{}
	lostMsg     struct{}
	timelineMsg struct {
		taskID string
		events []*model.Event
	}
	diffMsg struct {
		taskID string
		view   *coord.DiffView
		err    error
	}
	outputMsg struct {
		checkID string
		text    string
		size    int64
		offset  int
	}
	flashMsg struct {
		text string
		bad  bool
	}
	tickMsg   struct{}
	retryMsg  struct{}
	activeMsg struct{ info runner.ActiveInfo }
	issueMsg  struct{ text string }
	configMsg struct{ text string }
)

func flash(format string, args ...any) tea.Cmd {
	return func() tea.Msg { return flashMsg{text: fmt.Sprintf(format, args...)} }
}

func flashErr(err error) tea.Cmd {
	return func() tea.Msg { return flashMsg{text: err.Error(), bad: true} }
}

func tick() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

// connect dials the runner, fetches a snapshot and subscribes from the
// cursor so missed events are replayed. Without a runner the TUI shows the
// stored state read-only.
func (m *Model) connect(cursor int64) tea.Cmd {
	home, runID, st := m.opts.Home, m.opts.RunID, m.opts.Store
	return func() tea.Msg {
		cl, err := runner.Connect(home, runID)
		if err == nil {
			var snap coord.Snapshot
			if err = cl.Call("snapshot", nil, &snap); err == nil {
				if cursor == 0 || cursor > snap.LastSeq {
					cursor = snap.LastSeq
				}
				if err = cl.Call("subscribe", map[string]any{"cursor": cursor}, nil); err == nil {
					return connectedMsg{client: cl, snap: &snap}
				}
			}
			cl.Close()
		}
		snap, serr := coord.BuildSnapshot(&st.Q, runID)
		if serr != nil {
			return offlineMsg{err: serr}
		}
		return offlineMsg{snap: snap, err: err}
	}
}

func waitEvent(cl *rpc.Client) tea.Cmd {
	return func() tea.Msg {
		r, ok := <-cl.Events
		if !ok {
			return lostMsg{}
		}
		if r.Reset {
			return resetMsg{}
		}
		if r.Event != nil {
			return eventMsg{ev: r.Event}
		}
		return waitEvent(cl)()
	}
}

func (m *Model) fetchSnapshot() tea.Cmd {
	cl, st, runID := m.client, m.opts.Store, m.opts.RunID
	return func() tea.Msg {
		if cl != nil {
			var snap coord.Snapshot
			if err := cl.CallTimeout("snapshot", nil, &snap, 10*time.Second); err == nil {
				return snapshotMsg{snap: &snap}
			}
		}
		snap, err := coord.BuildSnapshot(&st.Q, runID)
		if err != nil {
			return flashMsg{text: err.Error(), bad: true}
		}
		return snapshotMsg{snap: snap}
	}
}

func (m *Model) fetchTimeline(taskID string) tea.Cmd {
	cl, st, runID := m.client, m.opts.Store, m.opts.RunID
	return func() tea.Msg {
		var evs []*model.Event
		if cl != nil {
			if err := cl.CallTimeout("timeline", map[string]any{"task_id": taskID, "limit": maxTimeline}, &evs, 10*time.Second); err == nil {
				return timelineMsg{taskID: taskID, events: evs}
			}
		}
		evs, _ = st.TaskTimeline(runID, taskID, maxTimeline)
		return timelineMsg{taskID: taskID, events: evs}
	}
}

func (m *Model) fetchDiff(taskID string) tea.Cmd {
	cl := m.client
	return func() tea.Msg {
		if cl == nil {
			return diffMsg{taskID: taskID, err: fmt.Errorf("diff needs the runner (crew attach starts it for active runs)")}
		}
		var dv coord.DiffView
		err := cl.CallTimeout("diff", map[string]any{"task_id": taskID}, &dv, 60*time.Second)
		return diffMsg{taskID: taskID, view: &dv, err: err}
	}
}

const outputPage = 48 << 10

func (m *Model) fetchOutput(ch *model.Check, offset int) tea.Cmd {
	cl, st := m.client, m.opts.Store
	return func() tea.Msg {
		if ch.OutputID == "" {
			return outputMsg{checkID: ch.ID, text: "(no output recorded yet)"}
		}
		if cl != nil {
			var out struct {
				Text string `json:"text"`
				Size int64  `json:"size"`
			}
			if err := cl.CallTimeout("artifact", map[string]any{"id": ch.OutputID, "offset": offset, "limit": outputPage}, &out, 10*time.Second); err == nil {
				return outputMsg{checkID: ch.ID, text: out.Text, size: out.Size, offset: offset}
			}
		}
		a, err := st.GetArtifact(ch.OutputID)
		if err != nil {
			return outputMsg{checkID: ch.ID, text: err.Error()}
		}
		b, err := readAt(a.Path, offset, outputPage)
		if err != nil {
			return outputMsg{checkID: ch.ID, text: err.Error()}
		}
		return outputMsg{checkID: ch.ID, text: b, size: a.Size, offset: offset}
	}
}

// call runs an RPC and reports the outcome as a flash message.
func (m *Model) call(method string, params any, ok string) tea.Cmd {
	cl := m.client
	return func() tea.Msg {
		if cl == nil {
			return flashMsg{text: "not connected to the runner; reconnecting…", bad: true}
		}
		if err := cl.CallTimeout(method, params, nil, 30*time.Second); err != nil {
			return flashMsg{text: err.Error(), bad: true}
		}
		return flashMsg{text: ok}
	}
}

// applyWork merges the run's approved work into its repository: through
// the runner, or directly once the run finished and its runner stopped.
func (m *Model) applyWork() tea.Cmd {
	cl, home, runID := m.client, m.opts.Home, m.opts.RunID
	return func() tea.Msg {
		var st *coord.ApplyState
		var err error
		if cl != nil {
			err = cl.CallTimeout("apply", nil, &st, 2*time.Minute)
		} else {
			err = runner.Offline(home, runID, func(c *coord.Coordinator) error {
				var e error
				st, e = c.ApplyToRepo(context.Background(), model.HumanName)
				return e
			})
		}
		return flashMsg{text: coord.ApplyMessage(st, err), bad: err != nil}
	}
}

func (m *Model) fetchActive() tea.Cmd {
	cl := m.client
	return func() tea.Msg {
		var info runner.ActiveInfo
		if cl != nil {
			_ = cl.CallTimeout("active", nil, &info, 5*time.Second)
		}
		return activeMsg{info: info}
	}
}

func (m *Model) fetchConfig() tea.Cmd {
	cl := m.client
	return func() tea.Msg {
		var s string
		if cl == nil {
			return flashMsg{text: "configuration needs the runner", bad: true}
		}
		if err := cl.CallTimeout("config", nil, &s, 5*time.Second); err != nil {
			return flashMsg{text: err.Error(), bad: true}
		}
		return configMsg{text: s}
	}
}

func (m *Model) exportRun(path string) tea.Cmd {
	cl := m.client
	return func() tea.Msg {
		if cl == nil {
			return flashMsg{text: "export needs the runner; use crew export", bad: true}
		}
		var raw json.RawMessage
		if err := cl.CallTimeout("export", nil, &raw, 60*time.Second); err != nil {
			return flashMsg{text: err.Error(), bad: true}
		}
		if err := writeFile(path, raw); err != nil {
			return flashMsg{text: err.Error(), bad: true}
		}
		return flashMsg{text: "exported to " + path}
	}
}

// fetchIssue resolves "#123" with the GitHub CLI in the run's repository.
func fetchIssue(repo, ref string) tea.Cmd {
	return func() tea.Msg {
		num := strings.TrimPrefix(strings.TrimSpace(ref), "#")
		cmd := exec.Command("gh", "issue", "view", num, "--json", "number,title,body,url")
		cmd.Dir = repo
		out, err := cmd.Output()
		if err != nil {
			return flashMsg{text: "gh issue view " + num + " failed: " + err.Error(), bad: true}
		}
		var is struct {
			Number int    `json:"number"`
			Title  string `json:"title"`
			Body   string `json:"body"`
			URL    string `json:"url"`
		}
		if err := json.Unmarshal(out, &is); err != nil {
			return flashMsg{text: err.Error(), bad: true}
		}
		return issueMsg{text: fmt.Sprintf("%s (issue #%d)\n\n%s\n\nIssue: %s", is.Title, is.Number, is.Body, is.URL)}
	}
}
