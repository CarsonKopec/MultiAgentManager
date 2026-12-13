// Sessions: a conversation with one of the team's supervisors instead of a
// run with a fixed goal (see model.SessionPrefix). crew session start opens
// one, crew session chat talks in the terminal, and the apps show it as a
// chat. The supervisor takes requests on, sends the work to its workers and
// reports back; the session stays open until crew session end.

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/model"
	"crew/internal/runner"
)

// startSessionOpts are the inputs of a new session.
type startSessionOpts struct {
	Repo       string
	Team       string // team file; empty: the repository's
	Base       string
	Supervisor string // empty: the team's default supervisor
	Title      string
	Sets       []string
}

// createSession records a session and starts its runner.
func createSession(o startSessionOpts) (*runner.Created, string, error) {
	root := gitRoot(o.Repo)
	if root == "" {
		return nil, "", fmt.Errorf("%s is not inside a git repository", o.Repo)
	}
	teamFile := o.Team
	switch {
	case teamFile == "":
		teamFile = teamFileIn(o.Repo, root)
		if teamFile == "" {
			return nil, "", fmt.Errorf("no team.yaml in %s; create one with: crew init", root)
		}
	case !filepath.IsAbs(teamFile):
		teamFile = filepath.Join(o.Repo, teamFile)
	}
	team, err := loadTeam(teamFile, o.Sets)
	if err != nil {
		return nil, "", err
	}
	if o.Supervisor != "" {
		if a := team.Agents[o.Supervisor]; a == nil || a.Role != config.RoleSupervisor {
			return nil, "", fmt.Errorf("%q is not one of the team's supervisors (%s)", o.Supervisor, strings.Join(supervisorNames(team), ", "))
		}
	}
	dir, err := repoState(root)
	if err != nil {
		return nil, "", err
	}
	st, err := runner.OpenStore(dir)
	if err != nil {
		return nil, "", err
	}
	created, err := runner.CreateRun(context.Background(), st, dir, runner.CreateOptions{Repo: o.Repo, Goal: o.Title, BaseRef: o.Base, Team: team,
		Planner: o.Supervisor, Session: true})
	st.Close()
	if err != nil {
		return nil, "", err
	}
	rememberRun(created.Run.ID, dir)
	if err := runner.Spawn(dir, created.Run.ID); err != nil {
		return nil, "", err
	}
	return created, dir, nil
}

func supervisorNames(t *config.Team) []string {
	var out []string
	for _, n := range t.AgentOrder {
		if a := t.Agents[n]; a != nil && a.Role == config.RoleSupervisor && a.Permissions == config.PermPlan {
			out = append(out, n)
		}
	}
	return out
}

// startSession answers the API's start_session method: {repo, team?, base?,
// supervisor?, title?, message?}. The message, if any, is the first thing
// said to the supervisor.
func (s *apiServer) startSession(params json.RawMessage) (any, error) {
	var p struct {
		Repo       string `json:"repo"`
		Team       string `json:"team"`
		Base       string `json:"base"`
		Supervisor string `json:"supervisor"`
		Title      string `json:"title"`
		Message    string `json:"message"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("invalid params: %w", err)
		}
	}
	if p.Repo == "" {
		return nil, errors.New("start_session needs a repo")
	}
	if p.Title == "" && p.Message != "" {
		p.Title = firstLine(p.Message, 70)
	}
	created, _, err := createSession(startSessionOpts{Repo: p.Repo, Team: p.Team, Base: p.Base, Supervisor: p.Supervisor, Title: p.Title})
	if err != nil {
		return nil, err
	}
	run := created.Run
	lead := run.SessionLead()
	out := map[string]any{"run_id": run.ID, "branch": run.Branch, "base": run.BaseCommit, "supervisor": lead, "warnings": nonNil(created.Warnings)}
	if strings.TrimSpace(p.Message) != "" {
		msg, _ := json.Marshal(map[string]any{"run": run.ID, "to": lead, "text": p.Message, "key": "first-" + run.ID})
		if _, err := s.handle("message", msg); err != nil {
			out["message_error"] = err.Error()
		}
	}
	return out, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > n {
		s = string(r[:n-1]) + "…"
	}
	return s
}

// cmdSession is crew session start|chat|say|pr|end.
func cmdSession(args []string) error {
	if len(args) == 0 {
		return usageErr("usage: crew session start|chat|say|pr|end ...")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "start":
		fs := flag.NewFlagSet("session start", flag.ContinueOnError)
		repo := fs.String("repo", ".", "")
		team := fs.String("team", "", "")
		base := fs.String("base", "", "")
		sup := fs.String("supervisor", "", "")
		title := fs.String("title", "", "")
		chat := fs.Bool("chat", false, "")
		var sets multiFlag
		fs.Var(&sets, "set", "")
		pos, err := parse(fs, rest)
		if err != nil {
			return err
		}
		first := strings.Join(pos, " ")
		if *title == "" && first != "" {
			*title = firstLine(first, 70)
		}
		created, dir, err := createSession(startSessionOpts{Repo: *repo, Team: *team, Base: *base, Supervisor: *sup, Title: *title, Sets: sets})
		if err != nil {
			return err
		}
		run := created.Run
		eprintf("session %s with %s on branch %s\n", run.ID, run.SessionLead(), run.Branch)
		for _, w := range created.Warnings {
			eprintf("warning: %s\n", w)
		}
		if first != "" {
			if err := sayInSession(run, dir, first); err != nil {
				return err
			}
		}
		if *chat {
			return chatSession(run.ID)
		}
		fmt.Println(run.ID)
		return nil
	case "chat":
		if len(rest) != 1 {
			return usageErr("usage: crew session chat <session>")
		}
		return chatSession(rest[0])
	case "say":
		if len(rest) < 2 {
			return usageErr("usage: crew session say <session> <text>")
		}
		run, dir, err := locateRun(rest[0])
		if err != nil {
			return err
		}
		return sayInSession(run, dir, strings.Join(rest[1:], " "))
	case "pr":
		if len(rest) != 1 {
			return usageErr("usage: crew session pr <session>")
		}
		var out struct {
			Message string `json:"message"`
		}
		_, err := withRun(rest[0], func(call func(string, any, any) error) error {
			return call("publish", nil, &out)
		}, func(c *coord.Coordinator) error {
			var err error
			out.Message, err = c.PublishSession(model.HumanName)
			return err
		})
		if err == nil {
			eprintf("%s\n", out.Message)
		}
		return err
	case "end":
		if len(rest) != 1 {
			return usageErr("usage: crew session end <session>")
		}
		_, err := withRun(rest[0], func(call func(string, any, any) error) error {
			return call("end_session", nil, nil)
		}, func(c *coord.Coordinator) error { return c.EndSession(model.HumanName) })
		if err == nil {
			eprintf("session ended\n")
		}
		return err
	}
	return usageErr("unknown crew session command %q (start, chat, say, pr, end)", sub)
}

// sayInSession sends text to a session's supervisor and makes sure a runner
// serves the session, since an idle session has none.
func sayInSession(run *model.Run, dir, text string) error {
	if !run.IsSession() {
		return fmt.Errorf("%s is a run, not a session; use crew message", run.ID)
	}
	if run.Status.Terminal() {
		return fmt.Errorf("session %s has ended", run.ID)
	}
	_ = runner.EnsureRunner(dir, run)
	docs, err := runDocs(run.ID, text)
	if err != nil {
		return err
	}
	key := "cli-say-" + fmt.Sprint(time.Now().UnixNano())
	lead := run.SessionLead()
	_, err = withRun(run.ID, func(call func(string, any, any) error) error {
		return call("message", map[string]any{"to": lead, "text": text, "key": key, "documents": docs}, nil)
	}, func(c *coord.Coordinator) error {
		_, err := c.HumanMessage(lead, "", text, key, docs...)
		return err
	})
	return err
}

// chatSession is a conversation with a session's supervisor in the
// terminal: each line is a message; replies and crew's notes are printed as
// they arrive. An empty line or ctrl+d leaves (the session stays open).
func chatSession(ref string) error {
	run, dir, err := locateRun(ref)
	if err != nil {
		return err
	}
	if !run.IsSession() {
		return fmt.Errorf("%s is a run, not a session", run.ID)
	}
	lead := run.SessionLead()
	seen, asked := map[string]bool{}, map[string]bool{}
	printNew := func(quiet bool) (*coord.Snapshot, error) {
		var snap *coord.Snapshot
		err := runner.ReadOnly(dir, run.ID, func(c *coord.Coordinator) error {
			var err error
			snap, err = c.Snapshot()
			return err
		})
		if err != nil {
			return nil, err
		}
		for _, m := range snap.Conversation {
			if seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			if quiet || m.Sender == model.HumanName {
				continue
			}
			who := m.Sender
			if who == "coordinator" {
				who = "crew"
			}
			fmt.Printf("\n%s: %s\n", who, strings.TrimSpace(m.Body))
		}
		return snap, nil
	}
	snap, err := printNew(false)
	if err != nil {
		return err
	}
	fmt.Printf("\nTalking with %s in session %s. Empty line to leave; the session stays open (crew session end %s).\n", lead, run.ID, run.ID)
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64<<10), 1<<20)
	for {
		if snap.Run.Status.Terminal() {
			fmt.Printf("The session has ended (%s).\n", snap.Run.StatusReason)
			return nil
		}
		fmt.Print("\nyou: ")
		if !in.Scan() {
			return nil
		}
		text := strings.TrimSpace(in.Text())
		if text == "" {
			return nil
		}
		if err := sayInSession(snap.Run, dir, text); err != nil {
			fmt.Fprintf(os.Stderr, "not sent: %v\n", err)
			continue
		}
		// Wait for the answer: the first new message from the supervisor
		// or crew, or a new question or approval for the human.
		deadline := time.Now().Add(30 * time.Minute)
		fmt.Printf("(%s is thinking…)\n", lead)
		for time.Now().Before(deadline) {
			time.Sleep(1500 * time.Millisecond)
			before := len(seen)
			if snap, err = printNew(false); err != nil {
				return err
			}
			if newAsks(snap, asked, run.ID) || snap.Run.Status.Terminal() {
				break
			}
			if answered := len(seen) > before && lastFrom(snap) != model.HumanName; answered {
				break
			}
		}
	}
}

// lastFrom is who wrote the conversation's latest message.
func lastFrom(snap *coord.Snapshot) string {
	if n := len(snap.Conversation); n > 0 {
		return snap.Conversation[n-1].Sender
	}
	return ""
}

// newAsks prints questions and approvals for the human not shown before.
func newAsks(snap *coord.Snapshot, asked map[string]bool, runID string) bool {
	found := false
	for _, q := range snap.Questions {
		if q.Addressee == model.HumanName && !asked[q.ID] {
			asked[q.ID], found = true, true
			fmt.Printf("\nQuestion %s from %s: %s\n(answer: crew reply %s %s <text>)\n", q.ID, q.Asker, q.Text, runID, q.ID)
		}
	}
	for _, a := range snap.Approvals {
		if !asked[a.ID] {
			asked[a.ID], found = true, true
			fmt.Printf("\nWaiting for your approval: %s\n(crew approve %s %s, or --reject)\n", a.Action, runID, a.ID)
		}
	}
	return found
}
