// Command crew assigns software engineering work to a team of AI agents and
// lets an operator supervise it from a terminal UI or headless CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mattn/go-isatty"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/integrations"
	"crew/internal/docref"
	"crew/internal/mcpbridge"
	"crew/internal/model"
	"crew/internal/redact"
	"crew/internal/runner"
	"crew/internal/sanitize"
	"crew/internal/store"
	"crew/internal/tui"
)

const version = "0.2.0"

func init() { integrations.ClientVersion = version }

func main() {
	code := run(os.Args[1:])
	os.Exit(code)
}

func run(args []string) int {
	if len(args) == 0 {
		if !isTTY() || !(isatty.IsTerminal(os.Stdin.Fd()) || isatty.IsCygwinTerminal(os.Stdin.Fd())) {
			printHelp()
			return exitUsage
		}
		args = []string{"home"}
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "home":
		err = cmdHome()
	case "init":
		err = cmdInit(rest)
	case "doctor":
		err = cmdDoctor(rest)
	case "run":
		err = cmdRun(rest)
	case "status":
		err = cmdStatus(rest)
	case "attach":
		err = cmdAttach(rest)
	case "logs":
		err = cmdLogs(rest)
	case "pause", "resume", "cancel":
		err = cmdControl(cmd, rest)
	case "export":
		err = cmdExport(rest)
	case "inbox":
		err = cmdInbox(rest)
	case "reply":
		err = cmdReply(rest)
	case "approve":
		err = cmdApprove(rest)
	case "message":
		err = cmdMessage(rest)
	case "task":
		err = cmdTask(rest)
	case "retry", "reassign":
		err = cmdTaskOp(cmd, rest)
	case "extend":
		err = cmdExtend(rest)
	case "config":
		err = cmdConfig(rest)
	case "mcp":
		err = cmdMCP(rest)
	case "schema":
		os.Stdout.Write(config.JSONSchema)
	case "demo":
		err = cmdDemo(rest)
	case "runner":
		err = cmdRunner(rest)
	case "mcp-bridge":
		err = mcpbridge.Run(os.Stdin, os.Stdout)
	case "agy-hook":
		err = mcpbridge.RunAgyHook(os.Stdin, os.Stdout)
	case "version", "--version", "-v":
		fmt.Printf("crew %s (adapter interface v1, team schema v%d)\n", version, config.CurrentSchema)
	case "help", "--help", "-h":
		printHelp()
	default:
		eprintf("crew: unknown command %q\n\n", cmd)
		printHelp()
		return exitUsage
	}
	if err != nil {
		var ee *exitErr
		if errors.As(err, &ee) {
			if ee.msg != "" {
				eprintf("crew: %s\n", ee.msg)
			}
			return ee.code
		}
		var ce *config.Error
		if errors.As(err, &ce) {
			eprintf("crew: %v\n", err)
			return exitUsage
		}
		eprintf("crew: %v\n", err)
		return exitFailure
	}
	return exitOK
}

func printHelp() {
	fmt.Print(`crew — run a team of AI agents on software engineering tasks

Usage:
  crew                                            home screen for the repository in this directory:
                                                  start a run, attach files with @path, open runs
  crew init [--preset claude|antigravity|mixed|grok-ollama|local|mock] [--file team.yaml]
  crew doctor [--team team.yaml] [--online] [--json]
  crew run --task "description" | --issue N  [--team team.yaml] [--repo DIR] [--base REF]
           [--headless] [--detach] [--json] [--set key=value]
  crew status [run-id] [--json]
  crew attach <run-id>
  crew logs <run-id> [--follow] [--json] [--task N]
  crew pause|resume|cancel <run-id> [--headless]
  crew export <run-id> [--format json] [-o file]

Operator commands (also available in the TUI):
  crew inbox <run-id> [--json]                    open questions and approvals
  crew reply <run-id> <question-id> <text>
  crew approve <run-id> <approval-id> [--reject] [--note text] [--edit-file plan.md]
  crew message <run-id> <agent> <text>
  crew task <run-id> <description>                add a task
  crew retry <run-id> <task>                      requeue a blocked task
  crew reassign <run-id> <task> <agent>
  crew extend <run-id> [--turns N] [--minutes M] [--revisions R]

Other:
  crew config [--team team.yaml]                  effective configuration and sources
  crew schema                                     team configuration JSON Schema
  crew mcp [server...] [--team team.yaml] [--json]
                                                  connect to the team's MCP servers (GitHub, Jenkins)
                                                  and list each tool with its policy
  crew demo [--headless]                          sample repo with scripted agents
  crew version

@path in a task, message or run description attaches that file (a spec, notes) for
every agent to read; quote paths with spaces: @"docs/my spec.md".

Exit codes: 0 completed, 1 failed, 2 usage/config error, 3 human input required,
            4 cancelled, 5 blocked by limits or blocked tasks.
State lives in $CREW_HOME (default ~/.crew).
`)
}

func home() string { return runner.Home() }

func openStore() (*store.Store, error) { return runner.OpenStore(home()) }

func findRun(st *store.Store, ref string) (*model.Run, error) {
	if ref == "" {
		return nil, usageErr("a run id is required (see crew status)")
	}
	return st.FindRun(ref)
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func isTTY() bool {
	return isatty.IsTerminal(os.Stdout.Fd()) || isatty.IsCygwinTerminal(os.Stdout.Fd())
}

func defaultTeamFile() string {
	for _, f := range []string{"team.yaml", "team.yml", ".crew/team.yaml"} {
		if _, err := os.Stat(f); err == nil {
			return f
		}
	}
	return "team.yaml"
}

// ---- init ---------------------------------------------------------------

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	preset := fs.String("preset", "claude", "")
	file := fs.String("file", "team.yaml", "")
	force := fs.Bool("force", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	body, ok := presets[*preset]
	if !ok {
		var names []string
		for k := range presets {
			names = append(names, k)
		}
		sort.Strings(names)
		return usageErr("unknown preset %q (%s)", *preset, strings.Join(names, ", "))
	}
	if _, err := os.Stat(*file); err == nil && !*force {
		return usageErr("%s already exists (use --force to overwrite)", *file)
	}
	if err := os.WriteFile(*file, []byte(body), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s (preset %s)\n", *file, *preset)
	if _, err := config.Parse([]byte(body), *file); err != nil {
		fmt.Printf("\nEdit it before running:\n%v\n", err)
	}
	fmt.Println("next: crew doctor --team " + *file)
	return nil
}

// ---- config -------------------------------------------------------------

func loadTeam(path string, sets []string) (*config.Team, error) {
	if path == "" {
		path = defaultTeamFile()
	}
	team, err := config.Load(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, usageErr("team file %s not found; create one with: crew init", path)
		}
		return nil, err
	}
	for _, s := range sets {
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			return nil, usageErr("--set expects key=value")
		}
		if err := team.Override(k, v); err != nil {
			return nil, err
		}
	}
	return team, nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func cmdConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	team := fs.String("team", "", "")
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	t, err := loadTeam(*team, nil)
	if err != nil {
		return err
	}
	if *asJSON {
		printJSON(t)
		return nil
	}
	fmt.Print(t.Effective())
	return nil
}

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
	st, err := openStore()
	if err != nil {
		return err
	}
	created, err := runner.CreateRun(ctx, st, home(), runner.CreateOptions{Repo: *repo, Goal: goal, IssueRef: issueRef, BaseRef: *base, Team: t, Documents: docs})
	st.Close()
	if err != nil {
		return err
	}
	runID := created.Run.ID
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
		if err := runner.Spawn(home(), runID); err != nil {
			return err
		}
		if *asJSON {
			printJSON(map[string]any{"run_id": runID, "branch": created.Run.Branch, "base": created.Run.BaseCommit})
		} else {
			fmt.Println(runID)
		}
		return nil
	}
	if err := runner.Spawn(home(), runID); err != nil {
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
	logPath := filepath.Join(runner.RunDir(home(), runID), "runner.log")
	logf, _ := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if logf != nil {
		defer logf.Close()
	}
	r, err := runner.Open(runner.Options{Home: home(), RunID: runID, LogOut: logf})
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

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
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

func indent(s string) string {
	s = strings.TrimSpace(s)
	return strings.ReplaceAll(s, "\n", "\n                   ")
}

// ---- runner / attach ----------------------------------------------------

func cmdRunner(args []string) error {
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	id := fs.String("run", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	r, err := runner.Open(runner.Options{Home: home(), RunID: *id, LogOut: os.Stderr})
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
	st, err := openStore()
	if err != nil {
		return err
	}
	run, err := findRun(st, pos[0])
	st.Close()
	if err != nil {
		return err
	}
	if !run.Status.Terminal() {
		if err := runner.EnsureRunner(home(), run); err != nil {
			return err
		}
	}
	return attach(run.ID)
}

func attach(runID string) error {
	if !isTTY() {
		return usageErr("attach needs a terminal; use crew logs %s --follow for non-interactive output", runID)
	}
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	err = tui.Run(tui.Options{Home: home(), RunID: runID, Store: st})
	if errors.Is(err, tui.ErrInterrupted) {
		return nil
	}
	return err
}

// ---- home ---------------------------------------------------------------

var presetInfo = []tui.Preset{
	{Name: "claude", Description: "Claude Code in every role (add more reviewers for a panel)"},
	{Name: "mixed", Description: "Claude plans, Codex develops, Gemini CLI reviews"},
	{Name: "antigravity", Description: "Google Antigravity CLI (agy) in every role"},
	{Name: "grok-ollama", Description: "Grok plans through xAI; local Ollama models develop and review"},
	{Name: "local", Description: "Ollama only: nothing leaves this machine"},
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
	st, err := openStore()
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
		}
		info.Summary = strings.Join(parts, " · ")
		return info
	}
	opts := tui.HomeOptions{
		Dir: dir, RepoRoot: root, Branch: branch, Store: st, Team: teamInfo, Presets: presetInfo,
		InitTeam: func(preset string) (string, error) {
			body, ok := presets[preset]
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
		Start: func(goal string, docs []docref.Doc) (string, error) {
			t, err := loadTeam(teamFile(), nil)
			if err != nil {
				return "", err
			}
			created, err := runner.CreateRun(context.Background(), st, home(), runner.CreateOptions{Repo: root, Goal: goal, Team: t, Documents: docs})
			if err != nil {
				return "", err
			}
			if err := runner.Spawn(home(), created.Run.ID); err != nil {
				return "", err
			}
			return created.Run.ID, nil
		},
	}
	for {
		res, err := tui.Home(opts)
		if err != nil || res.RunID == "" {
			return err
		}
		run, err := st.GetRun(res.RunID)
		if err != nil {
			return err
		}
		if !run.Status.Terminal() {
			if err := runner.EnsureRunner(home(), run); err != nil {
				return err
			}
		}
		err = tui.Run(tui.Options{Home: home(), RunID: run.ID, Store: st, Back: true})
		if errors.Is(err, tui.ErrInterrupted) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// ---- status / logs ------------------------------------------------------

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	limit := fs.Int("limit", 20, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	if len(pos) == 1 {
		run, err := findRun(st, pos[0])
		if err != nil {
			return err
		}
		s := runner.LoadStatus(st, home(), run, true)
		if *asJSON {
			printJSON(s)
			return nil
		}
		printRunDetail(st, s)
		return nil
	}
	runs, err := st.ListRuns(*limit)
	if err != nil {
		return err
	}
	var out []*runner.Status
	for _, r := range runs {
		out = append(out, runner.LoadStatus(st, home(), r, false))
	}
	if *asJSON {
		printJSON(out)
		return nil
	}
	if len(out) == 0 {
		fmt.Println("no runs yet — start one with: crew run --task \"...\"")
		return nil
	}
	fmt.Printf("%-20s %-11s %-8s %-6s %-8s %-6s %s\n", "RUN", "STATUS", "RUNNER", "TURNS", "ELAPSED", "INPUT", "GOAL")
	for _, s := range out {
		input := ""
		if n := s.Questions + s.Approvals; n > 0 {
			input = fmt.Sprintf("%d", n)
		}
		fmt.Printf("%-20s %-11s %-8s %-6d %-8s %-6s %s\n", s.Run.ID, s.Run.Status, s.Runner, s.Run.TotalTurns,
			s.Run.Elapsed(time.Now()).Round(time.Second), input, sanitize.OneLine(s.Run.Goal, 60))
	}
	return nil
}

func printRunDetail(st *store.Store, s *runner.Status) {
	r := s.Run
	fmt.Printf("run      %s\nstatus   %s %s\nrunner   %s\nrepo     %s\nbranch   %s (base %s)\nturns    %d\nelapsed  %s\n",
		r.ID, r.Status, r.StatusReason, s.Runner, r.RepoPath, r.Branch, short(r.BaseCommit), r.TotalTurns, r.Elapsed(time.Now()).Round(time.Second))
	if r.CostKnown {
		fmt.Printf("cost     $%.4f (%d in / %d out tokens)\n", r.CostUSD, r.InputTokens, r.OutputTokens)
	} else {
		fmt.Printf("usage    %d in / %d out tokens (cost unavailable)\n", r.InputTokens, r.OutputTokens)
	}
	if r.PRURL != "" {
		fmt.Printf("pr       %s\n", r.PRURL)
	}
	fmt.Printf("goal     %s\n\n", sanitize.OneLine(r.Goal, 200))
	agents, _ := st.ListAgents(r.ID)
	fmt.Println("AGENTS")
	for _, a := range agents {
		fmt.Printf("  %-12s %-9s %-12s %-6s %-16s %s\n", a.Name, a.Role, a.Backend, a.Location, a.State, sanitize.OneLine(a.StateReason, 60))
	}
	fmt.Println("TASKS")
	for _, t := range s.Tasks {
		fmt.Printf("  #%-3d %-10s %-18s %-12s %s\n", t.Seq, t.Kind, t.State.Label(), nameOf(agents, t.OwnerAgentID), sanitize.OneLine(t.Title+" "+t.StateReason, 70))
	}
	for _, a := range approvedReports(st, r.ID) {
		fmt.Printf("\nreport   %s (%d bytes, approved)\n", a.Path, a.Size)
	}
	if s.Questions+s.Approvals > 0 {
		fmt.Printf("\n%d question(s) and %d approval(s) need you: crew inbox %s\n", s.Questions, s.Approvals, r.ID)
	}
}

// approvedReports returns the reports accepted by review, in task order.
func approvedReports(st *store.Store, runID string) []*model.Artifact {
	tasks, _ := st.ListTasks(runID)
	arts, _ := st.ListArtifacts(runID)
	var out []*model.Artifact
	for _, t := range tasks {
		if t.Kind != model.KindImplement || t.ReviewedCommit == "" {
			continue
		}
		for _, a := range arts {
			if a.Kind == "report" && a.Revision == t.ReviewedCommit {
				out = append(out, a)
			}
		}
	}
	return out
}

func nameOf(agents []*model.Agent, id string) string {
	for _, a := range agents {
		if a.ID == id {
			return a.Name
		}
	}
	return ""
}

// short abbreviates a commit hash, keeping a "+wip-…" workspace suffix.
func short(s string) string {
	base, suffix := s, ""
	if i := strings.Index(s, "+"); i >= 0 {
		base, suffix = s[:i], s[i:]
	}
	if len(base) > 10 {
		base = base[:10]
	}
	return base + suffix
}

func cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	follow := fs.Bool("follow", false, "")
	fs.BoolVar(follow, "f", false, "")
	asJSON := fs.Bool("json", false, "")
	taskRef := fs.String("task", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew logs <run-id> [--follow]")
	}
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	run, err := findRun(st, pos[0])
	if err != nil {
		return err
	}
	taskID := ""
	if *taskRef != "" {
		t, err := st.FindTask(run.ID, *taskRef)
		if err != nil {
			return err
		}
		taskID = t.ID
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	var cursor int64
	for {
		evs, err := st.EventsAfter(run.ID, cursor, taskID, 1000)
		if err != nil {
			return err
		}
		for _, e := range evs {
			printEvent(e, *asJSON)
			cursor = e.Seq
		}
		if len(evs) == 1000 {
			continue
		}
		if !*follow {
			return nil
		}
		cur, err := st.GetRun(run.ID)
		if err == nil && cur.Status.Terminal() && len(evs) == 0 {
			return nil
		}
		select {
		case <-sig:
			return nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// ---- control ------------------------------------------------------------

// withRun calls the live runner, or performs the operation offline while
// holding the coordinator lease.
func withRun(ref string, live func(call func(method string, params any, out any) error) error, offline func(c *coord.Coordinator) error) (*model.Run, error) {
	st, err := openStore()
	if err != nil {
		return nil, err
	}
	run, err := findRun(st, ref)
	st.Close()
	if err != nil {
		return nil, err
	}
	if _, ok := runner.Alive(home(), run.ID); ok {
		cl, err := runner.Connect(home(), run.ID)
		if err != nil {
			return run, err
		}
		defer cl.Close()
		return run, live(cl.Call)
	}
	return run, runner.Offline(home(), run.ID, offline)
}

func cmdControl(cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	headless := fs.Bool("headless", false, "")
	asJSON := fs.Bool("json", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew %s <run-id>", cmd)
	}
	run, err := withRun(pos[0], func(call func(string, any, any) error) error {
		return call(cmd, nil, nil)
	}, func(c *coord.Coordinator) error {
		switch cmd {
		case "pause":
			return c.Pause("human")
		case "resume":
			return c.Resume("human")
		default:
			if err := c.RequestCancel("human"); err != nil {
				return err
			}
			// No runner: nothing is executing, so cancellation completes now.
			return c.FinalizeCancel(nil)
		}
	})
	if err != nil {
		return err
	}
	switch cmd {
	case "resume":
		// resume reconciles interrupted work and continues scheduling.
		if *headless || !isTTY() {
			if _, ok := runner.Alive(home(), run.ID); ok {
				eprintf("run %s resumed in its running runner; follow with: crew logs %s --follow\n", run.ID, run.ID)
				return nil
			}
			return headlessRun(run.ID, *asJSON)
		}
		if err := runner.Spawn(home(), run.ID); err != nil {
			return err
		}
		eprintf("run %s resumed\n", run.ID)
	case "pause":
		eprintf("run %s paused: no new turns will start; active turns finish at their boundary\n", run.ID)
	case "cancel":
		eprintf("cancellation requested for %s; active processes are being stopped (crew status %s)\n", run.ID, run.ID)
	}
	return nil
}

func cmdExtend(args []string) error {
	fs := flag.NewFlagSet("extend", flag.ContinueOnError)
	turns := fs.Int("turns", 0, "")
	minutes := fs.Int("minutes", 0, "")
	revisions := fs.Int("revisions", 0, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || (*turns == 0 && *minutes == 0 && *revisions == 0) {
		return usageErr("usage: crew extend <run-id> [--turns N] [--minutes M] [--revisions R]")
	}
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call("extend", map[string]any{"turns": *turns, "minutes": *minutes, "revisions": *revisions}, nil)
	}, func(c *coord.Coordinator) error {
		return c.ExtendLimits(*turns, *minutes, *revisions, "human")
	})
	if err == nil {
		eprintf("limits extended\n")
	}
	return err
}

// ---- human input --------------------------------------------------------

func cmdInbox(args []string) error {
	fs := flag.NewFlagSet("inbox", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew inbox <run-id>")
	}
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	run, err := findRun(st, pos[0])
	if err != nil {
		return err
	}
	qs, _ := st.ListQuestions(run.ID, true)
	aps, _ := st.ListApprovals(run.ID, true)
	var human []*model.Question
	for _, q := range qs {
		if q.Addressee == model.HumanName {
			human = append(human, q)
		}
	}
	if *asJSON {
		printJSON(map[string]any{"questions": human, "approvals": aps})
		return nil
	}
	if len(human)+len(aps) == 0 {
		fmt.Println("nothing needs your input")
		return nil
	}
	for _, q := range human {
		fmt.Printf("QUESTION %s from %s (task %s)\n  %s\n  answer: crew reply %s %s \"...\"\n\n", q.ID, q.Asker, q.TaskID,
			sanitize.Terminal(strings.ReplaceAll(q.Text, "\n", "\n  ")), run.ID, q.ID)
	}
	plans, _ := st.ListPlans(run.ID)
	for _, a := range aps {
		fmt.Printf("APPROVAL %s [%s] requested by %s\n  action:   %s\n  target:   %s\n  revision: %s\n", a.ID, a.Kind, a.Requester,
			sanitize.OneLine(a.Action, 200), sanitize.OneLine(a.Target, 200), a.Revision)
		if a.Kind == model.ApprovePlan {
			for _, p := range plans {
				if p.Status == "proposed" {
					fmt.Printf("\n  Plan v%d by %s: %s\n\n%s\n\n  Acceptance criteria:\n", p.Version, p.Author, sanitize.Terminal(p.Summary), sanitize.Terminal(p.Body))
					for i, c := range p.Criteria {
						fmt.Printf("   %d. %s\n", i+1, sanitize.Terminal(c))
					}
				}
			}
		} else if len(a.Args) > 2 {
			fmt.Printf("  args:     %s\n", sanitize.OneLine(string(a.Args), 300))
		}
		fmt.Printf("\n  decide: crew approve %s %s [--reject] [--note \"...\"] [--edit-file plan.md]\n\n", run.ID, a.ID)
	}
	return nil
}

func cmdReply(args []string) error {
	fs := flag.NewFlagSet("reply", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 3 {
		return usageErr("usage: crew reply <run-id> <question-id> <text>")
	}
	text := strings.Join(pos[2:], " ")
	key := "cli-" + pos[1] + "-" + fmt.Sprint(time.Now().UnixNano())
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call("reply", map[string]any{"question_id": pos[1], "text": text, "key": key}, nil)
	}, func(c *coord.Coordinator) error {
		_, err := c.Reply(model.HumanName, pos[1], text, key)
		return err
	})
	if err == nil {
		eprintf("reply recorded\n")
	}
	return err
}

func cmdApprove(args []string) error {
	fs := flag.NewFlagSet("approve", flag.ContinueOnError)
	reject := fs.Bool("reject", false, "")
	note := fs.String("note", "", "")
	editFile := fs.String("edit-file", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usageErr("usage: crew approve <run-id> <approval-id> [--reject] [--note text] [--edit-file plan.md]")
	}
	edited := ""
	if *editFile != "" {
		b, err := os.ReadFile(*editFile)
		if err != nil {
			return err
		}
		edited = string(b)
	}
	run, err := withRun(pos[0], func(call func(string, any, any) error) error {
		return call("decide", map[string]any{"approval_id": pos[1], "approve": !*reject, "note": *note, "edited": edited}, nil)
	}, func(c *coord.Coordinator) error {
		return c.DecideApproval(pos[1], !*reject, *note, edited, model.HumanName)
	})
	if err != nil {
		return err
	}
	verb := "approved"
	if *reject {
		verb = "rejected"
	}
	eprintf("%s %s; continue with: crew resume %s\n", verb, pos[1], run.ID)
	return nil
}

func cmdMessage(args []string) error {
	fs := flag.NewFlagSet("message", flag.ContinueOnError)
	taskRef := fs.String("task", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 3 {
		return usageErr("usage: crew message <run-id> <agent> <text>")
	}
	text := strings.Join(pos[2:], " ")
	key := "cli-msg-" + fmt.Sprint(time.Now().UnixNano())
	docs, err := runDocs(pos[0], text)
	if err != nil {
		return err
	}
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call("message", map[string]any{"to": pos[1], "task_id": *taskRef, "text": text, "key": key, "documents": docs}, nil)
	}, func(c *coord.Coordinator) error {
		_, err := c.HumanMessage(pos[1], *taskRef, text, key, docs...)
		return err
	})
	if err == nil {
		eprintf("message queued for %s\n", pos[1])
	}
	return err
}

func cmdTask(args []string) error {
	fs := flag.NewFlagSet("task", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usageErr("usage: crew task <run-id> <description>")
	}
	desc := strings.Join(pos[1:], " ")
	docs, err := runDocs(pos[0], desc)
	if err != nil {
		return err
	}
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call("create_task", map[string]any{"text": desc, "documents": docs}, nil)
	}, func(c *coord.Coordinator) error {
		_, err := c.CreateTask(desc, model.HumanName, docs...)
		return err
	})
	if err == nil {
		eprintf("task created\n")
	}
	return err
}

// runDocs resolves @path references for a message or task in a run.
func runDocs(ref, text string) ([]docref.Doc, error) {
	st, err := openStore()
	if err != nil {
		return nil, err
	}
	run, err := findRun(st, ref)
	st.Close()
	if err != nil {
		return nil, err
	}
	docs, err := resolveDocs(text, run.RepoPath)
	if err != nil {
		return nil, usageErr("%v", err)
	}
	return docs, nil
}

func cmdTaskOp(cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if (cmd == "retry" && len(pos) != 2) || (cmd == "reassign" && len(pos) != 3) {
		return usageErr("usage: crew retry <run-id> <task> | crew reassign <run-id> <task> <agent>")
	}
	agent := ""
	if len(pos) == 3 {
		agent = pos[2]
	}
	_, err = withRun(pos[0], func(call func(string, any, any) error) error {
		return call(cmd, map[string]any{"task_id": pos[1], "agent": agent}, nil)
	}, func(c *coord.Coordinator) error {
		if cmd == "retry" {
			return c.RetryTask(pos[1], model.HumanName)
		}
		return c.Reassign(pos[1], agent, model.HumanName)
	})
	if err == nil {
		eprintf("%s recorded\n", cmd)
	}
	return err
}

// ---- export -------------------------------------------------------------

func cmdExport(args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	format := fs.String("format", "json", "")
	out := fs.String("o", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew export <run-id> --format json [-o file]")
	}
	if *format != "json" {
		return usageErr("unsupported format %q (json)", *format)
	}
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	run, err := findRun(st, pos[0])
	if err != nil {
		return err
	}
	e, err := coord.BuildExport(&st.Q, run.ID)
	if err != nil {
		return err
	}
	// Exports follow the same redaction rules as persisted logs.
	red := redact.New()
	if cfg, err := config.FromSnapshot(run.ConfigJSON); err == nil {
		for _, a := range cfg.Agents {
			if a.APIKeyEnv != "" {
				red.AddEnv(a.APIKeyEnv)
			}
		}
		if cfg.Publish.TokenEnv != "" {
			red.AddEnv(cfg.Publish.TokenEnv)
		}
	}
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	b = red.Bytes(b)
	if *out == "" {
		os.Stdout.Write(b)
		fmt.Println()
		return nil
	}
	if err := os.WriteFile(*out, b, 0o600); err != nil {
		return err
	}
	eprintf("exported %s to %s (%d events, %d checks)\n", run.ID, *out, len(e.Events), len(e.Checks))
	return nil
}
