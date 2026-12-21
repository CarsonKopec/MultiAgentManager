# crew — a terminal for AI agent teams

`crew` assigns software engineering work to a team of AI agents (supervisors, workers, reviewers) and lets you supervise it from one TUI. Teams can mix **Claude Code, Codex, Gemini CLI, Google Antigravity CLI (`agy`), Grok (xAI API) and local Ollama models**. A run takes a task or GitHub issue through an approved plan, implementation, review, checks bound to the exact commit, and an optional draft pull request whose CI crew follows (a failure goes back to a worker). CodeRabbit can review as one of the team's reviewers or on the pull request. Runs are durable: close the TUI and the runner keeps working; kill the runner and it reconciles on restart.

This implements [multi-agent-tui-spec.md](multi-agent-tui-spec.md) (v0.2) in Go with Bubble Tea and SQLite, as the spec proposes.

## Quick start

```powershell
go build -o crew.exe ./cmd/crew
.\crew.exe demo                 # sample repo + scripted agents: no credentials needed
.\crew.exe init --preset balanced  # writes team.yaml; see Building a team for the presets
.\crew.exe doctor               # backends, versions, auth readiness, git, execution environment
.\crew.exe run --task "Add JSON output to the status command"
.\crew.exe run --issue 142      # reads the issue with gh
.\crew.exe                      # home screen for the repository you are in
```

`crew run` creates a durable run, starts a detached runner and attaches the TUI. Press `q` to detach; `crew attach <run>` reconnects and replays missed events.

### The home screen

Run `crew` with no arguments inside a repository (`go install ./cmd/crew` puts it on your PATH). It shows the team file it will use and every run for that repository. Type what the team should do and press **Ctrl+S** to start a run, or press **Tab** to pick an existing run and **Enter** to open it. From a run, `q` brings you back to the home screen and Ctrl+C leaves crew. With no `team.yaml` yet, the home screen offers the presets (the team builder's four first, see [Building a team](#building-a-team)) and writes one at the repository root.

### Building a team

The team builder makes a team file in three steps: a **preset**, **how many agents** of each kind, and **each agent's AI and model**. A preset sets how the team spends tokens:

| Preset | Agents | Models and limits |
|---|---|---|
| `lowest-tokens` | 1 supervisor, 1 worker, 1 reviewer | The cheapest model of each AI, low reasoning effort, one round of review, tight turn and time limits |
| `balanced` | 1 supervisor, 2 workers, 1 small worker, 1 reviewer | The cheapest model that suits each part: a strong supervisor and reviewer, mid-size workers, the cheapest model for small work |
| `best-quality` | 1 supervisor, 2 workers, 2 reviewers | The AI's default where it suits the part, else its strongest; high effort; both reviewers must approve; more review rounds |
| `local-only` | 1 supervisor, 1 worker, 1 reviewer | Ollama models on this machine, `data_policy: local_only`, runs in a container with no network |

The builder picks each model from the AI's list (see [Choosing models](#choosing-models)): by price where the list has prices, and otherwise by what each model suits. Where a list has no prices, Balanced takes a model made for the part rather than one made for a bigger part.

In the desktop app, a project without a team file shows the presets as cards; **Build a team** on Team settings makes the team again (it asks before replacing the file). In VS Code, run *crew: Build a Team…*, or pick a preset under *Build a team* in *crew: Create team.yaml*. In the terminal:

```powershell
crew init --preset best-quality
crew init --preset balanced --agent worker*3=codex --agent reviewer=gemini-cli/pro
crew init --preset local-only --agent supervisor=ollama/llama3.3:70b --agent worker=ollama/qwen3:32b --agent reviewer=ollama/qwen3:32b
```

`--agent KIND[*N]=AI[/MODEL]` sets a kind's agents (`supervisor`, `worker`, `small`, `reviewer`, `researcher`); the kinds it does not name keep the preset's. Without a model, an agent gets the preset's pick for its AI. Ollama and Grok need a model; when none is listed on the machine, name one. The ready-made team files (`claude`, the default, `supervised`, `antigravity`, `mixed`, `grok-ollama`, `local`, `company`, `company-mock`, `proxmox`, `mock`) are still there for `--preset`.

A run whose runner stopped while it still had work (the process was killed, the machine slept or crashed) shows as **interrupted** on the home screen, in `crew status` and in VS Code, instead of "running". Press **Enter** on it to resume it (opening a run starts its runner), or **x** twice to cancel it; from the command line, use `crew resume <run>` or `crew cancel <run>`. A run waiting for your answer or approval is not interrupted: crew starts its runner again when you act.

### Referencing files with `@path`

Write `@path` anywhere in a run description, a new task (`n`) or a message (`m`) to attach a file, for example `Build the importer described in @docs/spec.md`. Type `@` to get a file picker: it lists the files git does not ignore, Markdown first. Tab or Enter inserts the selected file. Use quotes for paths with spaces (`@"docs/my spec.md"`). The same syntax works on the command line: `crew run "Implement @docs/spec.md"`, `crew task <run> …` and `crew message <run> <agent> …`.

crew stores a snapshot of each referenced file with the run. Agents can read it even when the file is uncommitted or outside the repository. Every agent sees the full text on its first turn for a task, then a one-line entry, and the `read_document` tool reads any attached document again. A file attached to a message reaches its recipient in full on their next turn. Limits: text files only, 512 KB each, 2 MB per request. An `@word` that names no file (such as `@worker`) is left as text, but a missing path such as `@docs/x.md` is an error, so typos are caught before anything starts.

### Questions: answers and reports

Not every request needs code changes. For a question like "How could this website be improved?", the supervisor answers it directly with `submit_answer` instead of writing a plan. No plan approval is needed and no worker turn runs. The answer is recorded on an empty commit, and a reviewer checks it once against the request and the code. There is no revision round: the reviewer's findings, or a request for changes, are added to the end of the answer under "Reviewer notes". The run then completes without trying to publish. To plan every request instead, set `workflow.answer_questions: false`.

When the supervisor does write a plan whose deliverable is a written report, the worker delivers it with `submit_report` instead of `submit_for_review`. The report is recorded on an empty commit and reviewed like a candidate, with revision rounds: reviewers check its claims against the code, and checks are not required to approve it.

Answers and reports appear in the task's conversation. `crew status <run>` lists the reviewed file, and `crew run --headless` prints it at the end.

### Getting the work into your folder

The agents never edit your folder: they work on the run's own branch (`crew/<run>`) in a worktree under `.crew/runs/<run>`. When the run completes, crew merges the approved work into the branch you have checked out, so the files appear in your folder. It fast-forwards when your branch has not moved since the run started, and otherwise makes a merge commit. Your own commits stay, and repository hooks do not run.

crew changes nothing and tells you why when:

- you have uncommitted changes, or untracked files, that the work would overwrite (commit, stash or move them);
- the work conflicts with commits made on your branch since the run started (merge `crew/<run>` by hand);
- no branch is checked out, or a merge or rebase is in progress.

The run still completes. Its page shows **The work is not in your folder yet** with the files involved; fix the cause and press **Try again**. A finished run whose work was not applied has **Apply to my folder** on its page, and in VS Code **Apply Work to the Repository** in its context menu. In the TUI, use Ctrl+P › Apply; from the command line, `crew apply <run>`. Applying again does nothing once your branch has the work.

To keep the work on the run's branch until you apply it yourself, set `workflow.apply: off`. That is the default when crew opens a draft pull request, so the work reaches your branch through the pull request. A run that only answered a question or wrote a report has no files to apply.

### Talking with a supervisor: sessions

A run starts from one goal and ends when that goal is done. A **session** is a conversation with one of the team's supervisors instead. You talk with it as long as you like, and it does its job:

- **It answers questions itself.** Ask how something works or what it would change, and the supervisor reads the code and replies in the chat.
- **It takes work on when you ask for a change.** The supervisor writes a plan from the conversation (with `submit_plan`), and the plan follows `workflow.approve_plan`: you approve it in the chat, or it goes straight to the workers. Workers build, reviewers review, and the supervisor checks the combined result, as in a run. One request is worked on at a time.
- **crew reports each outcome in the chat:** done, published, cancelled, or not finished and why. Then the session waits for your next message.
- **The work stays on the session's branch** (`crew/<session>`); each request builds on the last. With `workflow.apply: auto` (the default) each finished request is applied to your folder, as a finished run is. Ask the supervisor for a pull request (it has an `open_pull_request` tool), or press **Open draft pull request**, when you want one; publishing follows `workflow.approve_publication`.
- **Limits count per request.** `max_total_turns` and `max_cost_usd` bound each request rather than the whole session, and sessions have no time limit.
- **Sessions survive closing the app.** A session that is only waiting for you stops its runner after 10 minutes; your next message starts it again, and backends that keep their own sessions (Claude Code, Codex) resume the supervisor's memory. A waiting session is not shown as interrupted.

In the desktop app, press **Start session** next to **Start run** (what you wrote becomes your first message), or **New session** under a repository in the sidebar. In VS Code, run **crew: Start a Session…**. When the team has several supervisors, you choose one. The session's page is a chat with the supervisor; while it answers, what it has written so far shows under its typing dots. Plan approvals and questions appear under the conversation, and the request in progress folds out above it.

From a terminal:

```sh
crew session start --chat "Why is the status command slow?"   # start and talk here
crew session say <session> "Please make it faster"              # one message
crew session pr <session>                                       # open or update the draft pull request
crew session end <session>                                      # close it; the branch stays
```

`crew session start` takes `--supervisor NAME`, `--team FILE`, `--base REF` and `--title TEXT`. `crew session chat <session>` reopens the conversation in the terminal; an empty line leaves it, and the session stays open.

### Sessions in Discord

`crew discord` runs a Discord bot, so you can talk to sessions and manage them away from your computer. It runs on the computer that has your repositories and crew, and stays connected until you stop it.

- **Each project gets a category** named after it (as in the crew app's sidebar), and **each open session gets a text channel** in it.
- **The agents post through the channel's webhook under their own names**: the supervisor's replies and questions, crew's "Done" and "Not finished" notes, plans, and the messages the agents send each other. Each agent shows the portrait the crew app gives its role, and crew's notes and the bot show the app's icon (a bot that already has a picture keeps it). The bot keeps these pictures as webhooks named "crew picture" in `#control`; one deleted by hand is made again when the bot starts. The team's progress (tasks, reviews, checks, commits) goes in an **activity** thread under the channel.
- **What you write in a session's channel goes to its supervisor.** Every agent also has a role of the same name; mention it (`@worker-1 how is it going?`) to talk to that agent. A ✅ reaction means crew has your message. Reply to a question to answer it, or press **Answer**.
- **Plan and publish approvals come with Approve and Reject buttons.** Reject asks what should change. Questions and approvals mention the **crew operator** role, so you get a notification.
- **`#control`** (in the **crew** category) is where you start and manage sessions with slash commands:

| Command | What it does |
|---|---|
| `/crew start project: message: supervisor:` | Start a session; its channel appears and the command links to it |
| `/crew sessions`, `/crew projects` | List the open sessions, or the projects crew knows |
| `/crew status`, `/crew pr`, `/crew apply` | Show where a session is, open or update its draft pull request, apply its work to your folder |
| `/crew pause`, `/crew resume`, `/crew cancel`, `/crew end` | Control a session |

In a session's channel the commands act on that session; in `#control`, choose it with `session:`.

- **When a session ends**, its channel moves to the **"&lt;project&gt; · ended"** category, where it stays read-only.
- **Only the server owner and members with the crew operator role are obeyed.** The bot makes the role; give it to yourself and anyone else who should be able to talk to the sessions and start them. The crew categories are hidden from everyone else.

To set it up:

1. Make an application in the [Discord Developer Portal](https://discord.com/developers/applications) and give it a bot. Under **Bot**, turn on **Message Content Intent** so the bot can read what you write.
2. Save the bot's token in your keychain: `crew keys set DISCORD_BOT_TOKEN` (or on the crew app's Keys page). crew never prints it.
3. Run `crew discord invite` and open the link it prints to add the bot to your server. The bot asks to manage roles, channels, webhooks and threads, and to read and send messages.
4. Run `crew discord`. The first time, it makes the operator role, the **crew** category and `#control`, then a channel for each open session. Give yourself the **crew operator** role.

`crew discord --guild ID` chooses the server when the bot is in several. The bot remembers its channels in `discord.json` in your user config folder (`%APPDATA%\crew` on Windows); delete a channel by hand and the bot makes it again. Sessions that ended before the bot first saw them get no channel. To keep the bot running, start `crew discord` at login (for example with Task Scheduler on Windows); while your computer sleeps, the bot is offline.

## Running a company

crew can run on its own: an **operations agent** answers the questions agents would put to you, and **automations** start recurring runs, for example marketing and engineering jobs. Everything still goes through crew's runs, reviews, checks, limits and controls.

```powershell
crew init --preset company        # team.yaml with operations, marketing-lead, engineering-lead, worker, reviewer
crew doctor                       # check that Claude Code is installed and signed in
crew automate list                # each job's next due time and latest run
crew automate once                # start the jobs that are due, then return
crew automate watch               # keep starting them; ctrl+c stops scheduling
```

**Setup.** The preset needs a configured model provider (Claude Code, by default) and the repository; edit `team.yaml` to change backends. Without credentials, use `crew init --preset company-mock`: the same agents, jobs and policies on scripted agents (the marketing lead writes a launch brief from the commit history it is given, the worker adds `RELEASE_NOTES.md`). Replacing `claude-code` by `mock` by hand is not enough, because the mock's default scripts do not play those roles.

Scheduled runs give their supervisor and reviewer a bounded, read-only snapshot of the repository's recent commits (up to the run's base), so a brief reflects what changed even when the repository keeps no changelog.

**Questions answered by an agent.** `workflow.human_question_agent: operations` names a supervisor. When an agent calls `ask` with `to: human`, the question goes to that agent instead, in the same step that records it. The question keeps its original destination (`routed_from`), and the agent's reply is recorded with its name and reasoning, so `crew export` shows the question, the routing and who answered. The agent decides from the run goal, the task and plan, attached documents and its `instructions`. It can return a question with the `escalate` tool and a reason, and crew returns it too when the agent's turn ends without a decision, fails, is unavailable or times out. That happens once per question, on the same question id, with a fresh `question_timeout_minutes` for you; it then shows in `crew inbox` and the usual UIs. You can still answer first, and only one answer is ever accepted. The agent never decides approvals: plan and publication approvals follow `workflow.approve_plan` and `workflow.approve_publication` (the company preset approves routine plans by policy and still asks before publishing). Remove the setting and every question reaches you.

**Jobs.** `automations` in the team file name each job, its `task`, an `interval_minutes` and an optional `supervisor` that plans its runs (`planner`, the old name, still works):

```yaml
automations:
  marketing:
    supervisor: marketing-lead
    interval_minutes: 10080
    task: "Turn recent changes into a launch brief. Use the company brief @docs/company-brief.md"
```

`@path` files are copied into each run, relative to the repository. A new job is due on the first dispatch; after that it is due every interval from its last due time, and missed intervals collapse into one run. A job has at most one unfinished run: while its run is running, paused, blocked or waiting for you, the job is skipped (other jobs still start), and it continues once that run ends. Progress is stored per repository, team file and job, so repeated, concurrent or restarted `crew automate` commands do not start an occurrence twice, and a run recorded but not launched is started on the next dispatch. Runs are labelled `automation:<job>` and are ordinary runs: use `crew status`, `crew attach`, `crew pause|cancel`, `crew extend`, the desktop app or VS Code to manage them.

**Start and stop.** `crew automate once` starts what is due and returns; run it from cron or Task Scheduler for a schedule outside crew. `crew automate watch` keeps checking every `--poll` (default 30s) and rereads the team file each time; stop it with ctrl+c (or by ending its process), which stops future launches while started runs keep going. To keep jobs running while this computer sleeps, run `crew automate watch` on an always-on machine, such as a container on a Proxmox cluster ([Running crew on a server](#running-crew-on-a-server-proxmox)). Budgets (`limits.*`, including `max_cost_usd`) apply to each run, not to the whole company.

**Extending it.** Give agents your company brief by attaching it in a job's task (`@docs/company-brief.md`) and in the operations agent's `instructions`. Add another department by adding a supervisor and a job that names it. Connect a marketing or other service through an MCP server in `mcp_servers`, limited to the agents that need it with `agents:` and gated with `allow`, `approve` and `deny` tool patterns (see [External tools](#external-tools-github-jenkins-and-other-mcp-servers)); put anything that publishes under `approve` so it waits for you.

## The TUI

```
crew · repo · crew/r-… · RUNNING · 05:32 · turns 7/60 · $0.42 · policy mixed      INPUT NEEDED: 1 question(s) — press i
Plan ✓ done  ›  Build ● active rev 1  ›  Review ○ pending  ›  Result ○ pending
╭──────────────────────────────╮╭─────────────────────────────────────────────────────────────────────────────────────╮
│TEAM                          ││#2 implement Add a feature · RUNNING · owner worker (codex, cloud) · rev 1 3f2a…     │
│▶ worker codex · cloud        ││Conversation  Plan  Diff  Checks                                                     │
│  RUNNING #2                  ││10:02 supervisor → worker  HANDOFF                                                   │
│■ supervisor claude-code      ││  Plan v1 approved by human. You own the implementation.                             │
│                              ││10:03   ▸ worker made 4 tool calls: read_file ×2, github__get_issue, run_check        │
│TASKS                         ││10:03 CHECK    check passed on 3f2a…: go test ./...                                  │
│  Plan #1 COMPLETED supervisor││                                                                                     │
│› Build #2 RUNNING   worker   ││                                                                                     │
╰──────────────────────────────╯╰─────────────────────────────────────────────────────────────────────────────────────╯
```

The second line follows the run through its stages, tasks are grouped by stage, and an agent's consecutive tool calls fold into one summary line (`x` shows each call with its input and output). Once crew opens a draft pull request, a CI stage joins the line (`CI ● 3/5`, `CI ✗ failed try 2`) and the left pane lists every check and CodeRabbit's comments.

| Key | Action |
| --- | --- |
| `n` | Create a task (description, or `#142` to load an issue) |
| `m` | Message an agent (Tab picks the recipient) |
| `c` / `P` / `d` / `t` | Conversation, Plan, Diff, Checks (also `1`–`4`) |
| `i` | Questions and approvals waiting for you; approvals show the exact action, target, requester and revision; plans can be edited before approval (`e`) |
| `p` | Pause scheduling (again to resume); shows active operations |
| `:` / `Ctrl+P` | Command palette: cancel run, retry or reassign a task, extend limits, export, configuration |
| `x` | Show each tool call with its input and output |
| `Tab` | Switch focus between the task list and the detail pane |
| `q` | Detach (the runner keeps going) |

State is always shown as text labels, not only color. Untrusted output (model text, tool output, check logs) is stripped of escape sequences, control characters and bidi overrides before rendering. Scrollback is bounded.

## Saving API keys

Backends and MCP servers read their credentials from environment variables (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `XAI_API_KEY`, an agent's `api_key_env`, the `${NAME}` references of an MCP server, `publish.token_env`). Instead of setting them in your shell, save them in crew: in the desktop app's **Settings** or **Check setup** page, under **API keys**, or with `crew keys set NAME`, which reads the key from the terminal without showing it (or from stdin), never from the command line.

crew keeps saved keys in the system keychain: Windows Credential Manager, the macOS Keychain, or the Secret Service (GNOME Keyring, KWallet) on Linux. It lists only their names, in `crew/keys.json` in your user config folder. Every crew command that can start agents puts the saved keys in its environment, so they work wherever an environment variable would; a saved key is used instead of a value the environment also has. Each backend still receives only the variables it asks for, and saved values are redacted from logs and exports whatever their names. Runs started after you save a key get it; running runs keep the keys they started with. `crew keys` shows which keys the team in the current repository reads and whether each is saved, set in the environment, or missing; it never shows a value. Set `CREW_KEYS=off` to make crew ignore saved keys. A server has no keychain: there `crew server install` makes `~/.config/crew/secrets.json` (readable only by its user), and crew keeps saved keys in it from then on (`CREW_KEYS=file` or `CREW_KEYS=keychain` chooses explicitly).

## Commands

| Command | Purpose |
| --- | --- |
| `crew` | Home screen for the repository you are in: start runs (with `@path` files), open runs |
| `crew init [--preset …]` | Write a team file |
| `crew doctor [--team f] [--online] [--json] [--use-containers [--image IMG]]` | Check backends, versions, auth readiness (never prints credentials), git, container runtime, policy; `--use-containers` switches the team to container mode |
| `crew run --task … \| --issue N [--headless] [--detach] [--json] [--set k=v]` | Create a durable run, then attach, detach, or run headless |
| `crew session start\|chat\|say\|pr\|end …` | Talk with a supervisor instead of starting a run with a fixed goal; see [Talking with a supervisor](#talking-with-a-supervisor-sessions) |
| `crew discord [--guild ID]`, `crew discord invite` | Run the Discord bot: a channel per session, `/crew` commands in `#control`; see [Sessions in Discord](#sessions-in-discord) |
| `crew server install\|run\|status` | crew on an always-on machine: every project's scheduled jobs, interrupted runs restarted, the Discord bot, and the hub your computers link to; see [Running crew on a server](#running-crew-on-a-server-proxmox) |
| `crew projects [list] \| add <folder or git URL> \| remove <folder>` | The repositories crew works on here; a URL is cloned |
| `crew link [--server USER@HOST] [--name NAME]`, `crew link status\|forget` | On your computer: stay linked to the server while it is on, so work queued for it runs; also runs its scheduled jobs |
| `crew queue [list] \| cancel ID` | On the server: work waiting for a computer to be on |
| `crew status [run] [--json]` | List runs or show one |
| `crew attach <run>` | Reconnect the TUI (starts a runner if needed) |
| `crew logs <run> [--follow] [--json] [--task N]` | Ordered event log |
| `crew pause / resume / cancel <run>` | Run control; `resume` reconciles interrupted work |
| `crew export <run> --format json [-o f]` | Redacted, revision-linked export |
| `crew delete <run>…`, `crew prune [--older-than 7d] [--all]` | Remove runs: worktree, checkouts, logs and records. Reviewed reports and answers are kept in `.crew/reports`; see [Cleaning up runs](#cleaning-up-runs) |
| `crew inbox / reply / approve / message / task / retry / reassign / extend` | Operator actions without the TUI |
| `crew apply <run>` | Merge a finished run's approved work into the branch checked out in your folder; see [Getting the work into your folder](#getting-the-work-into-your-folder) |
| `crew automate list\|once\|watch [--repo DIR] [--team f] [--poll 30s]` | Run the team file's recurring jobs; see [Running a company](#running-a-company) |
| `crew keys [list] [--repo DIR] [--json]`, `crew keys set NAME`, `crew keys remove NAME` | API keys saved in the system keychain, and the ones the team reads; see [Saving API keys](#saving-api-keys) |
| `crew models [backend…] [--refresh] [--team f] [--json]` | The models each backend offers on this machine, with context, prices and the roles each suits; see [Choosing models](#choosing-models) |
| `crew config`, `crew schema` | Effective configuration with sources; JSON Schema of the team file |
| `crew migrate [--dry-run]` | Move runs that earlier versions kept in `~/.crew` into their repositories' `.crew` folders |
| `crew mcp [server…] [--team team.yaml \| --global] [--json]` | Connect to the team's MCP servers (GitHub, Jenkins, …), its own and those for every project, and list every tool with its policy; `--global` lists the servers for every project |
| `crew plugins [list] \| add <folder> \| remove <id> \| enable <id> [--set k=v]… [--yes] \| disable <id> \| doctor [id]` | Add-ons that give teams MCP servers and skills: install one from its folder, then enable it per project; see [Plugins](#plugins) |
| `crew proxmox setup root@NODE [--grant USER@REALM!TOKEN] [--pool crew]`, `crew proxmox check\|exec\|key\|mcp` | crew's Proxmox server (`mcp`): the Proxmox API's tools, and commands inside unprivileged containers in crew's pool once `setup` has run; see [Proxmox VE](#proxmox-ve) |
| `crew api` | JSON-lines API on stdin/stdout for editor integrations (used by the VS Code extension) |

### Cleaning up runs

Every run leaves a `crew/<run>` branch, a worktree, snapshot and review checkouts under `.crew/runs/<run>`, and its records in `.crew/crew.db`. `crew prune` removes this repository's finished runs (completed, failed or cancelled); `--older-than 7d` keeps recent ones and `--all` covers every repository crew knows. It lists the runs and asks first; `--dry-run` only lists them, and `--yes` skips the question. `crew delete <run>…` removes specific runs; a run that has not finished needs `--force`, and a run a runner is serving is never removed.

Each reviewed report or answer is kept as `.crew/reports/<run>.md` (skip with `--no-reports`), and `--export DIR` writes each run's full JSON export there first. A run's branch is deleted only when that loses nothing: it changes no files (a report or answer), or its commits are merged into your checked-out branch or on a remote. Otherwise the branch stays and crew says so; `--delete-branches` deletes it anyway. In VS Code, finished runs have **Delete Run…** in their context menu.

### VS Code extension

[`editors/vscode`](editors/vscode/README.md) puts crew in VS Code (and Cursor, Windsurf, VSCodium):

- a Runs view with each run's tasks grouped by stage, its agents, and the pull request's CI checks and CodeRabbit comments;
- a run dashboard: the stages, decisions waiting for you with their buttons, tasks, CI, usage against the run's limits, and agents;
- a message box on the dashboard: type `@` to mention agents (`@worker`, `@reviewer` for every reviewer, `@all`) or attach a file; a message that mentions several agents goes to each of them;
- a "Needs you" view with approvals and agent questions, plus notifications with Approve / Reject / Reply buttons and CI results;
- a team settings editor (*crew: Edit Team Settings…*, or the gear on `team.yaml`) for agents, workflow, CI, limits such as review revisions, execution and publishing; it changes values in place and keeps the file's comments;
- MCP servers in the same editor: *Add server…* adds Jenkins, GitHub, Proxmox VE or any other server from a template, each server's policy and connection settings, and *List tools* (`crew mcp`); credentials stay `${NAME}` references;
- task conversations and plans rendered as Markdown;
- changes in the diff editor (base ↔ candidate commit, or ↔ the worktree while work is in progress);
- "Start a crew Run with This File…" on any file, which attaches it with `@path`.

Install it from a [release](https://github.com/CarsonKopec/MultiAgentManager/releases/latest) (`crew-vscode-<version>.vsix`, *Install from VSIX…*); it then offers newer releases itself. It talks to `crew api` and never resumes a stopped run on its own; a runner starts only when you act on the run. `crew api` also serves `team` and `set_team`, which read the team file with each value's source and change values in place (comments and formatting stay; an invalid result or a file that changed since it was read is refused). To build the extension: `cd editors/vscode`, `npm install`, `npm run compile`, then press F5 in VS Code. `npm run package` makes a `.vsix`.

### Desktop app

[`desktop`](desktop/README.md) is a desktop app for Windows, macOS and Linux with the same run dashboard and team settings as the VS Code extension, plus a sidebar of your repositories and runs, a **Needs you** list with Approve / Reject / Reply, a page to start runs with `@path` attachments, rendered plans, conversations, reports and diffs, `crew doctor` as **Check setup**, notifications, a **Settings** page, and crew on a server over SSH ([Running crew on a server](#running-crew-on-a-server-proxmox)). It talks to `crew api` and ships with the crew CLI inside it. Each [release](https://github.com/CarsonKopec/MultiAgentManager/releases/latest) has an installer for Windows (`crew-setup-…-windows-amd64.exe`), macOS (`crew-setup-…-darwin-universal.pkg`) and Linux (`.deb` and `.rpm`), which also put `crew` on your PATH; the app then updates itself from new releases (on Windows it installs them; elsewhere it links to the new installer). The [desktop workflow](.github/workflows/desktop.yml) builds and tries them on every push, or build them locally with `desktop/package.sh` (needs the Wails CLI; see [desktop/README.md](desktop/README.md)). To publish a release, run `scripts/release.sh 1.2.3` and push the tag it makes ([Releasing](desktop/README.md#releasing)).

### CI (Jenkins etc.)

`crew run --headless --json` coordinates in the foreground, streams events as JSON lines and exits with:

| Code | Meaning |
| --- | --- |
| 0 | Run completed |
| 1 | Run failed / command error |
| 2 | Invalid usage or configuration |
| 3 | Human input required (`crew inbox`, then `crew resume <run> --headless`) |
| 4 | Run cancelled |
| 5 | Blocked by a limit or blocked tasks |

## Team configuration

```yaml
schema_version: 1
data_policy: mixed            # or local_only
agents:
  supervisor: { backend: claude-code }
  worker:     { backend: codex }
  reviewer:   { backend: gemini-cli }
workflow:
  approve_plan: true
  supervisor_check: true      # the supervisor checks the combined result before the run ends
  answer_questions: true      # the supervisor answers questions itself; one review, findings become notes
  apply: auto                 # merge the approved work into your checked-out branch; off leaves it on crew/<run>
  draft_pull_request: true    # (with a pull request, apply defaults to off)
  approve_publication: true
  checks: ["go test ./..."]   # run by the coordinator on every candidate
execution:
  mode: container             # or local
  image: golang:1.23          # must contain your toolchain; never pulled implicitly
  max_concurrent_turns: 2       # default: one more than the workers
  max_writers_per_run: 1        # default: the number of workers
limits:                       # the defaults; unlimited switches any of them off
  max_total_turns: 100
  max_review_revisions: 5       # review rounds on a code change
  max_report_revisions: 8       # on a written report (answers are reviewed once)
  max_run_minutes: 120          # time the agents could work: paused and waiting time don't count
  question_timeout_minutes: 30
  max_turn_minutes: 30
  max_steps_per_turn: 60        # tool calls a local or API model makes in one turn
  max_idle_turns: 3             # turns without progress before the task blocks (or moves up from a small worker)
  max_followup_rounds: 2        # how often the supervisor's check can send work back
  # max_cost_usd: 10            # no cost limit unless set
```

**No limit.** Set any limit to `unlimited` (or `none`, or `no limit`) to switch it off. The same works for an agent's `max_turn_minutes` and for `workflow.ci.max_fix_attempts` and `timeout_minutes`. With no limit, a run never stops for that reason: it takes as many turns or as much time as the work needs, questions wait until they are answered, and turns run until they finish. You can still pause or cancel it. In the desktop app and VS Code, tick **No limit** beside a limit in Team settings. To switch a limit off for a run that is already going, use **Extend…** and pick a "No … limit" option, or run `crew extend <run> --turns unlimited` (`--minutes`, `--revisions` and `--cost` work the same way).

### Several models from one provider

Every agent picks its own `model`, so one provider can fill each role with a different model. Several agents can share a role: with more than one reviewer, crew forms a **review panel**. Every reviewer reviews each candidate commit in parallel, in its own checkout, without seeing the others' verdicts on that revision. Once all have submitted, `workflow.review_quorum` decides: `all` (default), `majority` or `any` must approve. If the panel requests changes, the worker gets one message with every reviewer's findings.

```yaml
agents:
  supervisor: { backend: claude-code, model: opus }
  worker:     { backend: claude-code, model: sonnet }
  reviewer:   { backend: claude-code, model: haiku }
  reviewer-2: { role: reviewer, backend: claude-code, model: opus }
workflow:
  review_quorum: all
```

### Choosing models

In Team settings (desktop app and VS Code), each agent's **Model** is a list of the models its backend offers here. Pick one to see its context window, output limit, prices, reasoning efforts and what it is for. **Suits** names the parts of a team it fits: supervisors, large workers, small workers, reviewers or researchers. The part the agent plays is ticked. **default** leaves the choice to the backend. **Other…** takes any model name the backend accepts, and `crew doctor` checks that the backend can use it. When you change an agent's backend, a model the new backend does not list goes back to its default.

Each backend gives its own list:

| Backend | Where the list comes from |
|---|---|
| `claude-code` | Claude Code has no command that lists models, so crew lists its aliases (`fable`, `opus`, `sonnet`, `haiku`), which follow the newest model of each family |
| `codex` | `codex app-server`, with each model's description and reasoning efforts |
| `gemini-cli` | `gemini models`, with context and output limits |
| `antigravity` | `agy models` |
| `ollama` | The models installed at the agent's endpoint, with size, quantization, context length and whether each can call tools; one that cannot call tools cannot fill a crew role |
| `grok` | The xAI API, with the key in the agent's `api_key_env` (`XAI_API_KEY` by default) |

Prices are API prices per million input / output tokens. With a subscription (a Claude or ChatGPT plan, for example), use counts against your plan's limits instead. The "Suits" marks are a guide drawn from each provider's description, the effort in a model's name or a local model's size; any model can fill any role. crew keeps the lists for six hours in `~/.crew/cache/models.json` (`$CREW_HOME/cache` when it is set). Press ↻ beside a model, or run `crew models --refresh`, to list them again, for example after installing an Ollama model or saving a key.

### Supervisors, workers and a researcher

A team has one or more **supervisors**, who plan each request, split it into parts for their workers and check the combined result, and one or more **workers**, who build. Workers are **large** (the default) for the core of the work, or **small** (`size: small`, often a cheaper model) for contained parts such as tests, docs and small fixes. An optional researcher investigates on request. `crew init --preset supervised` writes such a team.

```yaml
agents:
  supervisor:  { backend: claude-code, model: opus }
  worker-1:    { role: worker, backend: claude-code, model: sonnet }
  worker-2:    { role: worker, backend: codex }
  helper:      { role: worker, backend: claude-code, model: haiku, size: small }
  researcher:  { backend: claude-code, model: sonnet }
  reviewer:    { backend: claude-code, model: opus }
```

- **Parts built in parallel.** With more than one worker, the supervisor can split a plan into parts (up to 12) and give each a size, or name the worker for it. Each part goes to the least busy worker of that size. All parts are built at the same time, each in its own copy of the repository on its own branch (`crew/<run>-t<N>`). Each part is reviewed on its own and merged into the run branch `crew/<run>` once approved. If a part conflicts with parts merged before it, it goes back to its worker with the conflict in their copy to resolve, and is reviewed again. Work that one worker should do is planned without parts. `execution.max_writers_per_run` (default: the number of workers) caps how many build at once. `max_concurrent_turns` defaults to one more than that, so a supervisor or reviewer can work beside them. When the run finishes, the merged result is applied to your folder as usual.
- **Small workers hand up.** When a small worker gets stuck on its part, the part moves to a large worker, who carries on in the same copy from the small worker's work so far. A part gets stuck when the small worker reports a blocker, makes no progress for `max_idle_turns` turns, fails a turn for a reason other than a passing outage, or still has changes requested after its second revision. The move shows in the conversation and the event log.
- **The supervisor checks the result.** Once every part of a plan is built, reviewed and merged, the supervisor reads the combined change and either accepts it (`accept_work`) or sends follow-up parts to the workers (`request_followup`), which go through review and merging like any part. `limits.max_followup_rounds` (default 2) caps the rounds; `workflow.supervisor_check: false` skips the check.
- **Several supervisors.** Each new task (`crew task`, `n` in the TUI) goes to the supervisor with the least planning in progress, so several requests are planned at once. A worker with `supervisor: <name>` is in that supervisor's group and works only for it; workers without one are shared by every supervisor. Each supervisor gives parts to its own group and the shared workers.
- **Old names.** `planner` and `developer` (as agent names or roles) still work and are read as `supervisor` and `worker`; a team file that uses them needs no change.
- **A researcher.** An agent named `researcher` (or one with `role: researcher`) investigates on request and never edits anything. It reads the code in a read-only copy. With Claude Code or Gemini CLI it can also search and read the web. Supervisors, workers and reviewers call `request_research(topic, question)`, and the asker's task waits for the findings. The researcher answers with `submit_findings`. Its findings are saved as a document (`research/<n>-<topic>.md`) that every agent sees on its next turn and can re-read with `read_document`. With several researchers, each request goes to the least busy one. To give a researcher more sources, list it under an MCP server's `agents` (see [External tools](#external-tools-github-jenkins-and-other-mcp-servers)).

Unknown fields, placeholder models (`"<…>"`), invalid role/profile pairs and policy conflicts are rejected before anything is dispatched, with one actionable message per problem. Precedence is default < file < environment (`CREW_EXECUTION_MODE`, `CREW_MAX_TOTAL_TURNS`) < `--set`; `crew config` shows each value's source. Each run pins a snapshot of the validated configuration; `crew extend <run> [--turns N] [--minutes M] [--revisions R] [--cost USD]` changes it deliberately and records the change; `unlimited` in place of a number switches that limit off. A run stopped by a limit resumes, and a task stopped at its revision limit goes back to its worker.

**Usage limits.** When a backend refuses a turn because the account hit a usage or rate limit (Claude's five-hour or weekly limit, a Codex usage limit, an API's 429), the agent waits until the limit resets and then picks up where it stopped. Its task stays queued instead of blocking. crew takes the reset time from the backend: Claude Code's rate-limit event, Codex's rate-limit windows or an HTTP `Retry-After`. Failing that, it reads the time from the error message. A limit that gives no reset time is tried again after 1, 5, 15 and 30 minutes, then hourly, for about a day. The wait does not count toward `max_run_minutes`, and the refused turn does not count toward `max_total_turns`. The run continues only while its runner is going: the desktop app and the VS Code extension keep one running, and `crew start` waits as well. To try before the reset, retry the task (`crew retry <run> <task>`). An empty credit balance still blocks the task, because waiting does not refill it.

`effort` sets reasoning effort per agent for `claude-code` and `antigravity` (`low`, `medium`, `high`, `xhigh`, `max`) and `codex` (also `ultra`). Set `model` and `effort` explicitly for Codex agents: otherwise each turn uses your `~/.codex/config.toml` defaults.

Grok agents take `model`, `api_key_env` (the **name** of an environment variable, never a key) and optional `endpoint`. Ollama agents take `model`, `endpoint` (default `http://127.0.0.1:11434`), `options` and `context_tokens`. The `mock` backend takes `script: default | ask-human | changes-once | fail-auth | slow | report | lose-session | answer | limit-once | limit-long-once | limit-unknown-once | parts | parts-conflict | research | escalate | silent | fail-inbox | brief | release`.

Any agent can set `max_turn_minutes` to override `limits.max_turn_minutes` for its own turns.

## Pull requests and CI

With `workflow.draft_pull_request: true`, crew pushes the approved branch and opens a draft pull request. It then keeps the run open and follows the pull request's checks with `gh` (which must be signed in) until they finish:

```yaml
workflow:
  draft_pull_request: true
  ci:
    watch: true            # default; false ends the run once the pull request is open
    on_failure: ask        # ask (default) | auto | off
    max_fix_attempts: 2
    required: [build, test]  # checks that decide the result; default: every check except skipped ones
    timeout_minutes: 60
    poll_seconds: 30
    coderabbit: off        # off | wait | request (see below)
```

When a deciding check fails, crew saves the failed jobs' log (`gh run view --log-failed`). With `on_failure: ask` you decide in the TUI (`i`), with `crew approve`, or in VS Code whether to send the failure to a worker. With `auto` it goes straight to a worker, and with `off` the run ends. The worker gets a "Fix CI" task with the failing checks and the log attached. The fix goes through review and checks like any candidate, is pushed to the same branch (updating the pull request), and crew watches CI again. After `max_fix_attempts` fixes, or if you decline, the run completes with the pull request open and the reason saying CI failed. A run also ends when the checks pass, when no check appears within five minutes, at the timeout, or when the pull request is merged or closed or someone else pushes to its branch. While crew only waits for CI, the run's turn and time limits don't count down, and when a fix starts, `max_run_minutes` is extended by the time spent waiting.

### CodeRabbit

CodeRabbit can take part in two ways.

**As a reviewer agent.** `backend: coderabbit` runs the [CodeRabbit CLI](https://docs.coderabbit.ai/cli) (`coderabbit review --agent`) on each candidate commit against the run's base commit. Findings at or above `options.gate` (`critical`, `major` (default), `minor`, `trivial` or `info`) request changes, and the worker gets them with CodeRabbit's suggested fixes; otherwise it approves. It takes no `model`, and its turns may take 45 minutes unless `max_turn_minutes` says otherwise. It can't run checks, so the configured `workflow.checks` must still pass on the revision. Next to a model reviewer it forms a review panel (`review_quorum`). Sign in once with `coderabbit auth login`; crew never handles the token, and `crew doctor` checks the CLI and the login. A review the CLI skips fails the turn instead of approving.

```yaml
agents:
  reviewer:   { backend: claude-code, model: opus }
  coderabbit: { role: reviewer, backend: coderabbit, options: { gate: major } }
```

**On the pull request.** With `workflow.ci.coderabbit: wait`, crew also waits for the CodeRabbit GitHub app's review of the pushed commit. Its inline comments count like a failed check and go to a worker as findings. `request` also asks for the review with an `@coderabbitai review` comment, once per commit; use it when the app skips draft pull requests (its `reviews.auto_review.drafts` setting).

## External tools: GitHub, Jenkins and other MCP servers

Agents can use the tools of any [MCP](https://modelcontextprotocol.io) server you list under `mcp_servers`. crew is the MCP client: it starts or connects to each server when an agent first needs it, and every agent backend sees the server's tools as `<server>__<tool>` (for example `github__get_issue`) next to crew's own tools. Every call goes through crew's policy and is recorded, whichever backend makes it.

```yaml
mcp_servers:
  github:                      # https://github.com/github/github-mcp-server
    command: github-mcp-server
    args: [stdio, --toolsets, "repos,issues,pull_requests,actions"]
    env:
      GITHUB_PERSONAL_ACCESS_TOKEN: ${GITHUB_PERSONAL_ACCESS_TOKEN}
    agents: [worker, reviewer]      # names or roles; default: every agent
    approve: ["merge_*"]
  jenkins:                     # the Jenkins "MCP Server" plugin
    url: https://jenkins.example.com/mcp-server/mcp
    basic_auth:
      user: ${JENKINS_USER}
      password: ${JENKINS_API_TOKEN}  # an API token from your Jenkins user's Security page
    allow: ["get*", "search*", "find*", whoAmI]
```

**Credentials** are only ever `${NAME}` references, resolved from crew's environment when the runner connects. Team files with literal tokens are rejected, `crew config` shows only the variable names, and credential values are masked in everything crew stores or shows. A stdio server does not inherit crew's secret-looking variables (names containing KEY, TOKEN, SECRET, PASSWORD, …); it gets only the ones its `env` hands it. GitHub's server also runs in Docker (`command: docker`, `args: [run, -i, --rm, -e, GITHUB_PERSONAL_ACCESS_TOKEN, ghcr.io/github/github-mcp-server]`) or as GitHub's hosted endpoint (`url: https://api.githubcopilot.com/mcp/` with `headers: {Authorization: "Bearer ${GITHUB_PERSONAL_ACCESS_TOKEN}"}`).

**Policy.** For each tool, in this order:

| Rule | Effect |
| --- | --- |
| `deny` glob matches | Hidden from agents |
| `approve` glob matches | Every call waits for your approval (TUI, `crew inbox`, `crew approve`) |
| `allow` glob matches | Runs without asking |
| The server marks the tool read-only | Runs without asking |
| Anything else | Every call waits for your approval |
| `read_only: true` | Tools that would wait for approval are hidden instead |

Use the server's own switches too: GitHub's `--read-only` and `--toolsets`, or a Jenkins user whose permissions match what agents should do. Calls that may change something are recorded as external actions with their outcome. An identical call later in the same turn returns the recorded result instead of acting twice. A call that timed out is marked uncertain, and the agent is told to check the service before acting again. A call you decline is not retried that turn. `timeout_seconds` (default 60) bounds each call.

**Results.** Agents get a tool's text, cut to 64 KiB, with credential values masked. Images reach agents on Claude Code, Codex, Gemini CLI and Antigravity, whose models read images in tool results; the text marks where each image was. crew passes on PNG, JPEG and WebP images, judged by their bytes rather than the server's label, up to 5 MiB an image and 10 MiB a call. Agents on Grok, Ollama and CodeRabbit, and images of other types or sizes, get a placeholder such as `[image image/png, 48213 bytes, not shown]`, and audio is always a placeholder. crew cannot mask a credential drawn inside an image, and it records only the text.

Run `crew mcp` to connect and list every tool with its policy (`run`, `ask` or `hidden`), which is the easiest way to write `allow` and `deny` globs. `crew doctor` checks that referenced variables are set and stdio commands are on PATH, and `crew doctor --online` connects. Under `data_policy: local_only`, only servers marked `local: true` (on a loopback or approved local URL) are allowed.

**Behind an access gateway.** crew does not follow a redirect to another site, such as a single sign-on page in front of the server; `crew mcp` says where it was sent instead. For Cloudflare Access, create a service token in Zero Trust (Access, Service credentials, Service Tokens), add a policy with the Service Auth action that includes it to the server's Access application, and send it with the server's requests:

```yaml
    headers:
      CF-Access-Client-Id: ${CF_ACCESS_CLIENT_ID}
      CF-Access-Client-Secret: ${CF_ACCESS_CLIENT_SECRET}
```

### Servers for every project

Servers you want in every project, such as Proxmox, go once in crew's settings folder instead of in each team file: `global.yaml` (`%APPDATA%\crew` on Windows, `~/.config/crew` on Linux, `~/Library/Application Support/crew` on macOS), under the same `mcp_servers` key and with the same settings and policy. In the app, open any project's **Team settings**, **Tools**, then **Edit servers for every project…**; the page adds, changes and removes them like a team's own, and shows the keys they read.

```yaml
# global.yaml
mcp_servers:
  proxmox:
    command: crew
    args: [proxmox, mcp]
    env:                       # the settings Add Proxmox writes; see Proxmox VE
      PROXMOX_HOST: pve01
      PROXMOX_USER: crew@pve
    agents: [supervisor]       # names or roles, in any project's team
    allow: [container_exec]
    timeout_seconds: 600
```

- **Every team gets them** when a run, session or scheduled job starts, as if they were in its file. A team's own server of the same name replaces the global one.
- **A project goes without one** with `skip_global_mcp_servers: [proxmox]` in its team file (`["*"]` for all of them), or with **Skip here** in its Tools, which lists the servers for every project and whether the team uses each.
- **`data_policy: local_only`** teams get only servers marked `local: true` on a loopback or approved local URL.
- **Context.** Every tool costs context in each turn of each agent that may use it, in every project. Give large servers only to the agents that need them with `agents:` (roles such as `supervisor` work in any team).
- **Checks.** `crew mcp --global` lists their tools, `crew mcp` and `crew config` show them in a team (`crew config` marks them `global.yaml`), and a `global.yaml` with problems stops runs from starting until it is fixed, rather than running without its servers.
- **A crew server** has a `global.yaml` of its own, for the runs on it; the app edits the server's when it shows the server.

## Plugins

A plugin is a folder with a `crew-plugin.yaml` at its top, usually a tool's own repository, that offers teams MCP servers (with the tool policy they run under), Agent Skill files for some kinds of agent, the settings those need, and a health check. KDS Studio ships one, so a team uses its studio servers without copying them into its file.

Installing and enabling are two steps, and neither lets a plugin grant itself anything:

```sh
crew plugins add C:\src\StudioEngine          # this computer: lists the folder in global.yaml; no team changes
crew plugins list                              # what each offers: servers and their policy, skills, settings
crew plugins enable kds-studio --set workspace=D:\studio   # this project: shows the servers and policy, then asks
crew plugins doctor kds-studio                 # runs its health check with the team's settings
crew plugins disable kds-studio                # off for this project; its settings stay in the file
crew plugins remove kds-studio                 # off this computer's list; the folder stays as it is
```

`enable` prints the plugin's servers, their tool policy and its skills before it changes anything, asks for settings it was not given and for a yes; without a terminal it needs `--yes`. In the desktop app, a project's **Plugins** button opens the same thing as a page: add a plugin by folder, see each server's tools and whether they run, ask or are hidden, the health check's result, and enable, turn off or change settings for the project. The VS Code command **crew: List Plugins** shows `crew plugins list`.

Enabling writes the team file's `plugins` section, which you can also edit by hand:

```yaml
plugins:
  kds-studio:
    enabled: true               # false turns it off and keeps the settings; an entry with nothing under it is on
    settings:
      workspace: D:\studio      # relative paths are relative to the team file
    servers:                    # optional: tighten the plugin's policy (never loosen it)
      studio-dev:
        approve: [studio_submit_job]   # ask you before these
        deny: [studio_cancel_job]      # hide these
        read_only: true                # hide every tool that would ask
        agents: [developer]            # only some of the agents the plugin gives it
```

- **Servers** join the team's `mcp_servers` with the settings filled in, under the policy the manifest gives them, and are checked like the team's own (`data_policy: local_only` takes only `local: true` ones). `crew mcp` labels them "from the kds-studio plugin" and `crew config` marks them `plugin kds-studio`. Runs keep the servers they started with; enabling or changing a plugin affects runs started afterwards.
- **No silent replacement.** A plugin server named like one of the team's own servers, or like another enabled plugin's, is an error: the team does not load until you rename its server or turn a plugin off. A plugin's server does replace a server for every project (global.yaml) of the same name, and Tools says so.
- **Secrets.** A `secret` setting holds the *name* of the environment variable with the secret, never the secret: crew stores it as `${NAME}` and resolves it only when it starts the plugin's server or health check, refuses a value that looks like a secret without repeating it, and `crew keys` lists the variable as one the team needs (`crew keys set NAME` saves it).
- **Skills** are attached to each run as documents that only the agents of the kinds the plugin names see: in full on their first turn, and with `read_document("<plugin id>/<path>")` afterwards. An Agent Skill is a folder: the other text files beside a listed `SKILL.md` (its `references/`, `examples/`) come with it, listed by name and read when the skill points to them (`read_document("references/editorial.md")` finds the skill's own).
- **Health.** `crew doctor` runs the health check of each plugin the team enables and lists its servers and skills; a failing check, a missing setting or a team that enables a plugin this computer does not have fails the setup. Outside a project it checks every installed plugin with its defaults.
- **Publishing and approvals stay yours.** A plugin adds tools under the policy you saw; it gets no way to approve its own calls or to publish.

### Writing a manifest

```yaml
schema_version: 1
id: kds-studio                  # 1-32 lowercase letters, digits and hyphens
name: KDS Studio
version: 0.3.0
description: Narrated whiteboard explainer videos from declarative storyboards.
docs: README.md                 # a file in the plugin folder
settings:
  workspace: {label: Studio workspace folder, type: path, default: "${plugin_dir}", required: true}
  command:   {label: kds-studio command, type: command, default: kds-studio,
              description: The kds-studio program, by name on PATH or by its full path.}
doctor:
  command: "${settings.command}"
  args: [--json, doctor]
  env: {KDS_WORKSPACE: "${settings.workspace}"}
  timeout_seconds: 60           # optional; 1-600, default 60
skills:
  - path: skills/kds-video-production/SKILL.md
    agents: [supervisor, worker, reviewer]
mcp_servers:
  studio-dev:
    command: "${settings.command}"
    args: [mcp, --transport, stdio, --role, developer]
    env: {KDS_WORKSPACE: "${settings.workspace}", KDS_CLIENT_ID: crew-developer}
    agents: [worker]
    local: true
    allow: [studio_save_storyboard, studio_submit_job, studio_cancel_job, studio_request_approval]
    timeout_seconds: 120
```

| Part | Rules |
| --- | --- |
| Placeholders | `${plugin_dir}` (the plugin folder), `${settings.<key>}`, and `${ENV_VAR}`, which crew expands from its environment when it starts the program. Anything else is an error. A setting's default may use `${plugin_dir}` and `${ENV_VAR}`, not other settings. |
| Settings | `label` and `type` are required; `default`, `required` and `description` are optional. Types: `path` (made absolute: a team's value against the team file's folder, a default against the plugin folder; `~` is the home folder), `command` (a name looked up on PATH, or a path), `string`, and `secret` (the name of an environment variable in capitals; its default must be such a name). |
| `mcp_servers` | The same fields and checks as a team file's `mcp_servers`. `agents` names roles (`supervisor`, `researcher`, `worker`, `reviewer`; `planner` and `developer` read as `supervisor` and `worker`), since a plugin cannot know a team's agent names. |
| `doctor` | Passes when it exits with 0 and, if it prints a JSON object with an `ok` field, that is true; the object's `problems` (strings) are shown as the reasons. It runs in the plugin folder without crew's secret-looking variables (its `env` passes what it needs); `command: crew` is this crew. |
| `skills` | Text files inside the plugin folder, at most 512 KB each, each listed once, with the roles that get it (none: every agent). When the file is a `SKILL.md` in a folder of its own, the other text files in that folder and below it come with it for the same roles (hidden files, binaries and files over 512 KB left out; at most 100 files, 4 MB in all). |

Unknown fields are refused, and `crew plugins add` lists every problem at once with the field it is in. A plugin must offer servers, skills or both.

## Proxmox VE

Agents can read a Proxmox VE cluster, manage it with your approval, and run commands inside crew's containers, through one server: crew's own, `crew proxmox mcp`. For the Proxmox API's tools it runs [ry-ops/proxmox-mcp-server](https://github.com/ry-ops/proxmox-mcp-server) in Docker and passes its tools through unchanged; beside them it offers `container_exec` ([Commands inside crew's containers](#commands-inside-crews-containers)). Add it to a team from team settings (**Tools**, **Add server…**, **Proxmox VE**), or start a team that reports on a cluster with `crew init --preset proxmox`.

**A token for crew.** On a node, create a user for crew and an API token for it. Proxmox shows the token's secret only once:

```sh
pveum user add crew@pve --comment "crew agents"
pveum acl modify / --users crew@pve --roles PVEAuditor
pveum user token add crew@pve crew --privsep 0
```

PVEAuditor lets agents read everything and change nothing. Before agents can ask for changes, give the user a role with those rights on the guests concerned, for example `pveum acl modify /pool/lab --users crew@pve --roles PVEVMUser`. Proxmox decides what the token may do; crew's policy decides what waits for you. Save the token's name and secret with `crew keys set PROXMOX_TOKEN_NAME` (here `crew`) and `crew keys set PROXMOX_API_TOKEN`, or set them under **Environment** in team settings. The name is a variable too, because crew treats every setting named like a credential (TOKEN, SECRET, KEY, …) as one.

**The node's certificate.** The server sends the token only to a node whose certificate it can check. Adding Proxmox VE asks for the certificate's SHA-256 fingerprint, which the node's **System > Certificates** page and `pvenode cert info` show (`pveproxy-ssl.pem` if the node has one, otherwise `pve-ssl.pem`). Leave it empty to set `PROXMOX_TLS_FINGERPRINT` under Environment later.

**What adding Proxmox VE writes:**

```yaml
mcp_servers:
  proxmox:
    command: crew                 # crew's own binary, wherever it is installed
    args: [proxmox, mcp]
    env:
      PROXMOX_HOST: pve.lan
      PROXMOX_PORT: "8006"
      PROXMOX_USER: crew@pve
      PROXMOX_TOKEN_NAME: ${PROXMOX_TOKEN_NAME}
      PROXMOX_TOKEN_VALUE: ${PROXMOX_API_TOKEN}
      PROXMOX_TLS_FINGERPRINT: "AB:CD:…"
      PROXMOX_TOOLSETS: nodes,qemu,lxc,storage,cluster
      PROXMOX_NO_DELETE: "true"
      PROXMOX_NO_GUEST_EXEC: "true"
      PROXMOX_WAIT_TIMEOUT: "240"
    allow: [container_exec]       # commands in containers run without asking
    deny: [set_node_subscription_key]
    timeout_seconds: 600
```

- **One server, two parts.** With a token in its settings, crew starts the API server (`docker run -i --rm` with the pinned image) and hands it every `PROXMOX_` setting by name, never on a command line; `PROXMOX_POOL` and `PROXMOX_SSH_PORT` are crew's own. Leave out `PROXMOX_USER` and the `PROXMOX_TOKEN_` settings for `container_exec` alone. Without Docker, the server says so. `crew mcp proxmox` lists the tools agents see, with their policy.
- **Reads run, changes wait for you.** The server marks its read tools read-only, so agents list nodes, guests, storage, tasks and logs without asking. Starting, stopping, snapshots, backups and every other change wait for your approval. The server itself refuses deletes and commands inside guests, including consoles and guest passwords. Add `PROXMOX_PROTECTED_VMIDS: "100,101"` to keep guests out of reach altogether, or `PROXMOX_NO_POWER: "true"` to hide power actions. `PROXMOX_NO_SECRETS` cannot be used, because crew requires a `${NAME}` value for any setting named like a credential; the one credential tool in these toolsets is denied instead. Commands in containers run without asking (`allow: [container_exec]`), because crew's runner limits what they reach; answer **Ask before each command** when you add Proxmox VE to have them wait for you too.
- **Every tool costs context.** These toolsets hold about 190 tools, roughly 27k tokens in each turn of every agent that may use the server. Give the server only to the agents that need it (`agents: [supervisor]`), and narrow `PROXMOX_TOOLSETS` (`nodes`, `qemu`, `lxc`, `storage`, `cluster`, `access`, `firewall`, `disks`, `ceph`, …). `crew mcp proxmox` lists the tools agents see, with their policy.
- **Long tasks.** Clones, backups and migrations return a task ID; with `wait: true` the server waits for the task, up to `PROXMOX_WAIT_TIMEOUT` seconds, then reports it as still running. Keep that below `timeout_seconds`, so crew never cuts a call off and marks it uncertain.
- **A pinned release.** crew runs a release of the API server, not `latest` (`ghcr.io/ry-ops/proxmox-mcp-server:3.1.2`), and moves it with crew's own updates. Check an image with `gh attestation verify oci://ghcr.io/ry-ops/proxmox-mcp-server:<tag> --repo ry-ops/proxmox-mcp-server`. Docker pulls it the first time; if crew gives up waiting for the server while it does, run `docker pull` with that image once.
- **Older team files** that run the API server with `command: docker` and commands as a second `crew proxmox mcp` server keep working. To make them one, give the `crew proxmox mcp` server the API server's `env` (not its `args`), add `container_exec` to its `allow` and `timeout_seconds: 600`, and remove the Docker one.

### Commands inside crew's containers

The Proxmox API cannot run a command inside an LXC container, so neither can the API server. crew can: `crew proxmox setup` installs a small runner on a node, and crew's Proxmox server offers a `container_exec` tool that reaches it, beside the API's tools. Agents can then make a container, start it, and work inside it (install packages, run updates, check its network) without you.

**What crew may reach.** The runner runs commands only inside running, unprivileged containers in one pool, `crew`, on any node of the cluster (it reaches other nodes the way Proxmox does, over the cluster's own SSH). The command runs inside the container as its root, never on the node. crew logs in with an SSH key of its own, which root's `authorized_keys` allows to run the runner and nothing else (`command=…,restrict`: no shell, terminal or forwarding). Your other guests stay out of reach, and so do privileged containers, even in the pool.

**Set a node up**, from a terminal on each computer that runs the team (each has a key of its own; on a crew server, as the service's user). With `--grant`, name the API token the Proxmox server uses, so agents can make containers too:

```powershell
crew proxmox setup root@pve01 --grant crew@pve!CrewAI
```

ssh asks for root's password once. The setup:

- makes crew's key (in crew's settings folder, `proxmox/`) and installs the runner as `/usr/local/sbin/crew-pct-exec`;
- makes the `crew` pool if it is missing (`--pool` names another);
- allows the key to run the runner, and nothing else;
- with `--grant`, gives the user and the token (both, so it works whether Privilege Separation is on or off) the rights to make containers in the pool, and nothing outside it: PVEAuditor on `/` to read the cluster, PVEVMAdmin on `/pool/crew`, PVEDatastoreUser on the storage for disks and templates (`--storage`, default `local,local-lvm`), and PVESDNUser on the bridge (`--bridge`, default `vmbr0`). It checks that the user, token, storage and bridge exist before it changes anything;
- checks that crew reaches the runner.

Try it with `crew proxmox exec pve01 <CTID> -- ping -c 4 google.com`.

Proxmox lets the token make a container only when the request names the pool, so agents create containers with `pool=crew` (and `unprivileged=1`, which the runner requires); the tool's description tells them so.

**Agents' tool.** `container_exec` comes with the Proxmox server, on the node in its `PROXMOX_HOST`; Adding Proxmox VE (**Add server…**) asks whether commands wait for you. To give it to every project at once, use the same button on the page of [servers for every project](#servers-for-every-project).

- **Without asking, end to end.** For agents to make and start containers without waiting for you too, set the Proxmox server's `allow` to `["*"]` (its **Allow** list in team settings). The token's rights are then what keeps agents in the pool, and `PROXMOX_NO_DELETE` still keeps deletes out of reach.
- **Long commands.** A command may run for up to 570 seconds (crew waits at most 600 for a tool). Agents start longer work in the background (`nohup … > /root/job.log 2>&1 &`) and read its log later. Output is cut to its last 64 KiB.
- **Taking it back.** Remove crew's line (it starts with `command="/usr/local/sbin/crew-pct-exec"`) from `/root/.ssh/authorized_keys` on a node; on Proxmox that file is shared by the whole cluster. Then delete the runner, and remove the token's rights under Datacenter, Permissions.

### Scheduled Proxmox reports

`crew init --preset proxmox` writes a team that reports on the cluster on a schedule and changes nothing. Keep it in the repository that describes your infrastructure (Ansible, Terraform, notes), so agents can compare what runs with what is written down.

- **health**, daily: quorum and offline nodes, high CPU, memory or load, storage over 85% full, tasks that failed in the last 24 hours (with the end of their logs), and guests set to start at boot that are not running.
- **backups**, weekly: guests no backup job covers, guests with no successful backup in the last 7 days, failed backup tasks, and snapshots older than 30 days.

The `ops-lead` supervisor answers each job with a report, and the reviewer spot-checks it against the cluster; only those two may use the server. Both `read_only: true` (crew shows agents only the read tools) and `PROXMOX_READ_ONLY` (the API server refuses every write, and crew offers no commands in containers) are set. Set `PROXMOX_HOST` in the file, save `PROXMOX_TOKEN_NAME`, `PROXMOX_API_TOKEN` and `PROXMOX_TLS_FINGERPRINT`, check with `crew mcp`, try the jobs with `crew automate once`, then schedule them with `crew automate watch`.

To let agents act, remove both read-only settings and give the token the rights: every change then waits for your approval in the TUI, `crew inbox` or `crew approve`, unless an `allow` glob such as `create_vm_snapshot` lets it run. The file has a commented-out weekly snapshot job to start from.

### Running crew on a server (Proxmox)

A laptop that sleeps misses scheduled jobs, and a session stops when its computer does. Run crew on an always-on machine instead, such as a container on a Proxmox cluster, and reach it from anywhere: the desktop app shows it over SSH, the Discord bot runs there, and your PC links to it whenever it is on, so work that needs the PC waits for it.

**Your SSH key.** The desktop app and `crew link` log in to the server with an SSH key, never a password. On your PC, in PowerShell, make a key if you have none and copy its public half to the node:

```powershell
ssh-keygen -t ed25519            # only if you have no key yet; Enter takes the defaults
scp $env:USERPROFILE\.ssh\id_ed25519.pub root@<node>:/root/pc.pub
```

**A container.** On the node, make an unprivileged Debian container that has your key:

```sh
pveam update
pveam available --section system | grep debian       # pick the newest debian-13-standard
pveam download local debian-13-standard_<version>_amd64.tar.zst
pct create 210 local:vztmpl/debian-13-standard_<version>_amd64.tar.zst \
  --hostname crew --unprivileged 1 --features nesting=1,keyctl=1 \
  --cores 4 --memory 8192 --swap 2048 --rootfs local-lvm:64 \
  --net0 name=eth0,bridge=vmbr0,ip=dhcp --onboot 1 \
  --ssh-public-keys /root/pc.pub
pct start 210
```

| Setting | Value | Why |
| --- | --- | --- |
| Template | Debian 13 standard (12 works too) | `crew server install` sets up a systemd service |
| Unprivileged | yes | root in the container is not root on the node |
| Features | `nesting=1,keyctl=1` | Docker inside the container, for the Proxmox server's API tools and `execution.mode: container`; Debian 13's systemd wants nesting too |
| Cores | 4 (2 at least) | every agent is a CLI process of its own, and builds and tests run here |
| Memory | 8 GB and 2 GB swap (4 GB at least) | a Claude Code agent takes about 0.5 GB; a team of three or four and a build fit |
| Disk | 64 GB (32 at least) | every run gets a git worktree of its own, besides package caches and Docker images |
| Network | `vmbr0`, an address that does not change | the app and `crew link` connect to it by its SSH address |
| Start at boot | yes | crew's service starts with the container |
| SSH key | your PC's public key | the app and `crew link` log in with it |

- **A fixed address.** Reserve the container's address on your router (`pct config 210` shows its MAC address), or give it one in `--net0`: `ip=192.168.1.50/24,gw=192.168.1.1`.
- **Storage.** `local-lvm` is the node's default storage; use yours (`local-zfs`, …).
- **Large builds.** Gradle builds and other memory-hungry projects want 12–16 GB. Or keep those projects on your PC: work for them waits on the server until the PC is on (see Linking your PC below).
- **Without Docker** (no Proxmox API tools, `execution.mode: local`), `keyctl=1` can go; keep `nesting=1`. Proxmox recommends a VM for Docker: if Docker misbehaves in the container, a VM with the same sizes works the same way.
- **Tailscale in the container** needs the tunnel device. Add these lines to `/etc/pve/lxc/210.conf` and restart the container, or run Tailscale on the node as a subnet router instead:

  ```
  lxc.cgroup2.devices.allow: c 10:200 rwm
  lxc.mount.entry: /dev/net/tun dev/net/tun none bind,create=file
  ```

**crew as a service.** Build crew for Linux (`$env:GOOS="linux"; $env:GOARCH="amd64"; go build -o crew ./cmd/crew` in PowerShell), copy it in from the node with `pct push 210 crew /root/crew --perms 0755`, and in the container run:

```sh
/root/crew server install          # as root; --user NAME runs the service as another user
```

It installs crew as `/usr/local/bin/crew` and adds a systemd service, `crew`, that starts with the machine and runs `crew server run`:

- the scheduled jobs (automations) of every project on the server, including ones that came due while it was down;
- runs and sessions that were interrupted (a reboot, an update) start again by themselves; a run whose runner keeps failing is retried at most three times an hour;
- the Discord bot, once a bot token is saved;
- the hub your computers link to.

Its log is `journalctl -u crew -f`, and `crew server status` lists the projects, the linked computers and what waits for them. To update crew, copy the new build over `/usr/local/bin/crew` and `systemctl restart crew`; runs keep going through the restart.

**Tools, keys and projects.** As the service's user, install git, Docker if the team uses containers, and the backends the teams use (Claude Code for most presets), then check with `crew doctor`. A server has no system keychain, so `crew keys set NAME` saves keys in `~/.config/crew/secrets.json`, which only that user can read; restart the service after saving keys. Add the repositories crew works on with `crew projects add`: a folder, or a git URL it clones into `~/projects` (the server needs access to it: a deploy key, or `gh auth login`).

```sh
crew keys set ANTHROPIC_API_KEY
crew projects add https://github.com/you/infra.git
systemctl restart crew
```

**Discord.** Save the bot token on the server (`crew keys set DISCORD_BOT_TOKEN`) and restart the service; the bot then runs there day and night, and shows the sessions of every linked computer too. Stop `crew discord` on your other computers: one bot per token.

**The desktop app.** The app reaches the server over SSH with your key; nothing new listens on the network. From outside your home network, reach the node through a VPN such as Tailscale or WireGuard. Connect once from PowerShell to accept the server's host key (use the container's address):

```powershell
ssh root@crew.lan crew version
```

A server made without `--ssh-public-keys` needs your key added once (this asks for its password):

```powershell
type $env:USERPROFILE\.ssh\id_ed25519.pub | ssh root@crew.lan "mkdir -p ~/.ssh && cat >> ~/.ssh/authorized_keys"
```

Then, in the app, **Settings** › **Where crew runs** (or the server button at the bottom of the sidebar, next to **Check setup**) adds the server and switches between **This computer** and it. On the server, the app shows the server's projects and runs, starts sessions there, and adds projects by path or git URL. Each place keeps its own sidebar, drafts and open page.

**Linking your PC.** Work that needs your PC, such as a session in a repository that lives on it, can wait on the server until the PC is on. Link the PC with:

```powershell
crew link --server root@crew.lan
```

While it runs, the server reaches the PC's sessions (so Discord shows them), and what you ask of the PC while it is off (a message, an approval, `/crew start` in one of its projects, `/crew pause`) waits in the server's queue and runs as soon as the PC links; Discord marks it ⏳ and then ✅. `crew link` also runs the PC's own scheduled jobs, ones that came due while it was off included. The app can keep the PC linked while it is open (**Settings** › **Where crew runs** › **Link this computer**, or the server button's **Link this computer to a server…**); to stay linked from login without the app, run `crew link --quiet` from a Task Scheduler task. On the server, `crew queue` lists what waits and `crew queue cancel ID` drops an item.

A linked computer answers only what Discord and queued work need: listing and reading runs and sessions, messages, answers, approvals, starting a session, and pause, resume, cancel, end, publish and apply. The server cannot change the computer's keys, team files or settings through the link.

## Antigravity CLI (`agy`)

Set `backend: antigravity` on any agent (or `crew init --preset antigravity`). Install `agy` with `irm https://antigravity.google/cli/install.ps1 | iex` and check it with `crew doctor`.

Each agent runs `agy --input-format stream-json --output-format stream-json` from a crew-owned scratch workspace (`<run>/tmp/agy/<agent>`) that holds `.agents/mcp_config.json` (the crew MCP server, with a token scoped to the turn) and `.agents/hooks.json` (the policy hook). The repository worktree is attached with `--add-dir`, so no Antigravity files are written into your repo; worker turns use `--mode accept-edits`, and conversations resume with `--conversation <id>`. If `agy` never starts the crew MCP server during a task turn, the turn fails with that reason instead of idling.

**Authentication and terms.** Google's Antigravity FAQ says headless `agy` is intended for direct scripting and CI, and that wrapping it inside third-party applications is not supported under consumer plans. Authenticate `agy` for crew with a Gemini API key (`"modelProvider": "gemini"` in `~/.gemini/antigravity-cli/settings.json` plus `GEMINI_API_KEY`) or Google Cloud ADC (`AGY_ADC_AUTH=true`). `crew doctor` warns when `agy` would use a personal Google sign-in. A personal account must pass Google's age verification (myaccount.google.com/age-verification) and sign in again afterwards; without credentials `agy` waits for an interactive sign-in, which crew detects and reports at once.

## How it works

```mermaid
flowchart TD
    T["TUI / headless CLI"] <-->|"Unix socket + token"| R["Runner & coordinator"]
    R <--> S["SQLite (WAL) + artifact store"]
    R <--> A["Adapters (interface v1)"]
    A <--> C["Claude Code: claude -p stream-json"]
    A <--> O["Codex: app-server JSON-RPC"]
    A <--> G["Gemini CLI: headless stream-json"]
    A <--> V["Antigravity: agy stream-json + PreToolUse hook"]
    A <--> H["Managed agent loop"]
    H <--> X["Grok: xAI chat completions + SSE"]
    H <--> L["Ollama: /api/chat streaming"]
    C & O & G & V -.->|"stdio MCP"| B["crew mcp-bridge"] -.-> R
    V -.->|"crew agy-hook"| R
    R <--> E["Workspace (git worktrees) & execution manager (container/local)"]
```

* **One coordinator per run** holds a lease (heartbeat) in SQLite. Every task transition, message, delivery-outbox row and event commits in one transaction; events are published only after commit. Clients subscribe with a cursor and get missed events replayed, or a fresh snapshot when the cursor is too old.
* **Task states** follow the spec table (queued → running → waiting / ready for review → reviewing → changes requested → … → completed/failed/cancelled) with optimistic versions and assignment leases. Run state is separate (running, paused, blocked, cancelling, …).
* **Messaging**: `send_message`, `ask`, `reply`, `handoff`, `get_inbox`, plus `get_task` and `report_blocked`. Envelopes carry schema version, ids, run/task, authenticated sender, recipient, type, reply/question ids, artifacts and an idempotency key. Delivery is at-least-once with stable inbox order and deduplication; `ask` returns a question id at once and the asker's task waits until every answer arrives. Wait cycles are refused; question deadlines block the task for a human decision (a question asked while helping on someone else's task only expires). A message from the operator to a blocked agent wakes it: it gets a turn to read the message, and its own blocked tasks go back to the queue, as with `crew retry`, except a task at its revision limit.
* **Workflow tools**: `submit_plan` (approval gate, editable by the human), `submit_for_review` (the coordinator records a candidate commit — agents never commit), `run_check` (fresh disposable checkout of the exact revision, output stored as an artifact), `submit_review` (approval needs a passing check on that revision and all configured checks). A new commit after review requires a new review; publication re-verifies the branch head against the approved revision.
* **State lives in the repository**: each repository keeps its runs in its own `.crew` folder: the SQLite database (conversations, tasks, events) and each run's directory (runner log, worktree, checkouts, artifacts). crew writes a `.crew/.gitignore` so none of it reaches Git (a team file at `.crew/team.yaml` stays tracked). `~/.crew/projects` lists the repositories, so `crew status` and `crew attach <run>` work from anywhere. `CREW_HOME` keeps every repository's runs in one directory instead. `git clean -x` deletes the folder.
* **Isolation**: each run gets its own branch and worktree from a recorded base commit; agents never write to your working directory. Approved work reaches it only through crew's merge (`workflow.apply`), which stops rather than overwrite uncommitted work. With several workers, each part of a plan gets its own branch and worktree, merged into the run branch once approved. Supervisors and researchers read a snapshot, reviewers read an isolated checkout of the candidate, checks run in throwaway checkouts (in a container with `--network none`, no capabilities and no runtime socket when `mode: container`).
* **Host shell or containers**: with `execution.mode: local`, agent commands run directly on your machine with no sandbox. The home screen warns about this under the team line, and `crew doctor` says so too. When Docker is running, `crew doctor --use-containers` switches the team file to `mode: container` (keeping its comments) with an image that matches the repository's toolchain (`golang:<version>` from `go.mod`, `node:22` from `package.json`, and so on), or the one you pass with `--image`. crew never pulls images; doctor prints the `docker pull` command when the image is missing. Runs already started keep their pinned settings.
* **Policy is enforced, not requested**: profiles map to capabilities (`plan`: read/message/plan; `develop`: + write/exec/submit/check; `review`: read/message/check/review). Claude Code runs with a restricted tool set, its native shell disabled (commands go through `run_command` → execution manager) and permission prompts routed to crew policy via `--permission-prompt-tool`; Codex escalations and file approvals arrive as app-server requests; Gemini gets system-level settings that exclude shell and web tools; Antigravity runs every native tool call through a `PreToolUse` hook (`crew agy-hook`) that asks crew policy and fails closed. Paths outside the workspace and `.git` are refused. Every denial is recorded. Repository content and agent messages cannot grant permissions.
* **Credentials** come from each backend's own login or from environment references. Backend processes receive only their own credentials; the publishing token (`publish.token_env`) is used only by the coordinator. Known secrets and secret-shaped strings are redacted before persistence and again on export.
* **Recovery**: on start the runner marks interrupted turns, kills orphaned backend process trees, re-queues deliveries, expires stale tool approvals, reports uncommitted workspace changes before any further edit, and reconciles pushes and PRs against the remote (`git ls-remote`, `gh pr list`) so nothing is duplicated. Managed-loop tool calls are recorded before execution; a mutation interrupted before its result was recorded is detected from its effect and never repeated. When a backend can no longer resume an agent's conversation (Claude Code, Gemini CLI and Antigravity keep conversations per directory, which changes when a run moves and for each review checkout), the turn continues in a new conversation that starts with a recap of the agent's earlier messages and notes.
* **Ollama**: per-endpoint concurrency limit (default 1, queued requests cancellable), probes for endpoint health, installed model and digest, tool capability and context length, plus an optional tool-call probe (`doctor --online`). Models are never pulled implicitly. Context construction reserves room for tool schemas and output; exhaustion, missing models, OOM and malformed tool calls become specific, recoverable blocked states.
* **`data_policy: local_only`** rejects cloud backends, non-loopback endpoints (unless listed in `inference.approved_local_endpoints`), publication and container network access at validation time, and is re-checked before execution. The runner never escalates a local task to a cloud model.

Package map: `cmd/crew` (CLI and `crew api`), `editors/vscode` (VS Code extension), `desktop` (desktop app, its own Go module), `internal/integrations` (external MCP servers), `internal/coord` (coordinator), `internal/runner` (scheduler, socket server, recovery), `internal/adapter/*` (backends), `internal/tui`, `internal/store` (SQLite + migrations), `internal/workspace` (git), `internal/execm` (process trees, containers), `internal/mcpbridge`, `internal/config` (+ `schema.json`), `internal/redact`, `internal/sanitize`, `internal/doctor`.

## Verification status

`go test ./...` runs the automated coverage below. "Fake" means a protocol-faithful fake of the backend (the real wire format, scripted responses), because the backend is not installed on the development machine.

| Spec acceptance scenario | Status |
| --- | --- |
| Codex adapter | Verified live with Codex CLI 0.172.0 in all three roles; app-server protocol checked against `codex app-server generate-json-schema`; crew runs the native `codex.exe` behind the npm shim and pre-approves only its own MCP tools |
| Antigravity (`agy`) adapter | Verified live with `agy` 1.5.20 in all three roles (plan, implement with `go test` required, review: completed in 1m40s); the PreToolUse hook enforces crew policy in headless mode; also contract-tested against a fake `agy` |
| 1. Claude plans, Codex develops, Gemini reviews | Claude Code verified live in all three roles; Codex (CLI 0.172.0, `gpt-6.2-sol`) verified live in all three roles, completing in 2m23s; Gemini adapter contract-tested against a fake CLI, so the exact mixed lineup has not run live |
| 2. Detach and reattach during execution | Verified: runner continues without the TUI; reattach replays missed events by cursor |
| 3. Runner killed mid-delivery / edit / publication | Restart test keeps a waiting question; deliveries re-queued; workspace state reported; push/PR reconciled before retry (publication not exercised against a live remote) |
| 4. Duplicate delivery → single transition; correlated replies | Tested (idempotent reply; replies bound to question ids) |
| 5. Quota, auth, incompatible, network failures | Classified to specific blocked states; auth and missing-model tests; retry and reassignment paths tested. Usage limits wait for their reset and continue: tested with the mock backend and with fake Claude Code and Codex limit events; not yet seen against a live limit |
| 6. New commit after review needs new review and checks | Implemented (gate compares worktree HEAD to the reviewed revision); approvals bound to revisions are tested |
| 7. Cancel during a tool command | Tested: 30 s command's process tree killed, run cancelled in ~2.5 s |
| 8. Out-of-permission tool | Tested via coordinator and via the MCP bridge; denial recorded |
| 9. Review / time limit | Review-revision limit tested; turn, time and cost limits stop scheduling and record unresolved findings |
| 10. Export with credentials in output | Export redacts env secrets and secret patterns; checks carry revision and output |
| 11. Grok planner + Ollama developer | Full run against fake xAI (SSE, chunked tool args) and fake Ollama; handoff recorded; key never persisted |
| 12. Fully local Ollama, local_only | Full run against a fake local endpoint; validation rejects cloud backends and publication |
| 13. Missing model, failed probe, malformed args, context exhaustion | Tested (missing model, no tool capability, bounded malformed repair, context budget) |
| 14. Restart between tool execution and result | Tested: effect detected, mutation not repeated |
| 15. Two agents share an Ollama endpoint | Tested: concurrency limit holds, queued request cancellable |
| External MCP servers (GitHub, Jenkins, …) | Tested against in-process HTTP and stdio MCP servers: tool policy, approval flow, idempotent repeats, declines, timeouts recorded as uncertain, secret env vars not inherited; `crew mcp` and `doctor --online` checked against a stdio server. Not run against the real GitHub or Jenkins servers |
| CI watching and CI fixes | Tested end to end against a fake `gh` and a local bare remote: a failing check becomes an approval, then a "Fix CI" task that is reviewed and pushed to the same pull request and watched again; declining finishes the run; CodeRabbit app comments on the pull request reach a worker. Not run against real GitHub Actions or the CodeRabbit GitHub app |
| CodeRabbit reviewer | Contract-tested against a fake `coderabbit` CLI that emits the documented `--agent` JSON events (findings and the gate, clean approval, sign-in and skipped-review failures, detached checkouts). Not run against the real CodeRabbit service |
| `crew api` and the VS Code extension | The extension's API client is tested against a real `crew api` with a scripted team (start with `@file`, live events, plan approval, reply, completion, offline reads) and with team file edits (comments and CRLF kept, stale hash and invalid values refused, reset to default). The dashboard and settings pages are unit-tested and were checked in a browser with sample data; the extension has not been exercised in a running VS Code |
| Desktop app | The `crew api` bridge is tested against a fake `crew api` process (concurrent calls, pushed events, timeouts, a crash mid-request and restart); finding crew, links, shell-environment parsing, the command allowlist and settings are unit-tested, as are markdown safety, paths, diffs and run states in the frontend. Built and packaged on Windows and checked against real runs in the dev server's browser view (dashboard, documents, team settings, `crew doctor`, the new-run composer). CI builds the macOS (universal) and Linux apps and checks that they and their crew CLI start, but they have not been used by hand |

Not yet done (and honest about it): live qualification of Gemini CLI, Grok and Ollama (not installed / no key on the build machine); container execution was implemented but not exercised (Docker daemon was not running); a central tamper-resistant audit service, remote runners and multi-organization features are later milestones in the spec.
