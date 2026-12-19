// crew for VS Code: supervise crew runs from the editor. Everything goes
// through `crew api`; the extension keeps no state of its own.

import { execFile } from "node:child_process";
import * as path from "node:path";
import * as vscode from "vscode";
import { API_VERSION, CrewClient } from "./api";
import { CrewDocuments, GIT_SCHEME, GitContent, SCHEME, docUri, gitUri, openMarkdown } from "./docs";
import { Approval, Artifact, BUILDER_PRESETS, CIStatus, Question, Run, Snapshot, Task, agentStateLabel, approvalLabel, checkLabel, ciDone, extendChoices, firstLine, isTerminal, parseDiffFiles, prLabel, shortRev, taskTitle, teamSupervisors } from "./model";
import { BuilderPanels, RunPanels, TeamPanels, openLink, openRunFile } from "./panels";
import { CrewState } from "./state";
import { InboxProvider, Node, RunsProvider, runLabel } from "./tree";
import { Updates } from "./updates";

let output: vscode.OutputChannel;

function log(line: string): void {
  output?.appendLine(`[${new Date().toLocaleTimeString()}] ${line}`);
}

function config() {
  const c = vscode.workspace.getConfiguration("crew");
  return {
    path: c.get<string>("path") || "crew",
    home: c.get<string>("home") || "",
    notifications: c.get<boolean>("notifications") ?? true,
  };
}

export function activate(ctx: vscode.ExtensionContext): void {
  output = vscode.window.createOutputChannel("crew");
  ctx.subscriptions.push(output);

  const client = newClient();
  const state = new CrewState(client, log);
  const docs = new CrewDocuments(state);
  const runs = new RunsProvider(state);
  const inbox = new InboxProvider(state);
  const runsView = vscode.window.createTreeView("crew.runs", { treeDataProvider: runs, showCollapseAll: true });
  const inboxView = vscode.window.createTreeView("crew.inbox", { treeDataProvider: inbox });
  const status = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Left, 50);
  status.name = "crew";
  const updates = new Updates(ctx, log);
  const runPanels = new RunPanels(ctx.extensionUri, state, report);
  const teamPanels = new TeamPanels(ctx.extensionUri, state, log);
  const builderPanels = new BuilderPanels(ctx.extensionUri, state, log, teamPanels);
  ctx.subscriptions.push(
    state,
    updates,
    docs,
    runPanels,
    teamPanels,
    builderPanels,
    runsView,
    inboxView,
    status,
    vscode.workspace.registerTextDocumentContentProvider(SCHEME, docs),
    vscode.workspace.registerTextDocumentContentProvider(GIT_SCHEME, new GitContent()),
    { dispose: () => client.dispose() },
  );

  function newClient(): CrewClient {
    const c = config();
    const cwd = vscode.workspace.workspaceFolders?.find((f) => f.uri.scheme === "file")?.uri.fsPath;
    return new CrewClient({ path: c.path, home: c.home, cwd, log });
  }

  // ---- status bar and badges ------------------------------------------------

  const updateStatus = () => {
    const live = state.runs.filter((r) => state.live.has(r.run.id) && !isTerminal(r.run.status)).length;
    const waiting = state.pending().length;
    if (state.runs.length === 0 && !state.error) {
      status.hide();
      return;
    }
    status.text = `$(organization) crew${live ? ` ${live} running` : ""}${waiting ? ` $(bell-dot) ${waiting}` : ""}`;
    status.tooltip = waiting ? `${waiting} decision${waiting === 1 ? "" : "s"} waiting for you` : live ? `${live} run${live === 1 ? "" : "s"} in progress` : "crew runs";
    status.backgroundColor = waiting ? new vscode.ThemeColor("statusBarItem.warningBackground") : undefined;
    status.command = waiting ? "crew.inbox.focus" : "crew.runs.focus";
    status.show();
    inboxView.badge = waiting ? { value: waiting, tooltip: `${waiting} waiting for you` } : undefined;
  };
  ctx.subscriptions.push(state.onDidChange(updateStatus));

  // ---- notifications ------------------------------------------------------

  ctx.subscriptions.push(
    state.onEvent(({ run, event }) => {
      if (!config().notifications) {
        return;
      }
      if (event.type === "approval.requested" && event.payload?.id) {
        const a = event.payload as Approval;
        if (a.kind === "ci_fix") {
          ciAsked.add(`${run}/${a.revision ?? ""}`);
        }
        void notifyApproval(run, a);
      } else if (event.type === "question.created" && event.payload?.addressee === "human") {
        const q = event.payload as Question;
        void notifyQuestion(run, q);
      } else if (event.type === "ci.status" && event.payload?.state) {
        void notifyCI(run, event.payload as CIStatus);
      }
    }),
  );

  /** CI results already announced, by run, commit and state. */
  const ciSeen = new Set<string>();
  /** Failed commits crew asked about (a ci_fix approval says it all). */
  const ciAsked = new Set<string>();

  async function notifyCI(run: string, ci: CIStatus): Promise<void> {
    const key = `${run}/${ci.commit}/${ci.state}`;
    if (!ciDone(ci) || ciSeen.has(key) || ci.state === "cancelled") {
      return;
    }
    ciSeen.add(key);
    const pr = prLabel(ci);
    const openPR = "Open Pull Request";
    const showRun = "Show Run";
    let pick: string | undefined;
    switch (ci.state) {
      case "failed": {
        // The ci_fix approval, when crew asks, arrives with this event.
        await new Promise((r) => setTimeout(r, 1500));
        if (ciAsked.has(`${run}/${ci.commit}`)) {
          return;
        }
        const failed = (ci.checks ?? []).filter((c) => c.status === "failed").map(checkLabel);
        const names = failed.length ? ` (${failed.slice(0, 3).join(", ")}${failed.length > 3 ? ", …" : ""})` : "";
        const log = ci.log_artifact ? ["Show Log"] : [];
        pick = await vscode.window.showWarningMessage(`crew: CI failed on ${pr}${names}.${ci.summary ? " " + ci.summary : ""}`, showRun, openPR, ...log);
        if (pick === "Show Log") {
          await vscode.commands.executeCommand("crew.showCILog", { kind: "run", run } satisfies Node);
        }
        break;
      }
      case "passed":
        pick = await vscode.window.showInformationMessage(`crew: CI passed on ${pr}.`, openPR, showRun);
        break;
      case "merged":
        pick = await vscode.window.showInformationMessage(`crew: ${pr} was merged.`, openPR);
        break;
      default:
        pick = await vscode.window.showWarningMessage(`crew: stopped watching CI on ${pr}: ${ci.summary || ci.state.replace(/_/g, " ")}.`, showRun, openPR);
    }
    if (pick === openPR) {
      await openLink(ci.pr_url);
    } else if (pick === showRun) {
      runPanels.show(run);
    }
  }

  async function notifyApproval(run: string, a: Approval): Promise<void> {
    if (a.kind === "ci_fix") {
      const pick = await vscode.window.showWarningMessage(`crew: CI failed. ${a.action}?`, "Send to Developer", "Leave It", "Show Run");
      if (pick === "Send to Developer") {
        await vscode.commands.executeCommand("crew.approve", { kind: "approval", run, approval: a.id } satisfies Node);
      } else if (pick === "Leave It") {
        await vscode.commands.executeCommand("crew.reject", { kind: "approval", run, approval: a.id } satisfies Node);
      } else if (pick === "Show Run") {
        runPanels.show(run);
      }
      return;
    }
    const show = a.kind === "plan" ? "Show Plan" : "Show Details";
    const pick = await vscode.window.showInformationMessage(`crew: ${a.requester} requests approval — ${approvalLabel(a)}`, "Approve", "Reject", show);
    if (pick === "Approve") {
      await vscode.commands.executeCommand("crew.approve", { kind: "approval", run, approval: a.id } satisfies Node);
    } else if (pick === "Reject") {
      await vscode.commands.executeCommand("crew.reject", { kind: "approval", run, approval: a.id } satisfies Node);
    } else if (pick === show) {
      await (a.kind === "plan" ? openMarkdown(docUri(run, "plan")) : openMarkdown(docUri(run, "approval", a.id)));
    }
  }

  async function notifyQuestion(run: string, q: Question): Promise<void> {
    const pick = await vscode.window.showInformationMessage(`crew: ${q.asker} asks — ${firstLine(q.text, 160)}`, "Reply", "Show Conversation");
    if (pick === "Reply") {
      await vscode.commands.executeCommand("crew.reply", { kind: "question", run, question: q.id } satisfies Node);
    } else if (pick === "Show Conversation" && q.task_id) {
      await openMarkdown(docUri(run, "task", q.task_id));
    }
  }

  // ---- helpers --------------------------------------------------------------

  function report(err: unknown): void {
    const msg = (err as Error)?.message ?? String(err);
    log(`error: ${msg}`);
    void vscode.window.showErrorMessage(`crew: ${msg}`);
  }

  /** Runs an action and reports its failure. */
  function act<A extends unknown[]>(fn: (...args: A) => Promise<unknown>): (...args: A) => Promise<void> {
    return async (...args: A) => {
      try {
        await fn(...args);
      } catch (err) {
        report(err);
      }
    };
  }

  /** The run a command applies to: the clicked node, or one the user picks. */
  async function pickRun(n?: Node, filter?: (r: Run) => boolean): Promise<string | undefined> {
    if (n?.run) {
      return n.run;
    }
    const candidates = state.runs.filter((r) => !filter || filter(r.run));
    if (candidates.length === 0) {
      void vscode.window.showInformationMessage("crew: no matching runs in this workspace.");
      return undefined;
    }
    const pick = await vscode.window.showQuickPick(
      candidates.map((r) => ({ label: runLabel(r), description: `${r.run.status} · ${r.run.id}`, run: r.run.id })),
      { placeHolder: "Choose a run" },
    );
    return pick?.run;
  }

  async function snapshot(run: string): Promise<Snapshot> {
    const s = state.snapshots.get(run) ?? (await state.load(run));
    if (!s) {
      throw new Error(`could not load run ${run}`);
    }
    return s;
  }

  async function pickAgent(s: Snapshot, placeHolder: string, preferred?: string): Promise<string | undefined> {
    const agents = [...(s.agents ?? [])].sort((a, b) => (a.id === preferred ? -1 : b.id === preferred ? 1 : 0));
    const pick = await vscode.window.showQuickPick(
      agents.map((a) => ({ label: a.name, description: `${a.role} · ${a.backend} · ${agentStateLabel(a.state)}`, name: a.name })),
      { placeHolder },
    );
    return pick?.name;
  }

  function taskOf(s: Snapshot, n?: Node): Task | undefined {
    return n?.kind === "task" ? s.tasks?.find((t) => t.id === n.task) : undefined;
  }

  function folderFor(uri?: vscode.Uri): vscode.WorkspaceFolder | undefined {
    if (uri) {
      return vscode.workspace.getWorkspaceFolder(uri);
    }
    const folders = (vscode.workspace.workspaceFolders ?? []).filter((f) => f.uri.scheme === "file");
    const active = vscode.window.activeTextEditor?.document.uri;
    return (active && vscode.workspace.getWorkspaceFolder(active)) || folders[0];
  }

  /** Runs crew with arguments and returns its combined output. */
  function runCrew(args: string[], cwd?: string): Promise<{ code: number; out: string }> {
    const c = config();
    const env = { ...process.env, ...(c.home ? { CREW_HOME: c.home } : {}) };
    return new Promise((resolve) => {
      execFile(c.path, args, { cwd, env, windowsHide: true, maxBuffer: 16 << 20 }, (err, stdout, stderr) => {
        let code = 0;
        if (err) {
          const c = (err as { code?: number | string }).code;
          code = c === "ENOENT" ? 127 : typeof c === "number" ? c : 1;
        }
        const out = `${stdout}${stderr}`.trim() || (err && code === 127 ? `crew executable not found: ${c.path}` : "");
        resolve({ code, out });
      });
    });
  }

  function terminal(name: string, args: string[], cwd?: string): void {
    const c = config();
    const t = vscode.window.createTerminal({ name, shellPath: c.path, shellArgs: args, cwd, env: c.home ? { CREW_HOME: c.home } : undefined });
    t.show();
  }

  // ---- commands -----------------------------------------------------------

  const reg = (id: string, fn: (...args: any[]) => Promise<unknown>) => ctx.subscriptions.push(vscode.commands.registerCommand(id, act(fn)));

  reg("crew.refresh", async () => {
    await state.refreshRuns();
    await Promise.all(state.runs.filter((r) => state.snapshots.has(r.run.id)).map((r) => state.load(r.run.id)));
  });

  reg("crew.showLog", async () => output.show());

  async function newRun(prefill: string, folder?: vscode.WorkspaceFolder): Promise<void> {
    folder ??= folderFor();
    if (!folder) {
      throw new Error("open a folder inside a git repository to start a run");
    }
    const task = await vscode.window.showInputBox({
      title: `New crew run in ${folder.name}`,
      prompt: "Describe the task. Attach files with @path (relative to the folder), e.g. @docs/spec.md",
      value: prefill,
      valueSelection: [prefill.length, prefill.length],
      ignoreFocusOut: true,
      validateInput: (v) => (v.trim() ? undefined : "Describe what the team should do"),
    });
    if (!task) {
      return;
    }
    const res = await vscode.window.withProgress({ location: vscode.ProgressLocation.Notification, title: "crew: starting run…" }, () =>
      state.client.start(folder!.uri.fsPath, task),
    );
    log(`started ${res.run_id} on ${res.branch}${res.documents.length ? ` with ${res.documents.join(", ")}` : ""}`);
    for (const w of res.warnings) {
      log(`warning: ${w}`);
    }
    await state.refreshRuns();
    await state.load(res.run_id);
    const attached = res.documents.length ? ` Attached ${res.documents.join(", ")}.` : "";
    const warn = res.warnings.length ? ` ${res.warnings.length} warning(s) in the crew log.` : "";
    const pick = await vscode.window.showInformationMessage(`crew: run ${res.run_id} started on ${res.branch}.${attached}${warn}`, "Show Run", "Open in Terminal UI");
    if (pick === "Show Run") {
      runPanels.show(res.run_id);
    } else if (pick === "Open in Terminal UI") {
      terminal(`crew ${res.run_id}`, ["attach", res.run_id], folder.uri.fsPath);
    }
  }

  reg("crew.newRun", async () => newRun(""));

  /** Starts a session: a conversation with one of the team's supervisors. */
  reg("crew.newSession", async () => {
    const folder = folderFor();
    if (!folder) {
      throw new Error("open a folder inside a git repository to start a session");
    }
    let supervisor = "";
    try {
      const info = await state.client.team(folder.uri.fsPath);
      const names = teamSupervisors(info.team);
      if (names.length > 1) {
        const pick = await vscode.window.showQuickPick(
          names.map((n) => ({ label: n, description: [info.team?.agents[n]?.backend, info.team?.agents[n]?.model].filter(Boolean).join(" · ") })),
          { title: `New crew session in ${folder.name}`, placeHolder: "Talk with which supervisor?" },
        );
        if (!pick) {
          return;
        }
        supervisor = pick.label;
      }
    } catch {
      // crew says what is wrong with the team file when the session starts.
    }
    const message = await vscode.window.showInputBox({
      title: `New crew session in ${folder.name}`,
      prompt: "Your first message to the supervisor (optional). It answers questions, and plans work for the team when you ask for changes.",
      ignoreFocusOut: true,
    });
    if (message === undefined) {
      return;
    }
    const res = await vscode.window.withProgress({ location: vscode.ProgressLocation.Notification, title: "crew: starting session…" }, () =>
      state.client.startSession(folder.uri.fsPath, { supervisor, message }),
    );
    log(`started session ${res.run_id} with ${res.supervisor} on ${res.branch}`);
    for (const w of res.warnings ?? []) {
      log(`warning: ${w}`);
    }
    if (res.message_error) {
      void vscode.window.showWarningMessage(`crew: the session started, but your message was not sent: ${res.message_error}`);
    }
    await state.refreshRuns();
    await state.load(res.run_id);
    runPanels.show(res.run_id);
  });

  reg("crew.newRunWithFile", async (uri?: vscode.Uri) => {
    uri ??= vscode.window.activeTextEditor?.document.uri;
    if (!uri || uri.scheme !== "file") {
      return newRun("");
    }
    const folder = vscode.workspace.getWorkspaceFolder(uri);
    let rel = folder ? path.relative(folder.uri.fsPath, uri.fsPath) : uri.fsPath;
    rel = rel.split(path.sep).join("/");
    const ref = /\s/.test(rel) ? `@"${rel}"` : `@${rel}`;
    return newRun(`${ref} `, folder);
  });

  reg("crew.showRun", async (n?: Node) => {
    const run = await pickRun(n);
    if (run) {
      runPanels.show(run);
    }
  });

  reg("crew.showRunMarkdown", async (n?: Node) => {
    const run = await pickRun(n);
    if (run) {
      await openMarkdown(docUri(run, "run"));
    }
  });

  reg("crew.showCILog", async (n?: Node) => {
    const run = await pickRun(n);
    if (!run) {
      return;
    }
    const s = await snapshot(run);
    const id = s.ci?.log_artifact;
    if (!id) {
      void vscode.window.showInformationMessage("crew: this run has no CI failure log.");
      return;
    }
    const doc = await vscode.workspace.openTextDocument(docUri(run, "artifact", id, "log"));
    try {
      await vscode.languages.setTextDocumentLanguage(doc, "log");
    } catch {
      /* plain text then */
    }
    await vscode.window.showTextDocument(doc, { preview: true });
  });

  reg("crew.openPullRequest", async (n?: Node) => {
    const run = await pickRun(n, (r) => !!r.pr_url);
    if (!run) {
      return;
    }
    const s = await snapshot(run);
    const url = s.ci?.pr_url || s.run.pr_url;
    if (!url) {
      void vscode.window.showInformationMessage("crew: this run has not opened a pull request.");
      return;
    }
    await openLink(url);
  });

  reg("crew.openLink", async (target?: string | Node) => {
    if (typeof target === "string") {
      await openLink(target);
    } else if (target?.kind === "check") {
      const link = state.snapshots.get(target.run)?.ci?.checks?.[target.index]?.link;
      if (link) {
        await openLink(link);
      }
    }
  });

  reg("crew.openFileAt", async (run?: string, loc?: string) => {
    if (run && loc) {
      await openRunFile(state, run, loc);
    }
  });

  // Links (such as the one in VS Code's Settings) pass a section: command:crew.editTeam?["","limits"].
  reg("crew.editTeam", async (target?: vscode.Uri | string, section?: string) => {
    let repo = "";
    let file = "";
    if (typeof target === "string" && target) {
      repo = target;
    } else if (target instanceof vscode.Uri && target.scheme === "file") {
      // A team file from the explorer or an editor title.
      file = target.fsPath;
      repo = vscode.workspace.getWorkspaceFolder(target)?.uri.fsPath ?? path.dirname(file);
    } else {
      const folders = (vscode.workspace.workspaceFolders ?? []).filter((f) => f.uri.scheme === "file");
      if (folders.length === 0) {
        throw new Error("open a folder first");
      }
      const folder = folders.length === 1 ? folders[0] : await vscode.window.showWorkspaceFolderPick({ placeHolder: "Edit the team settings of…" });
      if (!folder) {
        return;
      }
      repo = folder.uri.fsPath;
    }
    await teamPanels.show(repo, file, typeof section === "string" ? section : "");
  });

  reg("crew.showPlan", async (n?: Node) => {
    const run = await pickRun(n);
    if (run) {
      await openMarkdown(docUri(run, "plan"));
    }
  });

  reg("crew.showApproval", async (n?: Node) => {
    if (n?.kind === "approval") {
      await openMarkdown(docUri(n.run, "approval", n.approval));
    }
  });

  reg("crew.showTimeline", async (n?: Node) => {
    const run = await pickRun(n);
    if (!run) {
      return;
    }
    const s = await snapshot(run);
    let task = taskOf(s, n);
    if (!task) {
      const pick = await vscode.window.showQuickPick(
        (s.tasks ?? []).map((t) => ({ label: `#${t.seq} ${taskTitle(t)}`, description: t.state, task: t })),
        { placeHolder: "Choose a task" },
      );
      task = pick?.task;
    }
    if (task) {
      await openMarkdown(docUri(run, "task", task.id));
    }
  });

  reg("crew.showDiff", async (n?: Node) => {
    const run = await pickRun(n);
    if (!run) {
      return;
    }
    const s = await snapshot(run);
    const task = taskOf(s, n);
    const view = await state.client.diff(run, task?.id ?? "");
    const files = parseDiffFiles(view.diff);
    const r = s.run;
    const candidate = task?.candidate_commit && view.revision === task.candidate_commit ? task.candidate_commit : "";
    const what = task ? `#${task.seq}` : "run";
    const right = (p: string, deleted: boolean) =>
      deleted ? gitUri(r.repo_path, "", p) : candidate ? gitUri(r.repo_path, candidate, p) : vscode.Uri.file(path.join(r.worktree_path, p));
    const left = (p: string, added: boolean) => gitUri(r.repo_path, added ? "" : r.base_commit, p);
    type Pick = vscode.QuickPickItem & { action: "all" | "patch" | "file"; file?: (typeof files)[number] };
    const items: Pick[] = [];
    if (files.length > 0) {
      items.push({ label: "$(diff-multiple) All changed files", description: `${files.length} file${files.length === 1 ? "" : "s"}`, action: "all" });
    }
    items.push({ label: "$(file-code) Whole patch", description: view.label, action: "patch" });
    for (const f of files) {
      items.push({ label: f.path, description: f.status === "renamed" ? `renamed from ${f.oldPath}` : f.status, action: "file", file: f });
    }
    const pick = await vscode.window.showQuickPick(items, { placeHolder: `${view.label} ${shortRev(view.revision)} — ${files.length} file(s) changed`, matchOnDescription: true });
    if (!pick) {
      return;
    }
    const title = (p: string) => `${path.basename(p)} (crew ${what}: base ↔ ${candidate ? shortRev(candidate) : "workspace"})`;
    if (pick.action === "patch") {
      const doc = await vscode.workspace.openTextDocument(docUri(run, "diff", task?.id ?? "workspace", "diff"));
      await vscode.window.showTextDocument(doc, { preview: true });
    } else if (pick.action === "file" && pick.file) {
      const f = pick.file;
      await vscode.commands.executeCommand("vscode.diff", left(f.oldPath, f.status === "added"), right(f.path, f.status === "deleted"), title(f.path));
    } else {
      const resources = files.map((f) => [vscode.Uri.file(path.join(r.worktree_path, f.path)), left(f.oldPath, f.status === "added"), right(f.path, f.status === "deleted")]);
      try {
        await vscode.commands.executeCommand("vscode.changes", `crew ${what}: ${view.label}`, resources);
      } catch {
        const doc = await vscode.workspace.openTextDocument(docUri(run, "diff", task?.id ?? "workspace", "diff"));
        await vscode.window.showTextDocument(doc, { preview: true });
      }
    }
  });

  reg("crew.showReport", async (n?: Node) => {
    const run = await pickRun(n);
    if (!run) {
      return;
    }
    const s = await snapshot(run);
    const task = taskOf(s, n);
    let reports = (await state.client.artifacts(run)).filter((a) => a.kind === "report" && (!task || a.task_id === task.id));
    reports.sort((a, b) => b.created_at.localeCompare(a.created_at));
    // An answer with reviewer notes is saved again at the same revision: show the newest copy.
    reports = reports.filter((a, i) => !a.revision || reports.findIndex((b) => b.revision === a.revision) === i);
    if (reports.length === 0) {
      void vscode.window.showInformationMessage(`crew: no report has been submitted${task ? ` for #${task.seq}` : ""} yet.`);
      return;
    }
    // Prefer reports for reviewed revisions: those are the deliverables.
    const reviewed = new Set((s.tasks ?? []).map((t) => t.reviewed_commit).filter(Boolean));
    const label = (a: Artifact) => {
      const t = s.tasks?.find((x) => x.id === a.task_id);
      return `${t ? `#${t.seq} ` : ""}${a.name || "report"}${a.revision ? ` @ ${shortRev(a.revision)}` : ""}`;
    };
    let chosen: Artifact | undefined = reports[0];
    if (reports.length > 1) {
      reports = [...reports.filter((a) => reviewed.has(a.revision)), ...reports.filter((a) => !reviewed.has(a.revision))];
      const pick = await vscode.window.showQuickPick(
        reports.map((a) => ({ label: label(a), description: reviewed.has(a.revision) ? "approved by review" : "earlier revision", a })),
        { placeHolder: "Choose a report" },
      );
      chosen = pick?.a;
    }
    if (chosen) {
      await openMarkdown(docUri(run, "artifact", chosen.id));
    }
  });

  reg("crew.openInTerminal", async (n?: Node) => {
    const run = await pickRun(n);
    if (!run) {
      return;
    }
    const r = state.summary(run)?.run;
    terminal(`crew ${run}`, ["attach", run], r?.repo_path);
  });

  reg("crew.approve", async (n?: Node) => {
    if (n?.kind !== "approval") {
      return;
    }
    const s = await snapshot(n.run);
    const a = s.approvals?.find((x) => x.id === n.approval);
    if (!a || a.status !== "pending") {
      void vscode.window.showInformationMessage("crew: this approval is no longer pending.");
      return;
    }
    const detail = [
      a.target ? `Target: ${a.target}` : "",
      a.revision ? `Revision: ${shortRev(a.revision)}` : "",
      a.args !== undefined && a.args !== null ? `Arguments:\n${JSON.stringify(a.args, null, 2).slice(0, 1500)}` : "",
      `Requested by ${a.requester}.`,
    ]
      .filter(Boolean)
      .join("\n");
    const extra = a.kind === "plan" ? "Show Plan" : undefined;
    const pick = await vscode.window.showWarningMessage(`Approve: ${approvalLabel(a)}?`, { modal: true, detail }, "Approve", ...(extra ? [extra] : []));
    if (pick === extra) {
      await openMarkdown(docUri(n.run, "plan"));
      return;
    }
    if (pick !== "Approve") {
      return;
    }
    await state.client.decide(n.run, a.id, true);
    await state.afterAction(n.run);
  });

  reg("crew.reject", async (n?: Node) => {
    if (n?.kind !== "approval") {
      return;
    }
    const s = await snapshot(n.run);
    const a = s.approvals?.find((x) => x.id === n.approval);
    if (!a || a.status !== "pending") {
      void vscode.window.showInformationMessage("crew: this approval is no longer pending.");
      return;
    }
    const note = await vscode.window.showInputBox({
      title: a.kind === "ci_fix" ? "Leave the CI failure unfixed" : `Reject: ${approvalLabel(a)}`,
      prompt:
        a.kind === "plan"
          ? "What should the supervisor change? The agent sees this note."
          : a.kind === "ci_fix"
            ? "The run finishes with CI failing. Add a note for the record (optional)."
            : "Why? The agent sees this note.",
      ignoreFocusOut: true,
    });
    if (note === undefined) {
      return;
    }
    await state.client.decide(n.run, a.id, false, note);
    await state.afterAction(n.run);
  });

  reg("crew.reply", async (n?: Node) => {
    if (n?.kind !== "question") {
      return;
    }
    const s = await snapshot(n.run);
    const q = s.questions?.find((x) => x.id === n.question);
    if (!q || q.status !== "open") {
      void vscode.window.showInformationMessage("crew: this question has already been answered.");
      return;
    }
    const text = await vscode.window.showInputBox({
      title: `Reply to ${q.asker}`,
      prompt: firstLine(q.text, 300),
      ignoreFocusOut: true,
      validateInput: (v) => (v.trim() ? undefined : "Write an answer"),
    });
    if (!text) {
      return;
    }
    await state.client.reply(n.run, q.id, text);
    await state.afterAction(n.run);
  });

  // Messages are written in the run dashboard's composer, where @mentions
  // address agents and @path attaches files.
  reg("crew.message", async (n?: Node) => {
    const run = await pickRun(n, (r) => !isTerminal(r.status));
    if (!run) {
      return;
    }
    const s = await snapshot(run);
    const task = taskOf(s, n);
    const agent = n?.kind === "agent" ? s.agents?.find((a) => a.id === n.agent)?.name : task ? s.agents?.find((a) => a.id === task.owner_agent_id)?.name : undefined;
    runPanels.compose(run, { agent, task: task?.id });
  });

  reg("crew.addTask", async (n?: Node) => {
    const run = await pickRun(n, (r) => !isTerminal(r.status));
    if (!run) {
      return;
    }
    const text = await vscode.window.showInputBox({
      title: "Add a task",
      prompt: "Describe the task. Attach files with @path (relative to the repository)",
      ignoreFocusOut: true,
      validateInput: (v) => (v.trim() ? undefined : "Describe the task"),
    });
    if (!text) {
      return;
    }
    await state.client.createTask(run, text);
    await state.afterAction(run);
  });

  for (const action of ["pause", "resume", "cancel"] as const) {
    reg(`crew.${action}`, async (n?: Node) => {
      const run = await pickRun(n, (r) => !isTerminal(r.status));
      if (!run) {
        return;
      }
      if (action === "cancel") {
        const ok = await vscode.window.showWarningMessage(
          `Cancel run ${run}?`,
          { modal: true, detail: "Agents stop and the run ends as cancelled. Its branch and commits stay." },
          "Cancel Run",
        );
        if (ok !== "Cancel Run") {
          return;
        }
      }
      await state.client.control(run, action);
      await state.afterAction(run);
    });
  }

  reg("crew.deleteRun", async (n?: Node) => {
    const run = await pickRun(n, (r) => isTerminal(r.status));
    if (!run) {
      return;
    }
    const ok = await vscode.window.showWarningMessage(
      `Delete run ${run}?`,
      {
        modal: true,
        detail:
          "Its worktree, checkouts, logs and records are deleted. Reviewed reports and answers are kept in .crew/reports. Its branch is kept if it has commits that are not merged or pushed.",
      },
      "Delete Run",
    );
    if (ok !== "Delete Run") {
      return;
    }
    const res = await state.client.deleteRun(run);
    await state.forget(run);
    const notes = [...(res.reports ?? []).map((p) => `kept ${p}`), ...(res.kept_branch ? [`kept branch: ${res.kept_branch}`] : [])];
    void vscode.window.showInformationMessage(`crew: deleted ${run}${notes.length ? ` (${notes.join("; ")})` : ""}.`);
  });

  reg("crew.retry", async (n?: Node) => {
    if (n?.kind !== "task") {
      return;
    }
    await state.client.retry(n.run, n.task);
    await state.afterAction(n.run);
  });

  reg("crew.reassign", async (n?: Node) => {
    if (n?.kind !== "task") {
      return;
    }
    const s = await snapshot(n.run);
    const t = s.tasks?.find((x) => x.id === n.task);
    const to = await pickAgent(s, `Reassign #${t?.seq ?? ""} to…`);
    if (!to) {
      return;
    }
    await state.client.reassign(n.run, n.task, to);
    await state.afterAction(n.run);
  });

  reg("crew.extend", async (n?: Node) => {
    const run = await pickRun(n, (r) => !isTerminal(r.status));
    if (!run) {
      return;
    }
    const items = extendChoices((await snapshot(run)).limits);
    if (!items.length) {
      void vscode.window.showInformationMessage("This run has no limits left to extend.");
      return;
    }
    const pick = await vscode.window.showQuickPick(items, { placeHolder: "Extend the run's limits, or switch them off (a run blocked by a limit resumes)" });
    if (!pick) {
      return;
    }
    await state.client.extend(run, pick.t, pick.m, pick.r, pick.c);
    await state.afterAction(run);
  });

  reg("crew.apply", async (n?: Node) => {
    const run = await pickRun(n, (r) => isTerminal(r.status));
    if (!run) {
      return;
    }
    try {
      const st = await state.client.apply(run);
      void vscode.window.showInformationMessage(`crew: applied ${shortRev(st.commit)} to ${st.branch ? `${st.branch} in ` : ""}${st.repo}.`);
    } finally {
      await state.afterAction(run);
    }
  });

  reg("crew.copyId", async (n?: Node) => {
    const id = n?.kind === "task" ? n.task : n?.run;
    if (id) {
      await vscode.env.clipboard.writeText(id);
    }
  });

  reg("crew.listTools", async (repo?: string, server?: string, file?: string) => {
    if (!repo || !server) {
      return;
    }
    output.show(true);
    log(`crew mcp ${server}`);
    const args = ["mcp", ...(file ? ["--team", file] : []), server];
    const res = await vscode.window.withProgress({ location: vscode.ProgressLocation.Notification, title: `crew: connecting to ${server}…` }, () => runCrew(args, repo));
    output.appendLine(res.out);
    if (res.code === 0) {
      void vscode.window.showInformationMessage(`crew: connected to ${server}. Its tools and their policy (run, ask or hidden) are in the crew output.`);
    } else {
      void vscode.window.showWarningMessage(`crew: could not list ${server}'s tools; see the crew output.`);
    }
  });

  reg("crew.checkForUpdates", () => updates.check(true));

  reg("crew.doctor", async () => {
    const folder = folderFor();
    output.show(true);
    log("crew doctor");
    const res = await vscode.window.withProgress({ location: vscode.ProgressLocation.Notification, title: "crew: checking setup…" }, () =>
      runCrew(["doctor"], folder?.uri.fsPath),
    );
    output.appendLine(res.out);
    if (res.code === 0) {
      void vscode.window.showInformationMessage("crew doctor: setup looks good. Details are in the crew output.");
    } else {
      void vscode.window.showWarningMessage("crew doctor found problems; see the crew output.");
    }
  });

  reg("crew.plugins", async () => {
    const folder = folderFor();
    output.show(true);
    log("crew plugins list");
    const res = await runCrew(["plugins", "list"], folder?.uri.fsPath);
    output.appendLine(res.out);
    if (res.code !== 0) {
      void vscode.window.showWarningMessage("crew plugins list failed; see the crew output.");
    }
  });

  reg("crew.buildTeam", async () => {
    const folder = folderFor();
    if (!folder) {
      throw new Error("open a folder first");
    }
    builderPanels.show(folder.uri.fsPath);
  });

  reg("crew.init", async () => {
    const folder = folderFor();
    if (!folder) {
      throw new Error("open a folder first");
    }
    const file = vscode.Uri.file(path.join(folder.uri.fsPath, "team.yaml"));
    try {
      await vscode.workspace.fs.stat(file);
      await vscode.window.showTextDocument(file);
      void vscode.window.showInformationMessage("crew: this folder already has a team.yaml.");
      return;
    } catch {
      /* create it */
    }
    const preset = await vscode.window.showQuickPick(
      [
        { label: "Build a team", kind: vscode.QuickPickItemKind.Separator },
        ...BUILDER_PRESETS.map((p) => ({ label: p.title, description: p.about, preset: p.id, build: true })),
        { label: "Ready-made teams", kind: vscode.QuickPickItemKind.Separator },
        { label: "claude", description: "Claude Code supervisor, worker and reviewer" },
        { label: "supervised", description: "Claude supervisor, two large workers, a small worker and a reviewer" },
        { label: "antigravity", description: "Google Antigravity CLI agents" },
        { label: "mixed", description: "agents on different backends" },
        { label: "grok-ollama", description: "Grok and a local Ollama model" },
        { label: "local", description: "local models only" },
        { label: "company", description: "recurring marketing and engineering jobs, questions answered by an operations agent" },
        { label: "proxmox", description: "daily health and weekly backup reports on a Proxmox VE cluster, read-only" },
        { label: "mock", description: "scripted agents, no model calls (try crew out)" },
      ],
      { placeHolder: "Build a team from a preset, or start from a ready-made team.yaml", matchOnDescription: true },
    );
    if (!preset) {
      return;
    }
    if ("build" in preset) {
      builderPanels.show(folder.uri.fsPath, preset.preset);
      return;
    }
    const res = await runCrew(["init", "--preset", preset.label, "--file", file.fsPath], folder.uri.fsPath);
    log(res.out);
    if (res.code !== 0) {
      throw new Error(res.out || `crew init failed (exit ${res.code})`);
    }
    await vscode.window.showTextDocument(file);
    await state.refreshRuns();
  });

  // ---- lifecycle ------------------------------------------------------------

  ctx.subscriptions.push(
    vscode.workspace.onDidChangeConfiguration((e) => {
      if (e.affectsConfiguration("crew.path") || e.affectsConfiguration("crew.home")) {
        void vscode.window.showInformationMessage("crew: reload the window to use the new crew path or home.", "Reload").then((p) => {
          if (p) {
            void vscode.commands.executeCommand("workbench.action.reloadWindow");
          }
        });
      } else if (e.affectsConfiguration("crew.allRepositories")) {
        void state.refreshRuns();
      }
    }),
    vscode.workspace.onDidChangeWorkspaceFolders(() => void state.refreshRuns()),
    vscode.window.onDidChangeWindowState((w) => {
      if (w.focused) {
        void state.refreshRuns();
      }
    }),
  );

  // New runs started from a terminal show up without a manual refresh.
  const poll = setInterval(() => {
    if (runsView.visible || inboxView.visible) {
      void state.refreshRuns();
    }
  }, 15_000);
  ctx.subscriptions.push({ dispose: () => clearInterval(poll) });

  void (async () => {
    try {
      const v = await state.client.version();
      log(`crew ${v.version} (api ${v.api}), state in ${v.home}`);
      if (v.api !== API_VERSION) {
        void vscode.window.showWarningMessage(`crew: this extension speaks api ${API_VERSION} but crew ${v.version} serves api ${v.api}. Update crew or the extension.`);
      }
    } catch (err) {
      log(`crew api unavailable: ${(err as Error).message}`);
    }
    await state.refreshRuns();
  })();
  updates.start();
}

export function deactivate(): void {
  /* subscriptions dispose the client */
}
