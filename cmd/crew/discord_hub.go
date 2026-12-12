// The Discord bot on a crew server: it shows the server's sessions and those
// of every computer linked to it. A computer's projects and repositories are
// named "<computer>:<path>"; while it is off, what the operator asks of it
// waits in the hub's queue.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"crew/internal/coord"
	"crew/internal/discordbot"
	"crew/internal/hub"
	"crew/internal/model"
	"crew/internal/runner"
)

type hubBackend struct {
	local *crewBackend
	hub   *hub.Hub

	mu    sync.Mutex
	where map[string]string // run id → computer, kept in runs.json
	path  string
}

func newHubBackend(h *hub.Hub) *hubBackend {
	b := &hubBackend{local: newCrewBackend(), hub: h, where: map[string]string{}, path: filepath.Join(hubDir(), "runs.json")}
	if raw, err := os.ReadFile(b.path); err == nil {
		_ = json.Unmarshal(raw, &b.where)
	}
	return b
}

// remote is the backend of a linked computer. Reads give up after
// readTimeout, so a computer that hangs does not hold up the bot; actions
// (starting a session, applying) may take minutes.
func (b *hubBackend) remote(machine string) *crewBackend {
	return &crewBackend{do: func(method string, params json.RawMessage) (json.RawMessage, error) {
		d := hub.CallTimeout
		if readCalls[method] {
			d = readTimeout
		}
		var out json.RawMessage
		err := b.hub.CallWithin(d, machine, method, params, &out)
		return out, err
	}}
}

const readTimeout = 20 * time.Second

var readCalls = map[string]bool{"runs": true, "snapshot": true, "events": true, "supervisors": true, "projects": true, "version": true}

// split tells a computer's repository ("pc:C:\code\app") from the server's.
func (b *hubBackend) split(repo string) (machine, path string) {
	for _, m := range b.hub.Machines() {
		if p, ok := strings.CutPrefix(repo, m.Name+":"); ok {
			return m.Name, p
		}
	}
	return "", repo
}

// machineOf says which computer a run is on; "" for the server.
func (b *hubBackend) machineOf(run string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.where[run]
}

func (b *hubBackend) remember(found map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	changed := false
	for run, m := range found {
		if b.where[run] != m {
			b.where[run], changed = m, true
		}
	}
	if changed {
		if raw, err := json.Marshal(b.where); err == nil {
			_ = os.WriteFile(b.path, raw, 0o600)
		}
	}
}

func (b *hubBackend) Sessions() ([]discordbot.Session, error) {
	out, err := b.local.Sessions()
	if err != nil {
		return nil, err
	}
	found := map[string]string{}
	for _, m := range b.hub.Machines() {
		if !m.Online {
			continue
		}
		var list []*runner.Status
		if err := b.hub.CallWithin(readTimeout, m.Name, "runs", map[string]any{"limit": 300, "sessions": true}, &list); err != nil {
			continue
		}
		for _, s := range list {
			r := s.Run
			if r == nil || !r.IsSession() {
				continue
			}
			found[r.ID] = m.Name
			out = append(out, discordbot.Session{ID: r.ID, Title: r.Goal, Repo: m.Name + ":" + r.RepoPath, Lead: r.SessionLead(),
				Status: r.Status, Live: s.Runner == "running", CreatedAt: r.CreatedAt})
		}
	}
	b.remember(found)
	return out, nil
}

func (b *hubBackend) Projects() ([]discordbot.Project, error) {
	out, err := b.local.Projects()
	if err != nil {
		return nil, err
	}
	for _, m := range b.hub.Machines() {
		for _, p := range m.Projects {
			out = append(out, discordbot.Project{Name: p.Name + " (" + m.Name + ")", Repo: m.Name + ":" + p.Repo})
		}
	}
	return out, nil
}

func (b *hubBackend) Supervisors(repo string) ([]string, error) {
	if m, path := b.split(repo); m != "" {
		return b.remote(m).Supervisors(path)
	}
	return b.local.Supervisors(repo)
}

func (b *hubBackend) on(run string) *crewBackend {
	if m := b.machineOf(run); m != "" {
		return b.remote(m)
	}
	return b.local
}

func (b *hubBackend) Snapshot(run string) (*coord.Snapshot, error) { return b.on(run).Snapshot(run) }

func (b *hubBackend) Events(run string, after int64) ([]*model.Event, error) {
	return b.on(run).Events(run, after)
}

// queue keeps a call for a computer that is off, and says so.
func (b *hubBackend) queue(machine, method string, params map[string]any, kind, label, run, key string) error {
	_, err := b.hub.Enqueue(machine, method, params, label, map[string]string{"via": "discord", "kind": kind, "run": run, "key": key})
	if err != nil {
		return err
	}
	return &discordbot.Queued{Machine: machine}
}

// send makes a call on a run's computer, or queues it while the computer is
// off.
func (b *hubBackend) send(run, method string, params map[string]any, kind, label, key string) error {
	m := b.machineOf(run)
	if m == "" {
		return b.local.call(method, params, nil)
	}
	if !b.hub.Online(m) {
		return b.queue(m, method, params, kind, label, run, key)
	}
	return b.remote(m).call(method, params, nil)
}

func (b *hubBackend) Say(run, to, text, key string) error {
	return b.send(run, "message", map[string]any{"run": run, "to": to, "text": text, "key": key}, "message", "your message to "+to, key)
}

func (b *hubBackend) Reply(run, questionID, text, key string) error {
	return b.send(run, "reply", map[string]any{"run": run, "question_id": questionID, "text": text, "key": key}, "reply", "your answer", key)
}

func (b *hubBackend) Decide(run, approvalID string, approve bool, note string) error {
	label := "your approval"
	if !approve {
		label = "your rejection"
	}
	return b.send(run, "decide", map[string]any{"run": run, "approval_id": approvalID, "approve": approve, "note": note}, "decide", label, "")
}

func (b *hubBackend) Start(repo, supervisor, message string) (string, []string, error) {
	m, path := b.split(repo)
	if m == "" {
		return b.local.Start(repo, supervisor, message)
	}
	if !b.hub.Online(m) {
		name := filepath.Base(path)
		return "", nil, b.queue(m, "start_session", map[string]any{"repo": path, "supervisor": supervisor, "message": message},
			"start", "session in "+name+" ("+m+")", "", "")
	}
	run, warnings, err := b.remote(m).Start(path, supervisor, message)
	if err == nil && run != "" {
		b.remember(map[string]string{run: m})
	}
	return run, warnings, err
}

func (b *hubBackend) Act(run, action string) (string, error) {
	m := b.machineOf(run)
	if m != "" && !b.hub.Online(m) {
		return "", b.queue(m, action, map[string]any{"run": run}, "act", "/crew "+actionName(action), run, "")
	}
	return b.on(run).Act(run, action)
}

func actionName(method string) string {
	switch method {
	case "publish":
		return "pr"
	case "end_session":
		return "end"
	}
	return method
}

// Settled reports the queued work Discord asked for that has now run.
func (b *hubBackend) Settled() []discordbot.Settled {
	var out []discordbot.Settled
	for _, it := range b.hub.Queue() {
		if it.Status == hub.Queued || it.Seen || it.Origin["via"] != "discord" {
			continue
		}
		s := discordbot.Settled{Run: it.Origin["run"], Key: it.Origin["key"], Kind: it.Origin["kind"], Label: it.Label}
		switch it.Status {
		case hub.Failed:
			s.Err = it.Error
		case hub.Cancelled:
			s.Err = "cancelled"
		}
		if s.Kind == "start" && it.Status == hub.Done {
			var res struct {
				RunID string `json:"run_id"`
			}
			if json.Unmarshal(it.Result, &res) == nil && res.RunID != "" {
				b.remember(map[string]string{res.RunID: it.Machine})
			}
		}
		b.hub.MarkSeen(it.ID)
		out = append(out, s)
	}
	return out
}

// ---- the PC's end: crew link ---------------------------------------------------------

// linkMethods are the API calls a server may make on a linked computer:
// what the Discord bot and queued work need, and nothing that changes the
// computer's settings, keys or team files.
var linkMethods = map[string]bool{
	"version": true, "runs": true, "projects": true, "supervisors": true,
	"snapshot": true, "events": true, "timeline": true, "diff": true, "artifacts": true, "artifact": true,
	"message": true, "reply": true, "decide": true, "start_session": true,
	"pause": true, "resume": true, "cancel": true, "end_session": true, "publish": true, "apply": true, "extend": true,
}

// linkHandler answers the server on a linked computer.
func linkHandler(api *apiServer) func(method string, params json.RawMessage) (any, error) {
	return func(method string, params json.RawMessage) (any, error) {
		if !linkMethods[method] {
			return nil, fmt.Errorf("a server may not call %s on a linked computer", method)
		}
		return api.handle(method, params)
	}
}
