# crew for VS Code

Supervise crew runs from the editor: start a run, watch its
tasks move through Plan, Build, Review and the pull request's CI, answer
agents' questions, approve plans and actions, look at the changes in VS Code's
diff editor, and edit the team's settings.

It works in VS Code and in editors built on it (Cursor, Windsurf, VSCodium).

## Install

Download `crew-vscode-<version>.vsix` from the [newest release](https://github.com/CarsonKopec/MultiAgentManager/releases/latest), then
in VS Code open the Extensions view, choose **⋯ › Install from VSIX…** and pick
it (or run `code --install-extension crew-vscode-<version>.vsix`). It needs the
crew program: the desktop app's installers put it on your PATH, or set
`crew.path`.

The extension looks for a newer release when VS Code starts, at most twice a
day, and offers to install it: **Install** downloads the release's `.vsix`,
checks it against the release's `SHA256SUMS`, installs it and offers to
reload the window. *crew: Check for Updates* looks any time; the
`crew.checkForUpdates` setting turns the automatic look off.

## What you get

- **Runs view.** This workspace's runs, newest first, with the stage each one
  is in. Each run expands into *Waiting for you*, its tasks grouped by stage
  (Plan, Build, Review, Other), the pull request's CI and its agents. Icons
  are colored by state, and running runs update live.
- **Run dashboard.** Click a run for an overview: the stages as a progress
  line, decisions waiting for you with Approve / Reject / Reply buttons, tasks
  (click one for its conversation, ± for its changes), CI, usage against the
  run's limits (turns, minutes, review rounds, cost), and the agents. Buttons
  pause, resume, extend or cancel the run.
- **CI.** Once crew opens the draft pull request, the run shows a *CI* node
  with every check (click to open it on GitHub), CodeRabbit's comments (click
  to open the file at the line) and the failed jobs' log. When CI fails and
  crew asks whether to send the failure to the developer, the notification
  has *Send to Developer* and *Leave It* buttons.
- **Build a team.** *crew: Build a Team…* (or *Build a team* in the empty
  Runs view) opens a page with three steps: a preset (lowest token usage,
  balanced, best quality or local only), how many agents of each kind, and
  each agent's AI and model, starting from the preset's picks. *Create team*
  writes the folder's `team.yaml` (*Replace team file* asks first when there
  is one) and opens its team settings.
- **Team settings.** *crew: Edit Team Settings…* (the gear in the Runs view,
  or in the title of an open `team.yaml`) edits the team file in a form:
  agents (backend, model, reasoning effort, CodeRabbit gate, turn minutes,
  instructions; each agent is a row that opens to its settings, and *Add
  agent…* asks for the role and name), workflow, CI after publishing, limits such as review
  revisions, total turns and run minutes, execution and publishing. Each
  value shows whether it is set in the file or a default; ↺ removes it so the
  default applies. Saving changes only those lines, so comments and
  formatting stay, and crew refuses a result that is invalid or a file that
  changed on disk meanwhile. Changes apply to runs started afterwards; use
  *Extend Limits* to give a running run more room. VS Code's Settings page
  (search for `crew`) has a *Limits* entry whose link opens this form at the
  Limits section.
- **Tools (MCP servers).** The settings form's *Tools* section adds MCP
  servers from templates with *Add server…*: *Jenkins* asks for the
  endpoint of the Jenkins MCP Server plugin and reads the credentials from
  `JENKINS_USER` and `JENKINS_API_TOKEN`; *GitHub* offers GitHub's hosted
  server, a local `github-mcp-server` or its Docker image, reading
  `GITHUB_PERSONAL_ACCESS_TOKEN`; *Proxmox VE* sets up crew's own Proxmox
  server; *Another server* takes any URL or command. Each server's URL or command, agents, allow/approve/deny globs,
  read-only, local, timeout, env, headers and basic auth are editable, and
  *Remove* takes it out on save. Credentials are only ever `${NAME}`
  references; the form refuses a literal password or token, and the
  extension names variables that are not set without showing any value.
  *List tools* runs `crew mcp` to connect and show each tool with its policy.
- **Schema.** With the YAML extension (`redhat.vscode-yaml`) installed,
  `team.yaml` gets validation and completion from crew's schema.
- **Needs you view.** Every pending plan, publish and tool approval and every
  question an agent asked you, across runs. Approve, reject or reply inline.
  A badge and the status bar show how many are waiting.
- **Notifications.** When an approval is requested, an agent asks you
  something, or CI on a run's pull request finishes, with Approve / Reject /
  Reply buttons. Turn them off with `crew.notifications`.
- **Conversations.** Click a task to open its conversation as Markdown: agent
  messages, reports and reviews, with consecutive tool calls collapsed into one
  line (expand it for each call's input and output).
- **Changes.** *Show Changes* on a task or run lists the changed files. Pick
  one to open it in the diff editor (base commit ↔ the candidate commit, or ↔
  the run's worktree while work is in progress), all of them in the
  multi-file diff editor, or the whole patch.
- **Plans and reports.** *Show Plan* renders the latest plan with its
  acceptance criteria; *Show Report* opens an advice task's report.
- **Start runs.** *crew: Start a Run…* asks for the task. Attach specs or notes
  with `@path`, e.g. `Implement @docs/spec.md`. Right-click a file in the
  explorer (or an editor tab) and choose *Start a crew Run with This File…* to
  start with `@that/file` filled in.
- **Message the agents.** The run dashboard has a message box at the bottom.
  Type `@` to pick an agent: `@developer` addresses one by name, `@reviewer`
  every agent with that role, `@all` everyone, and a unique start such as
  `@dev` is enough. A message that mentions several agents goes to each of
  them; one that mentions no one goes to the agent shown under *To* (the one
  at work, unless you pick another). After `@` you can also pick a repository
  file, which crew attaches. Enter sends and Shift+Enter starts a new line.
  The draft is kept while the dashboard redraws. *Message an Agent…* on an
  agent or a task in the Runs view opens the box with that agent (and task)
  chosen.
- **Act on runs.** Add a task, pause, resume, cancel, extend limits, retry or
  reassign a blocked task, all from the context menu.
- **Terminal UI.** *Open in Terminal UI* runs `crew attach <run>` in an
  integrated terminal.

## Requirements

- crew 0.2 or later on `PATH` (or set `crew.path`).
- A `team.yaml` in the workspace folder. *crew: Build a Team…* makes one from
  a preset; *crew: Create team.yaml* offers those presets and the ready-made
  team files (`crew init`); *crew: Check Setup* runs `crew doctor`.
- A trusted workspace: crew runs agents and commands from `team.yaml`, so the
  extension stays off in Restricted Mode.

## Settings

| Setting | Default | |
|---|---|---|
| `crew.path` | `crew` | The crew executable. |
| `crew.home` | (empty) | One state directory for every repository's runs (`CREW_HOME`). Empty keeps each repository's runs, conversations and logs in its own `.crew` folder. |
| `crew.allRepositories` | `false` | List runs from every repository, not only the open folders. |
| `crew.notifications` | `true` | Notify on approvals, questions and CI results. |

## How it works

The extension starts `crew api`, a JSON-lines protocol on stdin/stdout, and
does everything through it. Opening VS Code never resumes a stopped run: a run
whose runner is not serving is read from crew's store, and a runner starts only
when you act on the run (approve, reply, message, resume…). Credentials never
pass through the extension: agents and MCP servers read them from the
environment, as configured in `team.yaml`.

## Development

```powershell
cd editors/vscode
npm install
npm run compile
```

Press F5 in VS Code with this folder open to launch an Extension Development
Host, or package and install it:

```powershell
npm run package
code --install-extension crew-<version>.vsix
```

The package script passes `--skip-license --allow-missing-repository` so
`vsce` doesn't stop to ask about the missing license file and repository
field. Publishing to the Marketplace needs those for real: your own publisher
ID in `package.json` (`publisher`), a license file and a repository; see
[Publishing Extensions](https://code.visualstudio.com/api/working-with-extensions/publishing-extension).

Tests: `npm test` runs the rendering tests (Markdown, the run dashboard and
the settings page). The integration tests drive `crew api` with a scripted
team (start a run with an `@file`, approve the plan, answer the agent's
question, follow it to completion, read it back) and edit a team file through
`team` and `set_team`, when `CREW_BIN` points at a crew binary:

```powershell
$env:CREW_BIN = "C:\path\to\crew.exe"; npm test
```

Set `CREW_KEEP=1` to keep a failing run's directories for inspection.
