// Commands that start or open runs: the home screen, run, attach, demo and
// the background runner.

package main

import (
	"context"
	"crew/internal/docref"
	"crew/internal/model"
	"crew/internal/runner"
	"crew/internal/sanitize"
	"crew/internal/teambuild"
	"crew/internal/tui"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
)

// ---- run ----------------------------------------------------------------

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	task := fs.String("task", "", "")
	issue := fs.String("issue", "", "")
	team := fs.String("team", "", "")
	repo := fs.String("repo", ".", "")
	base := fs.String("base", "", "")
	headless := fs.Bool("headless", false, "")
	detach := fs.Bool("detach", false, "")
	asJSON := fs.Bool("json", false, "")
	var sets multiFlag
	fs.Var(&sets, "set", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *task == "" && len(pos) > 0 {
		*task = strings.Join(pos, " ")
	}
	if (*task == "") == (*issue == "") {
		return usageErr("specify exactly one of --task or --issue")
	}
	t, err := loadTeam(*team, sets)
	if err != nil {
		return err
	}
	ctx := context.Background()
	goal, issueRef := *task, ""
	var docs []docref.Doc
	if *issue != "" {
		goal, issueRef, err = fetchIssue(*repo, *issue)
		if err != nil {
			return err
		}
	} else if docs, err = resolveDocs(goal, *repo); err != nil {
		return usageErr("%v", err)
	}
	dir, err := repoState(*repo)
	if err != nil {
		return err
	}
	st, err := runner.OpenStore(dir)
	if err != nil {
		return err
	}
	created, err := runner.CreateRun(ctx, st, dir, runner.CreateOptions{Repo: *repo, Goal: goal, IssueRef: issueRef, BaseRef: *base, Team: t, Documents: docs})
	st.Close()
	if err != nil {
		return err
	}
	runID := created.Run.ID
	rememberRun(runID, dir)
	if !*asJSON {
		eprintf("run %s created on branch %s (base %s)\n", runID, created.Run.Branch, created.Run.BaseCommit[:10])
		for _, d := range docs {
			eprintf("attached %s (%s)\n", d.Name, docref.Size(len(d.Content)))
		}
		for _, w := range created.Warnings {
			eprintf("warning: %s\n", w)
		}
	}
	switch {
	case *headless || (!isTTY() && !*detach):
		return headlessRun(runID, *asJSON)
	case *detach:
		if err := runner.Spawn(dir, runID); err != nil {
			return err
		}
		if *asJSON {
			printJSON(map[string]any{"run_id": runID, "branch": created.Run.Branch, "base": created.Run.BaseCommit})
		} else {
			fmt.Println(runID)
		}
		return nil
	}
	if err := runner.Spawn(dir, runID); err != nil {
		return err
	}
	return attach(runID)
}

// resolveDocs reads the files referenced with @path in text. Relative paths
// resolve against the current directory; names are relative to the
// repository that contains dir.
func resolveDocs(text, dir string) ([]docref.Doc, error) {
	cwd, _ := os.Getwd()
	return docref.Resolve(text, cwd, gitRoot(dir))
}

// gitRoot returns the top level of the repository containing dir, or "".
func gitRoot(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return filepath.Clean(filepath.FromSlash(strings.TrimSpace(string(out))))
}

func fetchIssue(repo, num string) (string, string, error) {
	cmd := exec.Command("gh", "issue", "view", num, "--json", "number,title,body,url")
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		msg := err.Error()
		if errors.As(err, &ee) {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return "", "", fmt.Errorf("cannot read issue %s with gh: %s", num, msg)
	}
	var is struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		URL    string `json:"url"`
	}
	if err := json.Unmarshal(out, &is); err != nil {
		return "", "", err
	}
	goal := fmt.Sprintf("%s (issue #%d)\n\n%s\n\nIssue: %s", is.Title, is.Number, is.Body, is.URL)
	return goal, is.URL, nil
}

// headlessRun coordinates the run in this process and streams events. It
// returns when the run ends or cannot progress without a human.
func headlessRun(runID string, asJSON bool) error {
	home := runHome(runID)
	logPath := filepath.Join(runner.RunDir(home, runID), "runner.log")
	logf, _ := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if logf != nil {
		defer logf.Close()
	}
	r, err := runner.Open(runner.Options{Home: home, RunID: runID, LogOut: logf})
	if err != nil {
		return err
	}
	defer r.St.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	idleReason := ""
	r.OnIdle = func(reason string) {
		idleReason = reason
		cancel()
	}
	sub := r.Bus.Subscribe(8192)
	go func() {
		for e := range sub.C {
			printEvent(e, asJSON)
		}
	}()
	interrupted := false
	go func() {
		select {
		case <-sig:
			interrupted = true
			eprintf("\ninterrupt: detaching (the run stays resumable: crew resume %s)\n", runID)
			cancel()
		case <-ctx.Done():
		}
	}()
	err = r.Run(ctx)
	sub.Close()
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	run, _ := r.St.GetRun(runID)
	if !asJSON && run.Status == model.RunCompleted {
		for _, a := range approvedReports(r.St, runID) {
			if b, err := os.ReadFile(a.Path); err == nil {
				fmt.Printf("\n%s\n", sanitize.Terminal(strings.TrimSpace(string(b))))
			}
		}
	}
	return finalStatus(run, idleReason, interrupted, asJSON)
}

func finalStatus(run *model.Run, idle string, interrupted, asJSON bool) error {
	code := exitOK
	switch run.Status {
	case model.RunCompleted:
		code = exitOK
	case model.RunFailed:
		code = exitFailure
	case model.RunCancelled:
		code = exitCancelled
	case model.RunBlocked:
		code = exitBlocked
	default:
		switch {
		case strings.HasPrefix(idle, "waiting for human"), idle == "paused", interrupted:
			code = exitInput
		case idle != "":
			code = exitBlocked
		}
	}
	if asJSON {
		printJSON(map[string]any{"run_id": run.ID, "status": run.Status, "reason": firstNonEmpty(idle, run.StatusReason), "pr_url": run.PRURL, "exit_code": code})
	} else {
		eprintf("run %s: %s", run.ID, run.Status)
		if r := firstNonEmpty(idle, run.StatusReason); r != "" {
			eprintf(" — %s", r)
		}
		eprintf("\n")
		if code == exitInput {
			eprintf("answer with: crew inbox %s, then: crew resume %s --headless\n", run.ID, run.ID)
		}
		if run.PRURL != "" {
			eprintf("draft pull request: %s\n", run.PRURL)
		}
	}
	if code == exitOK {
		return nil
	}
	return &exitErr{code: code}
}

func printEvent(e *model.Event, asJSON bool) {
	if asJSON {
		b, _ := json.Marshal(e)
		fmt.Println(string(b))
		return
	}
	if e.Type == model.EvTurnText {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		fmt.Printf("%s %-9s %s\n", e.CreatedAt.Local().Format("15:04:05"), sanitize.OneLine(e.Actor, 9), sanitize.Terminal(indent(p.Text)))
		return
	}
	fmt.Printf("%s %-9s %s\n", e.CreatedAt.Local().Format("15:04:05"), sanitize.OneLine(e.Actor, 9), sanitize.OneLine(e.Summary, 200))
}

// ---- runner / attach ----------------------------------------------------

func cmdRunner(args []string) error {
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	id := fs.String("run", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	r, err := runner.Open(runner.Options{Home: runHome(*id), RunID: *id, LogOut: os.Stderr})
	if err != nil {
		return err
	}
	defer r.St.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	go func() {
		<-sig
		cancel()
	}()
	err = r.Run(ctx)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func cmdAttach(args []string) error {
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew attach <run-id>")
	}
	run, err := findRun(pos[0])
	if err != nil {
		return err
	}
	if !run.Status.Terminal() {
		if err := runner.EnsureRunner(runHome(run.ID), run); err != nil {
			return err
		}
	}
	return attach(run.ID)
}

func attach(runID string) error {
	if !isTTY() {
		return usageErr("attach needs a terminal; use crew logs %s --follow for non-interactive output", runID)
	}
	dir := runHome(runID)
	st, err := runner.OpenStore(dir)
	if err != nil {
		return err
	}
	defer st.Close()
	err = tui.Run(tui.Options{Home: dir, RunID: runID, Store: st})
	if errors.Is(err, tui.ErrInterrupted) {
		return nil
	}
	return err
}

// ---- home ---------------------------------------------------------------

var presetInfo = []tui.Preset{
	{Name: "lowest-tokens", Description: "Team builder: Claude on its cheapest model at low effort, with tight limits"},
	{Name: "balanced", Description: "Team builder: an Opus supervisor and reviewer, two Sonnet workers and a Haiku helper"},
	{Name: "best-quality", Description: "Team builder: Claude's strongest model for each role at high effort, with a review panel"},
	{Name: "local-only", Description: "Team builder: this machine's Ollama models, in a container with no network"},
	{Name: "claude", Description: "Claude Code in every role: a supervisor, a worker and a reviewer"},
	{Name: "supervised", Description: "Claude: a supervisor, two large workers and a small one build in parallel, then the supervisor checks the result"},
	{Name: "mixed", Description: "Claude supervises, Codex builds, Gemini CLI reviews"},
	{Name: "antigravity", Description: "Google Antigravity CLI (agy) in every role"},
	{Name: "grok-ollama", Description: "Grok supervises through xAI; local Ollama models build and review"},
	{Name: "local", Description: "Ollama only: nothing leaves this machine"},
	{Name: "company", Description: "Claude runs recurring marketing and engineering jobs; an operations agent answers routine questions"},
	{Name: "proxmox", Description: "Claude reports on a Proxmox VE cluster every day (health) and week (backups), read-only"},
	{Name: "mock", Description: "scripted agents: try the workflow with no credentials"},
}

// cmdHome is what a bare `crew` runs in a terminal: a home screen for the
// repository in the current directory. Starting or opening a run attaches to
// it; q there comes back here.
func cmdHome() error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	root := gitRoot(dir)
	if root == "" {
		return usageErr("%s is not inside a git repository. Run crew in a repository (git init creates one), or see crew help", dir)
	}
	branch := ""
	if out, err := exec.Command("git", "-C", root, "branch", "--show-current").Output(); err == nil {
		branch = strings.TrimSpace(string(out))
	}
	state, err := repoState(root)
	if err != nil {
		return err
	}
	st, err := runner.OpenStore(state)
	if err != nil {
		return err
	}
	defer st.Close()
	teamFile := func() string {
		for _, d := range []string{dir, root} {
			for _, f := range []string{"team.yaml", "team.yml", filepath.Join(".crew", "team.yaml")} {
				p := filepath.Join(d, f)
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
		return ""
	}
	teamInfo := func() tui.TeamInfo {
		f := teamFile()
		if f == "" {
			return tui.TeamInfo{Missing: true, Problem: "no team.yaml in this repository yet"}
		}
		name, _ := filepath.Rel(root, f)
		info := tui.TeamInfo{File: filepath.ToSlash(name)}
		t, err := loadTeam(f, nil)
		if err != nil {
			info.Problem = fmt.Sprintf("%s: %s (fix it, then press ctrl+r)", info.File, strings.ReplaceAll(err.Error(), "\n", " "))
			return info
		}
		var parts []string
		for _, n := range t.AgentOrder {
			a := t.Agents[n]
			s := n + " " + a.Backend
			if a.Model != "" {
				s += "/" + a.Model
			}
			parts = append(parts, s)
			info.Agents = append(info.Agents, tui.TeamAgent{Name: n, Role: a.Role, Backend: a.Backend, Model: a.Model})
		}
		info.Summary = strings.Join(parts, " · ")
		if t.Execution.Mode == "local" {
			info.Warning = "agent commands run directly on this machine, with no sandbox (execution.mode: local); crew doctor shows how to use containers"
		}
		return info
	}
	opts := tui.HomeOptions{
		Dir: dir, RepoRoot: root, Branch: branch, Store: st, Team: teamInfo, Presets: presetInfo,
		InitTeam: func(preset string) (string, error) {
			body, ok := presets[preset]
			if _, built := teambuild.Find(preset); built {
				out, err := buildTeamFile(context.Background(), teambuild.Spec{Preset: preset}, false)
				if err != nil {
					return "", err
				}
				body, ok = string(out), true
			}
			if !ok {
				return "", fmt.Errorf("unknown preset %q", preset)
			}
			p := filepath.Join(root, "team.yaml")
			if _, err := os.Stat(p); err == nil {
				return "", fmt.Errorf("%s already exists", p)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				return "", err
			}
			return "team.yaml", nil
		},
		Cancel: cancelRun,
		Start: func(goal string, docs []docref.Doc) (string, error) {
			t, err := loadTeam(teamFile(), nil)
			if err != nil {
				return "", err
			}
			created, err := runner.CreateRun(context.Background(), st, state, runner.CreateOptions{Repo: root, Goal: goal, Team: t, Documents: docs})
			if err != nil {
				return "", err
			}
			rememberRun(created.Run.ID, state)
			if err := runner.Spawn(state, created.Run.ID); err != nil {
				return "", err
			}
			return created.Run.ID, nil
		},
	}
	for {
		opts.Notice = legacyNotice(root)
		res, err := tui.Home(opts)
		if err != nil || res.RunID == "" {
			return err
		}
		run, err := st.GetRun(res.RunID)
		if err != nil {
			return err
		}
		if !run.Status.Terminal() {
			if err := runner.EnsureRunner(state, run); err != nil {
				return err
			}
		}
		err = tui.Run(tui.Options{Home: state, RunID: run.ID, Store: st, Back: true})
		if errors.Is(err, tui.ErrInterrupted) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

const demoGo = `package main

import "fmt"

// Greeting returns the greeting printed by the status command.
func Greeting(name string) string {
	return "hello, " + name
}

func main() {
	fmt.Println(Greeting("crew"))
}
`

// cmdDemo creates a sample repository and runs the scripted mock team, so
// the whole workflow can be explored without credentials.
func cmdDemo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	headless := fs.Bool("headless", false, "")
	backend := fs.String("backend", "mock", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	dir := filepath.Join(firstNonEmpty(runner.SharedHome(), runner.UserDir()), "demo", time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	git := func(a ...string) error {
		cmd := exec.Command("git", a...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=crew demo", "GIT_AUTHOR_EMAIL=demo@localhost", "GIT_COMMITTER_NAME=crew demo", "GIT_COMMITTER_EMAIL=demo@localhost")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %v: %s", a, err, out)
		}
		return nil
	}
	if err := git("init", "-q"); err != nil {
		return err
	}
	_ = os.WriteFile(filepath.Join(dir, "main.go"), []byte(demoGo), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n\nA tiny program used by `crew demo`.\n"), 0o644)
	if err := git("add", "."); err != nil {
		return err
	}
	if err := git("commit", "-q", "-m", "initial demo project"); err != nil {
		return err
	}
	var body string
	switch *backend {
	case "mock":
		body = presets["mock"]
	case "claude":
		body = presets["claude"]
	default:
		return usageErr("demo supports --backend mock or claude")
	}
	teamPath := filepath.Join(dir, "team.yaml")
	if err := os.WriteFile(teamPath, []byte(body), 0o644); err != nil {
		return err
	}
	_ = git("add", "team.yaml")
	_ = git("commit", "-q", "-m", "add crew team")
	eprintf("demo repository: %s\n", dir)
	runArgs := []string{"--repo", dir, "--team", teamPath, "--task", "Add a --json flag to the status output so scripts can parse it"}
	if *headless {
		runArgs = append(runArgs, "--headless")
	}
	return cmdRun(runArgs)
}
