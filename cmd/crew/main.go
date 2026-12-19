// Command crew assigns software engineering work to a team of AI agents and
// lets an operator supervise it from a terminal UI or headless CLI.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/mattn/go-isatty"

	"crew/internal/config"
	"crew/internal/coord"
	"crew/internal/integrations"
	"crew/internal/keys"
	"crew/internal/mcpbridge"
	"crew/internal/model"
	"crew/internal/runner"
)

const version = "0.4.1"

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
	if loadsKeys(cmd) {
		// Keys saved in the system keychain (the desktop app's Setup page,
		// crew keys) join the environment, so everything below reads them
		// like any environment variable.
		if err := keys.Load(); err != nil {
			eprintf("crew: %v\n", err)
		}
	}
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
	case "session":
		err = cmdSession(rest)
	case "discord":
		err = cmdDiscord(rest)
	case "server":
		err = cmdServer(rest)
	case "link":
		err = cmdLink(rest)
	case "hub":
		err = cmdHub(rest)
	case "queue":
		err = cmdQueue(rest)
	case "projects":
		err = cmdProjects(rest)
	case "task":
		err = cmdTask(rest)
	case "retry", "reassign":
		err = cmdTaskOp(cmd, rest)
	case "extend":
		err = cmdExtend(rest)
	case "apply":
		err = cmdApply(rest)
	case "delete":
		err = cmdDelete(rest)
	case "prune":
		err = cmdPrune(rest)
	case "migrate":
		err = cmdMigrate(rest)
	case "config":
		err = cmdConfig(rest)
	case "schema":
		os.Stdout.Write(config.JSONSchema)
	case "automate":
		err = cmdAutomate(rest)
	case "keys":
		err = cmdKeys(rest)
	case "models":
		err = cmdModels(rest)
	case "mcp":
		err = cmdMCP(rest)
	case "plugins", "plugin":
		err = cmdPlugins(rest)
	case "proxmox":
		err = cmdProxmox(rest)
	case "api":
		err = cmdAPI(rest)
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

// loadsKeys says whether a command gets the saved keys: everything that may
// start agents, MCP servers or publishing does. The bridge an agent starts
// does not, nor do answers that need no credentials.
func loadsKeys(cmd string) bool {
	switch cmd {
	case "mcp-bridge", "agy-hook", "version", "--version", "-v", "help", "--help", "-h", "schema", "keys", "hub", "queue", "proxmox":
		return false
	}
	return true
}

func printHelp() {
	fmt.Print(`crew — run a team of AI agents on software engineering tasks

Start
  crew                                  home screen for the repository in this directory:
                                        start a run (attach files with @path), open runs
  crew run --task "description" | --issue N
           [--team team.yaml] [--repo DIR] [--base REF] [--headless] [--detach] [--json] [--set key=value]
  crew attach <run>                     reopen a run in the TUI (starts its runner if needed)
  crew demo [--headless]                sample repository with scripted agents

Talk with a supervisor (a session: no fixed goal; it takes your requests on,
sends the work to its workers and reports back, until you end it)
  crew session start [--supervisor NAME] [--team team.yaml] [--chat] [message]
  crew session chat <session>           talk in the terminal; an empty line leaves
  crew session say <session> <text>
  crew session pr <session>             push the reviewed work and open or update the
                                        draft pull request (approval as the team says)
  crew session end <session>

Discord (talk to sessions away from your computer: a channel per session)
  crew discord [--guild ID]             run the crew bot until Ctrl+C
  crew discord invite                   print the link that adds the bot to a server

Server (crew on an always-on machine, such as a container on a Proxmox node)
  crew server install [--user NAME]     make crew a systemd service on this Linux machine
                                        (as root); it starts with the machine
  crew server run [--guild ID] [--no-discord]
                                        what the service runs: every project's scheduled jobs,
                                        interrupted runs picked back up, the Discord bot, and
                                        the hub your computers link to
  crew server status                    projects, linked computers and what waits for them
  crew projects [list] | add <folder or git URL> [--dir DIR] | remove <folder>
                                        the repositories crew works on here (a URL is cloned)
  crew link [--server USER@HOST] [--name NAME] [--no-jobs]
                                        on your computer: stay linked to the server over SSH
                                        while it is on, so the server reaches its sessions and
                                        work queued for it runs; also runs this computer's
                                        scheduled jobs, ones that came due while it was off too
  crew link status | forget
  crew queue [list] | cancel ID         on the server: work waiting for a computer to be on

Watch
  crew status [run] [--json]            list runs, or show one
  crew logs <run> [--follow] [--json] [--task N]
  crew export <run> [--format json] [-o file]

Act on a run (also in the TUI)
  crew inbox <run> [--json]             open questions and approvals
  crew reply <run> <question-id> <text>
  crew approve <run> <approval-id> [--reject] [--note text] [--edit-file plan.md]
  crew message <run> <agent> <text>
  crew task <run> <description>         add a task
  crew retry <run> <task>               requeue a blocked task
  crew reassign <run> <task> <agent>
  crew extend <run> [--turns N] [--minutes M] [--revisions R] [--cost USD]
                                        unlimited for any of them removes that limit
  crew apply <run> [--json]             merge the run's approved work into the branch checked
                                        out in the repository (done when a run completes, unless
                                        workflow.apply is off)
  crew pause|resume|cancel <run> [--headless]

Automate
  crew automate list|once|watch [--repo DIR] [--team team.yaml] [--poll 30s]
                                        run the team file's recurring jobs (automations):
                                        list shows each job's next due time and latest run,
                                        once starts the jobs that are due and returns,
                                        watch keeps doing that until ctrl+c

Clean up
  crew delete <run>... [--force] [--delete-branch] [--no-reports] [--export DIR] [--dry-run]
                                        remove runs: worktree, checkouts, logs and records
  crew prune [--older-than 7d] [--all] [--delete-branches] [--no-reports] [--export DIR] [--dry-run] [--yes]
                                        remove this repository's finished runs
                                        Reviewed reports and answers are kept in .crew/reports.
                                        A branch with commits that are not merged or pushed is
                                        kept unless --delete-branches.

Set up
  crew init [--preset NAME] [--agent KIND[*N]=AI[/MODEL]]... [--file team.yaml] [--force]
                                        write a team file. The team builder's presets set how
                                        the team spends tokens: lowest-tokens, balanced,
                                        best-quality, local-only; --agent picks a kind's
                                        agents (supervisor, worker, small, reviewer, researcher),
                                        e.g. --agent worker*2=codex --agent reviewer=gemini-cli/pro.
                                        Ready-made files: claude (the default), supervised,
                                        antigravity, mixed, grok-ollama, local, company,
                                        company-mock, proxmox, mock
  crew doctor [--team team.yaml] [--online] [--json] [--use-containers [--image IMG]]
  crew config [--team team.yaml]        effective configuration and where each value comes from
  crew keys [list] [--repo DIR] [--json]
                                        API keys saved in the system keychain, and which
                                        ones the team needs (names only, never values)
  crew keys set NAME                    save a key: crew reads it from the terminal without
                                        showing it, or from stdin; agents get it from then on
  crew keys remove NAME
  crew models [backend...] [--refresh] [--team team.yaml] [--json]
                                        the models each backend offers here, with context,
                                        prices and the team roles each suits
  crew migrate [--dry-run]              move runs kept in ~/.crew by earlier versions into
                                        their repositories' .crew folders
  crew schema                           team configuration JSON Schema
  crew mcp [server...] [--team team.yaml | --global] [--json]
                                        connect to the team's MCP servers (GitHub, Jenkins)
                                        and list each tool with its policy
  crew proxmox setup root@NODE [--grant USER@REALM!TOKEN] [--pool crew]
                                        let agents run commands inside unprivileged containers
                                        in the pool on a Proxmox VE cluster: installs a runner on
                                        the node that crew's own SSH key may run, and nothing else
                                        (--grant: the Proxmox server's API token may make containers in the pool too)
  crew proxmox check NODE | exec NODE CTID -- COMMAND | key
  crew proxmox mcp                      crew's Proxmox server, for a team's mcp_servers (command: crew,
                                        args: [proxmox, mcp]): container_exec, and with an API token
                                        the Proxmox API's tools, which it runs in Docker
  crew plugins [list] [--team team.yaml] [--json]
                                        add-ons installed on this computer (each a folder with a
                                        crew-plugin.yaml): their MCP servers with the tool policy,
                                        skills, settings, and whether the team enables them
  crew plugins add FOLDER | remove ID   install or uninstall one; installing grants nothing
  crew plugins enable ID [--set KEY=VALUE]... [--team team.yaml] [--yes]
                                        show what the plugin gives the team, ask for its settings,
                                        then turn it on in the team file (run again to change them)
  crew plugins disable ID [--team team.yaml]
                                        turn it off for the team; its settings stay in the file
  crew plugins doctor [ID...] [--team team.yaml] [--json]
                                        run each plugin's health check with the team's settings
  crew api                              JSON-lines API on stdin/stdout for editor integrations
  crew version

@path in a task, message or run description attaches that file (a spec, notes) for
every agent to read; quote paths with spaces: @"docs/my spec.md".

Exit codes: 0 completed, 1 failed, 2 usage/config error, 3 human input required,
            4 cancelled, 5 blocked by limits or blocked tasks.
Each repository keeps its runs (conversations, events, logs, working copies) in its
.crew folder, which crew keeps out of Git; ~/.crew lists those repositories. Set
$CREW_HOME to keep every repository's runs in that one directory instead.
`)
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
	// A plugin's servers are the team's own: they come before the servers
	// for every project, and replace a global one of the same name.
	if err := addPlugins(team, path); err != nil {
		return nil, err
	}
	if err := addGlobal(team); err != nil {
		return nil, err
	}
	return team, nil
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

func indent(s string) string {
	s = strings.TrimSpace(s)
	return strings.ReplaceAll(s, "\n", "\n                   ")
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

// ---- control ------------------------------------------------------------

// withRun calls the live runner, or performs the operation offline while
// holding the coordinator lease.
func withRun(ref string, live func(call func(method string, params any, out any) error) error, offline func(c *coord.Coordinator) error) (*model.Run, error) {
	run, dir, err := locateRun(ref)
	if err != nil {
		return nil, err
	}
	if _, ok := runner.Alive(dir, run.ID); ok {
		cl, err := runner.Connect(dir, run.ID)
		if err != nil {
			return run, err
		}
		defer cl.Close()
		return run, live(cl.Call)
	}
	return run, runner.Offline(dir, run.ID, offline)
}
