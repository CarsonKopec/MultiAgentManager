// Webview panels: the run dashboard, the team settings editor and the Build a
// team page. The markup comes from html.ts; these classes wire it to crew api
// and VS Code commands.

import { execFile } from "node:child_process";
import { randomBytes } from "node:crypto";
import * as path from "node:path";
import * as vscode from "vscode";
import { KEY_NAME, envSetNames, type KeyList } from "./envkeys";
import { COMPOSER, SAVE_BAR, builderPage, composerData, envSection, esc, modelCatalogHtml, runPage, teamPage } from "./html";
import { AGENT_KINDS, BuildSpec, BuilderInfo, MCPServer, MCP_SERVER_NAME, SERVER_KINDS, ServerTemplate, TeamChange, TeamInfo, agentChanges, agentKind, agentNameProblem, globalSkipList, firstLine, isTerminal, matchFiles, newAgentName, sessionLead, proxmoxAddress, proxmoxUserProblem, serverChanges, serverEnvRefs, serverSetupNote, serverTemplate, taskTitle, tlsFingerprint } from "./model";
import { CrewState } from "./state";
import type { Node } from "./tree";

function shell(webview: vscode.Webview, ext: vscode.Uri, script: string | string[], title: string, extra = ""): string {
  const css = webview.asWebviewUri(vscode.Uri.joinPath(ext, "media", "crew.css"));
  const nonce = randomBytes(16).toString("base64");
  const scripts = (Array.isArray(script) ? script : [script]).map((s) => `<script nonce="${nonce}" src="${webview.asWebviewUri(vscode.Uri.joinPath(ext, "media", s))}"></script>`);
  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src ${webview.cspSource} 'unsafe-inline'; img-src ${webview.cspSource} data:; script-src 'nonce-${nonce}';">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="stylesheet" href="${css}">
<title>${esc(title)}</title>
</head>
<body>
<div id="banner" class="banner hidden"></div>
<main id="main"><p class="muted">Loading…</p></main>
${extra}
${scripts.join("\n")}
</body>
</html>`;
}

function panelIcon(ext: vscode.Uri): { light: vscode.Uri; dark: vscode.Uri } {
  return { light: vscode.Uri.joinPath(ext, "media", "crew-light.svg"), dark: vscode.Uri.joinPath(ext, "media", "crew-dark.svg") };
}

/** Opens a file of a run's worktree (or repository) at "path:line". */
export async function openRunFile(state: CrewState, run: string, loc: string): Promise<void> {
  const m = /^(.*?)(?::(\d+))?$/.exec(loc.trim());
  const rel = (m?.[1] ?? "").replace(/\\/g, "/");
  const line = Math.max(1, Number(m?.[2] ?? 1));
  if (!rel || path.isAbsolute(rel) || /^[a-zA-Z]:/.test(rel) || rel.split("/").includes("..")) {
    throw new Error(`not a file in the repository: ${loc}`);
  }
  const s = state.snapshots.get(run) ?? (await state.load(run));
  if (!s) {
    throw new Error(`could not load run ${run}`);
  }
  for (const root of [s.run.worktree_path, s.run.repo_path].filter(Boolean)) {
    const uri = vscode.Uri.file(path.join(root, rel));
    try {
      await vscode.workspace.fs.stat(uri);
    } catch {
      continue;
    }
    const pos = new vscode.Position(line - 1, 0);
    await vscode.window.showTextDocument(uri, { selection: new vscode.Range(pos, pos), preview: true });
    return;
  }
  throw new Error(`${rel} is not in the run's worktree or repository`);
}

/** Opens http(s) links only; check and pull request links come from GitHub. */
export async function openLink(url: string): Promise<void> {
  if (!/^https?:\/\//i.test(url)) {
    throw new Error(`not a web link: ${url}`);
  }
  await vscode.env.openExternal(vscode.Uri.parse(url, true));
}

// ---- run dashboard -------------------------------------------------------------

interface RunView {
  panel: vscode.WebviewPanel;
  timer?: NodeJS.Timeout;
  ready?: boolean;
  /** A request to open the composer, kept until the page has loaded. */
  compose?: ComposeRequest;
}

/** Opens the dashboard's composer addressed to an agent, or about a task. */
export interface ComposeRequest {
  agent?: string;
  task?: string;
}

interface RunMessage {
  cmd?: string;
  arg?: string;
  text?: string;
  to?: string[];
  task?: string;
}

/** The repository's files for @path suggestions, from git, kept briefly. */
const fileLists = new Map<string, { at: number; files: Promise<string[]> }>();

function repoFiles(repo: string): Promise<string[]> {
  const hit = fileLists.get(repo);
  if (hit && Date.now() - hit.at < 30_000) {
    return hit.files;
  }
  const files = new Promise<string[]>((resolve, reject) => {
    execFile("git", ["ls-files", "-z", "--cached", "--others", "--exclude-standard"], { cwd: repo, maxBuffer: 64 << 20, windowsHide: true }, (err, out) =>
      err ? reject(err) : resolve([...new Set(out.split("\0").filter(Boolean))]),
    );
  });
  fileLists.set(repo, { at: Date.now(), files });
  files.catch(() => fileLists.delete(repo));
  return files;
}

function names(list: string[]): string {
  return list.length <= 1 ? list.join("") : `${list.slice(0, -1).join(", ")} and ${list[list.length - 1]}`;
}

export class RunPanels implements vscode.Disposable {
  private readonly views = new Map<string, RunView>();
  private readonly subs: vscode.Disposable[] = [];
  private readonly clock: NodeJS.Timeout;

  constructor(
    private readonly ext: vscode.Uri,
    private readonly state: CrewState,
    private readonly fail: (err: unknown) => void,
  ) {
    this.subs.push(
      state.onDidChange((run) => {
        for (const id of run ? [run] : [...this.views.keys()]) {
          this.schedule(id);
        }
      }),
    );
    // In a session, what the supervisor writes streams under its typing dots.
    this.subs.push(
      state.onEvent(({ run, event }) => {
        const v = this.views.get(run);
        const s = this.state.snapshots.get(run);
        const lead = s ? sessionLead(s.run) : "";
        if (v?.ready && lead && event.type === "turn.text" && event.actor === lead) {
          void v.panel.webview.postMessage({ type: "stream", text: String(event.payload?.text ?? event.summary ?? "") });
        }
      }),
    );
    // Relative times and elapsed durations move on without events.
    this.clock = setInterval(() => {
      for (const [id, v] of this.views) {
        if (v.panel.visible) {
          this.render(id);
        }
      }
    }, 30_000);
  }

  show(run: string): void {
    const open = this.views.get(run);
    if (open) {
      open.panel.reveal(undefined, false);
      this.render(run);
      return;
    }
    const panel = vscode.window.createWebviewPanel("crew.run", this.title(run), vscode.ViewColumn.Active, {
      enableScripts: true,
      localResourceRoots: [vscode.Uri.joinPath(this.ext, "media")],
    });
    panel.iconPath = panelIcon(this.ext);
    panel.webview.html = shell(panel.webview, this.ext, ["mentions.js", "run.js"], "crew run", COMPOSER);
    const view: RunView = { panel };
    this.views.set(run, view);
    panel.webview.onDidReceiveMessage((m: RunMessage) => {
      void this.onMessage(run, m).catch(this.fail);
    });
    panel.onDidChangeViewState((e) => {
      if (e.webviewPanel.visible) {
        this.render(run);
      }
    });
    panel.onDidDispose(() => {
      clearTimeout(view.timer);
      this.views.delete(run);
    });
    if (!this.state.snapshots.has(run)) {
      void this.state.load(run);
    }
  }

  /** Shows the run and puts the cursor in its message composer. */
  compose(run: string, req: ComposeRequest = {}): void {
    const s = this.state.snapshots.get(run) ?? this.state.summary(run);
    if (s && isTerminal(s.run.status)) {
      void vscode.window.showInformationMessage(`crew: the run has ${s.run.status}; its agents no longer take messages.`);
      return;
    }
    this.show(run);
    const v = this.views.get(run);
    if (!v) {
      return;
    }
    if (v.ready) {
      this.postCompose(run, v, req);
    } else {
      v.compose = req;
    }
  }

  private postCompose(run: string, v: RunView, req: ComposeRequest): void {
    const task = req.task ? this.state.snapshots.get(run)?.tasks?.find((t) => t.id === req.task) : undefined;
    void v.panel.webview.postMessage({ type: "compose", agent: req.agent, task: task ? { id: task.id, seq: task.seq, title: firstLine(taskTitle(task), 60) } : undefined });
  }

  /** Sends a message to each recipient the composer shows. */
  private async send(run: string, m: RunMessage): Promise<void> {
    const v = this.views.get(run);
    const reply = (r: { ok: boolean; sent?: string[]; error?: string }) => void v?.panel.webview.postMessage({ type: "sendResult", ...r });
    const text = (m.text ?? "").trim();
    const known = new Set((this.state.snapshots.get(run)?.agents ?? []).map((a) => a.name));
    const to = [...new Set(m.to ?? [])];
    const stranger = to.find((n) => !known.has(n));
    if (!text || to.length === 0 || stranger) {
      reply({ ok: false, error: !text ? "Write a message first." : stranger ? `${stranger} is not an agent of this run.` : "Choose who the message is for." });
      return;
    }
    const sent: string[] = [];
    try {
      for (const name of to) {
        await this.state.client.message(run, name, text, m.task ?? "");
        sent.push(name);
      }
    } catch (err) {
      const why = (err as Error).message;
      const rest = to.filter((n) => !sent.includes(n));
      reply({ ok: false, sent, error: sent.length ? `Sent to ${names(sent)}, but not to ${names(rest)}: ${why}` : `Not sent: ${why}` });
      return;
    }
    reply({ ok: true, sent });
    await this.state.afterAction(run);
  }

  /** Suggests repository files for an @path being typed. */
  private async files(run: string, query: string): Promise<void> {
    const v = this.views.get(run);
    const s = this.state.snapshots.get(run);
    if (!v || !s) {
      return;
    }
    let files: string[] = [];
    try {
      files = matchFiles(await repoFiles(s.run.repo_path), query);
    } catch {
      // Not a git checkout: no file suggestions; @path still works.
    }
    void v.panel.webview.postMessage({ type: "files", query, files });
  }

  private title(run: string): string {
    const s = this.state.snapshots.get(run) ?? this.state.summary(run);
    return `crew: ${s ? firstLine(s.run.goal, 40) : run}`;
  }

  private schedule(run: string): void {
    const v = this.views.get(run);
    if (!v || v.timer) {
      return;
    }
    v.timer = setTimeout(() => {
      v.timer = undefined;
      this.render(run);
    }, 200);
  }

  private render(run: string): void {
    const v = this.views.get(run);
    const s = this.state.snapshots.get(run);
    if (!v || !s) {
      return;
    }
    v.panel.title = this.title(run);
    void v.panel.webview.postMessage({ type: "render", html: runPage(s, { live: this.state.live.has(run), interrupted: this.state.summary(run)?.interrupted }), composer: composerData(s) });
  }

  private async onMessage(run: string, m: RunMessage): Promise<void> {
    const arg = m.arg ?? "";
    const runNode: Node = { kind: "run", run };
    const exec = (cmd: string, node: Node = runNode) => vscode.commands.executeCommand(cmd, node);
    switch (m.cmd) {
      case "ready": {
        this.render(run);
        const v = this.views.get(run);
        if (v) {
          v.ready = true;
          if (v.compose) {
            this.postCompose(run, v, v.compose);
            v.compose = undefined;
          }
        }
        return;
      }
      case "send":
        await this.send(run, m);
        return;
      case "files":
        await this.files(run, arg);
        return;
      case "approve":
        await exec("crew.approve", { kind: "approval", run, approval: arg });
        return;
      case "reject":
        await exec("crew.reject", { kind: "approval", run, approval: arg });
        return;
      case "approval":
        await exec("crew.showApproval", { kind: "approval", run, approval: arg });
        return;
      case "reply":
        await exec("crew.reply", { kind: "question", run, question: arg });
        return;
      case "timeline":
        await exec("crew.showTimeline", { kind: "task", run, task: arg });
        return;
      case "diff":
        await exec("crew.showDiff", arg ? { kind: "task", run, task: arg } : runNode);
        return;
      case "messageAgent": {
        // The page handles this while the run takes messages.
        const a = this.state.snapshots.get(run)?.agents?.find((x) => x.id === arg);
        this.compose(run, { agent: a?.name });
        return;
      }
      case "openUrl":
        await openLink(arg);
        return;
      case "openFile":
        await openRunFile(this.state, run, arg);
        return;
      case "message":
        this.compose(run);
        return;
      case "copy":
        await vscode.env.clipboard.writeText(arg);
        vscode.window.setStatusBarMessage(`crew: copied ${arg}`, 2500);
        return;
      case "settings": {
        const s = this.state.snapshots.get(run);
        await vscode.commands.executeCommand("crew.editTeam", s?.run.repo_path);
        return;
      }
      case "publish": {
        const res = await vscode.window.withProgress({ location: vscode.ProgressLocation.Notification, title: "crew: publishing the session's work…" }, () =>
          this.state.client.publish(run),
        );
        void vscode.window.showInformationMessage(`crew: ${res.message}`);
        await this.state.afterAction(run);
        return;
      }
      case "endSession": {
        const ok = await vscode.window.showWarningMessage(
          "End this session?",
          { modal: true, detail: "The supervisor stops taking requests. The session's branch and reviewed work stay, and so does its pull request if it has one." },
          "End Session",
        );
        if (ok !== "End Session") {
          return;
        }
        await this.state.client.endSession(run);
        vscode.window.setStatusBarMessage("crew: session ended", 3000);
        await this.state.afterAction(run);
        return;
      }
    }
    const simple: Record<string, string> = {
      plan: "crew.showPlan",
      report: "crew.showReport",
      terminal: "crew.openInTerminal",
      pause: "crew.pause",
      resume: "crew.resume",
      cancel: "crew.cancel",
      extend: "crew.extend",
      apply: "crew.apply",
      ciLog: "crew.showCILog",
    };
    if (m.cmd && simple[m.cmd]) {
      await exec(simple[m.cmd]);
    }
  }

  dispose(): void {
    clearInterval(this.clock);
    for (const s of this.subs) {
      s.dispose();
    }
    for (const v of [...this.views.values()]) {
      v.panel.dispose();
    }
  }
}

// ---- team settings ---------------------------------------------------------------

class TeamPanel {
  info?: TeamInfo;
  /** A section to show once the page has loaded. */
  pendingJump?: string;
  private saving = false;
  private watcher?: vscode.FileSystemWatcher;
  private diskTimer?: NodeJS.Timeout;
  /** Whether the page has asked crew for fresh model lists yet. */
  private modelsAsked = false;

  constructor(
    readonly panel: vscode.WebviewPanel,
    private readonly repo: string,
    private readonly file: string,
    private readonly state: CrewState,
    private readonly log: (line: string) => void,
  ) {
    panel.webview.onDidReceiveMessage((m: TeamMessage) => {
      void this.onMessage(m).catch((err) => void vscode.window.showErrorMessage(`crew: ${(err as Error).message}`));
    });
    this.watch();
    panel.onDidDispose(() => {
      clearTimeout(this.diskTimer);
      this.watcher?.dispose();
    });
  }

  private watch(): void {
    this.watcher = vscode.workspace.createFileSystemWatcher(new vscode.RelativePattern(vscode.Uri.file(path.dirname(this.file)), path.basename(this.file)));
    const changed = () => {
      clearTimeout(this.diskTimer);
      this.diskTimer = setTimeout(() => void this.checkDisk(), 300);
    };
    this.watcher.onDidChange(changed);
    this.watcher.onDidCreate(changed);
    this.watcher.onDidDelete(changed);
  }

  private async checkDisk(): Promise<void> {
    if (this.saving) {
      return;
    }
    try {
      const fresh = await this.state.client.team(this.repo, this.file);
      if (fresh.hash !== this.info?.hash || fresh.exists !== this.info?.exists) {
        void this.panel.webview.postMessage({ type: "changed" });
      }
    } catch (err) {
      this.log(`team: ${(err as Error).message}`);
    }
  }

  async load(keepBanner = false): Promise<void> {
    try {
      this.info = await this.state.client.team(this.repo, this.file);
      this.post(keepBanner);
      if (!this.modelsAsked) {
        this.modelsAsked = true;
        void this.loadModels(false);
      }
    } catch (err) {
      void this.panel.webview.postMessage({ type: "error", text: (err as Error).message });
    }
  }

  /**
   * Asks each backend for its models (the page opens with the lists crew
   * already had) and gives the page the new lists; values stay as they are.
   */
  private async loadModels(refresh: boolean): Promise<void> {
    try {
      const models = await this.state.client.models(this.repo, this.info?.path ?? this.file, refresh);
      if (this.info) {
        this.info.choices.models = models;
        void this.panel.webview.postMessage({ type: "models", html: modelCatalogHtml(models, this.info.choices.backends) });
      }
    } catch (err) {
      this.log(`team: listing models: ${(err as Error).message}`);
    }
  }

  private post(keepBanner = false): void {
    const info = this.info;
    if (!info) {
      return;
    }
    this.panel.title = `crew: team · ${path.basename(path.dirname(info.path))}`;
    void this.panel.webview.postMessage({ type: "render", html: teamPage(info), hash: info.hash ?? "", choices: info.choices, keepBanner });
  }

  /** Scrolls the page to a section, such as "limits". */
  jump(section: string): void {
    void this.panel.webview.postMessage({ type: "jump", section });
  }

  /** Writes changes; the page shows the result or why it was refused. */
  /**
   * Opens the MCP servers for every project (crew's global.yaml) in an
   * editor, starting the file when there is none. The crew app has a page
   * for them.
   */
  private async openGlobal(): Promise<void> {
    const p = this.info?.global?.path;
    if (!p) {
      return;
    }
    const uri = vscode.Uri.file(p);
    if (!this.info?.global?.exists) {
      const start = [
        "# MCP servers every project's team can use, as in a team file's mcp_servers.",
        "# A team's own server of the same name replaces one of these, and a team",
        "# leaves some or all out with skip_global_mcp_servers: [name] (or [*]).",
        "#",
        "# mcp_servers:",
        "#   proxmox:",
        "#     command: crew",
        "#     args: [proxmox, mcp]",
        "#     env: {PROXMOX_HOST: pve.lan}",
        "",
      ].join("\n");
      await vscode.workspace.fs.createDirectory(vscode.Uri.file(path.dirname(p)));
      await vscode.workspace.fs.writeFile(uri, Buffer.from(start, "utf8"));
    }
    await vscode.window.showTextDocument(uri);
  }

  private async save(changes: TeamChange[], hash: string, done: string): Promise<boolean> {
    this.saving = true;
    try {
      this.info = await this.state.client.setTeam(this.repo, changes, hash, this.file);
      this.log(`team: saved ${changes.length} change(s) to ${this.info.path}`);
      this.post();
      void this.panel.webview.postMessage({ type: "saved", text: done });
      return true;
    } catch (err) {
      const text = (err as Error).message;
      this.log(`team: ${text}`);
      void this.panel.webview.postMessage({ type: "error", text: `Not saved: ${text}`, reload: /changed on disk/.test(text) });
      return false;
    } finally {
      // Let the file watcher's event for our own write pass first.
      setTimeout(() => (this.saving = false), 800);
    }
  }

  private listTools(name: string): Thenable<unknown> {
    return vscode.commands.executeCommand("crew.listTools", this.repo, name, this.info?.path ?? this.file);
  }

  private async onMessage(m: TeamMessage): Promise<void> {
    switch (m.cmd) {
      case "ready":
        if (this.info) {
          this.post();
        } else {
          await this.load();
        }
        if (this.pendingJump) {
          this.jump(this.pendingJump);
          this.pendingJump = undefined;
        }
        return;
      case "reload":
        await this.load();
        return;
      case "refreshModels":
        await this.loadModels(true);
        return;
      case "save":
        if (m.changes?.length) {
          await this.save(m.changes, m.hash ?? "", `Saved ${m.changes.length} change${m.changes.length === 1 ? "" : "s"}`);
        }
        return;
      case "addServer": {
        const kind =
          m.arg ||
          (
            await vscode.window.showQuickPick(
              SERVER_KINDS.map((k) => ({ label: k.label, detail: k.description, value: k.value })),
              { title: "Add server", placeHolder: "What should agents reach?" },
            )
          )?.value;
        if (!kind) {
          return;
        }
        const added = await askServer(kind, Object.keys(this.info?.team?.mcp_servers ?? {}));
        if (!added) {
          return;
        }
        const ok = await this.save([...(m.changes ?? []), ...serverChanges(added.name, added.server)], m.hash ?? "", `Added ${added.name}`);
        if (ok) {
          await announceServer(added.name, added.server, this.info?.env, () => this.listTools(added.name), () => this.jump("env"));
        }
        return;
      }
      case "addAgent": {
        // The page's Add agent asks for the role here; an arg names it.
        const kind =
          m.arg ||
          (
            await vscode.window.showQuickPick(
              AGENT_KINDS.map((k) => ({ label: k.label, detail: k.description, value: k.value })),
              { title: "Add agent", placeHolder: "The new agent's role" },
            )
          )?.value;
        if (!kind) {
          return;
        }
        const { role, size } = agentKind(kind);
        const label = AGENT_KINDS.find((k) => k.value === kind)?.label.toLowerCase() ?? role;
        const taken = Object.keys(this.info?.team?.agents ?? {});
        const name = (
          await vscode.window.showInputBox({
            title: `Add a ${label}`,
            prompt: "Its name in the team file. It starts with a teammate's backend and model; change them, and its other settings, on its card.",
            value: newAgentName(role, size, taken),
            ignoreFocusOut: true,
            validateInput: (v) => agentNameProblem(v.trim(), taken) || undefined,
          })
        )?.trim();
        if (name) {
          await this.save([...(m.changes ?? []), ...agentChanges(name, role, size, this.info?.team)], m.hash ?? "", `Added ${name}`);
        }
        return;
      }
      case "listTools":
        if (m.arg) {
          await this.listTools(m.arg);
        }
        return;
      case "globalTools":
        await this.openGlobal();
        return;
      case "skipGlobal":
      case "useGlobal": {
        const name = m.arg ?? "";
        const skip = m.cmd === "skipGlobal";
        const list = globalSkipList(this.info?.team?.skip_global_mcp_servers, Object.keys(this.info?.global?.servers ?? {}), name, skip);
        await this.save([...(m.changes ?? []), { path: ["skip_global_mcp_servers"], value: list }], m.hash ?? "", skip ? `${name} is skipped in this project` : `This project uses ${name} again`);
        return;
      }
      case "open":
        if (this.info) {
          await vscode.window.showTextDocument(vscode.Uri.file(this.info.path));
        }
        return;
      case "init":
        await vscode.commands.executeCommand("crew.init");
        await this.load();
        return;
      case "extendHelp":
        await vscode.commands.executeCommand("crew.extend");
        return;
      case "setEnv":
        await this.setEnv(m.arg ?? "");
        return;
      case "newEnv": {
        const name = await vscode.window.showInputBox({
          title: "New variable",
          prompt: "The name the team file references as ${NAME}, for example JENKINS_API_TOKEN. You paste its value next.",
          placeHolder: "JENKINS_API_TOKEN",
          ignoreFocusOut: true,
          validateInput: (v) => (KEY_NAME.test(v.trim()) ? undefined : "Use letters, digits and _, starting with a letter or _"),
        });
        if (name) {
          await this.setEnv(name.trim());
        }
        return;
      }
      case "removeEnv":
        await this.removeEnv(m.arg ?? "");
        return;
      case "refToEnv":
        await this.refToEnv(m.value ?? "", m.suggest ?? "", m.path ?? "");
        return;
    }
  }

  private keychain(): string {
    return this.info?.env?.keychain || "the system keychain";
  }

  /**
   * Keeps a variable's value in crew's keychain: the one given (a secret
   * pasted into a field), or one asked for in a password box. The page only
   * ever sees names.
   */
  private async setEnv(name: string, given?: string): Promise<boolean> {
    if (!name) {
      return false;
    }
    const value =
      given ??
      (await vscode.window.showInputBox({
        title: `Set ${name}`,
        prompt: `Paste the key or token. crew keeps it in ${this.keychain()}, never in the team file, and never shows it again.`,
        password: true,
        ignoreFocusOut: true,
        validateInput: (v) => (v.trim() ? undefined : "Paste the value first"),
      }));
    if (value === undefined) {
      return false;
    }
    const res = await this.state.client.request<{ warning?: string }>("set_key", { name, value });
    this.log(`team: saved the value of ${name} in ${this.keychain()}`);
    await this.refreshEnv();
    if (res.warning) {
      void vscode.window.showWarningMessage(`crew: ${res.warning}`);
    } else {
      void vscode.window.showInformationMessage(`crew: saved ${name}. Runs started from now on get it.`);
    }
    return true;
  }

  private async removeEnv(name: string): Promise<void> {
    const k = this.info?.env?.keys?.find((x) => x.name === name);
    const pick = await vscode.window.showWarningMessage(
      `Remove the saved ${name}?`,
      { modal: true, detail: `crew deletes its value from ${this.keychain()}. ${k?.env ? "Runs started afterwards use the value in VS Code's environment again." : "Runs started afterwards no longer get it."} Running runs keep the value they started with.` },
      "Remove",
    );
    if (pick !== "Remove") {
      return;
    }
    await this.state.client.request("delete_key", { name });
    this.log(`team: removed the saved ${name}`);
    await this.refreshEnv();
  }

  /** A secret pasted where a ${NAME} reference belongs: keep it in crew and reference it. */
  private async refToEnv(value: string, suggest: string, fieldPath: string): Promise<void> {
    if (!value.trim()) {
      return;
    }
    const name = await vscode.window.showInputBox({
      title: "Save it as a variable",
      prompt: `crew keeps the value you pasted in ${this.keychain()} under this name, and the field references it as \${NAME}.`,
      value: suggest,
      placeHolder: "JENKINS_API_TOKEN",
      ignoreFocusOut: true,
      validateInput: (v) => (KEY_NAME.test(v.trim()) ? undefined : "Use letters, digits and _, starting with a letter or _"),
    });
    if (!name) {
      return;
    }
    const n = name.trim();
    if (await this.setEnv(n, value)) {
      void this.panel.webview.postMessage({ type: "useRef", path: fieldPath, ref: `\${${n}}` });
    }
  }

  /** Redraws the Environment section alone, so unsaved edits on the page stay. */
  private async refreshEnv(): Promise<void> {
    const env = await this.state.client.request<KeyList>("keys", { repo: this.repo, team: this.info?.path || this.file });
    if (this.info) {
      this.info.env = env;
    }
    void this.panel.webview.postMessage({ type: "env", html: envSection(env), set: envSetNames(env) });
  }
}

/** What the team page sends: a command, and its unsaved edits or the field a secret was pasted in. */
interface TeamMessage {
  cmd?: string;
  arg?: string;
  changes?: TeamChange[];
  hash?: string;
  /** refToEnv: the pasted secret, a suggested variable name and the field's path (JSON). */
  value?: string;
  suggest?: string;
  path?: string;
}

/** Asks for a new MCP server: its kind, name and endpoint or command. */
async function askServer(kind: string, taken: string[]): Promise<{ name: string; server: MCPServer } | undefined> {
  let tpl: ServerTemplate;
  let suggested = "";
  if (kind === "jenkins") {
    tpl = "jenkins";
    suggested = "jenkins";
  } else if (kind === "proxmox") {
    tpl = "proxmox";
    suggested = "proxmox";
  } else if (kind === "github") {
    const pick = await vscode.window.showQuickPick(
      [
        { label: "GitHub's hosted server", description: "api.githubcopilot.com, nothing to install", tpl: "github-hosted" as const },
        { label: "github-mcp-server on this machine", description: "a stdio server on PATH", tpl: "github-local" as const },
        { label: "github-mcp-server in Docker", description: "ghcr.io/github/github-mcp-server", tpl: "github-docker" as const },
      ],
      { title: "Add GitHub", placeHolder: "How should crew reach GitHub's MCP server?" },
    );
    if (!pick) {
      return undefined;
    }
    tpl = pick.tpl;
    suggested = "github";
  } else {
    const pick = await vscode.window.showQuickPick(
      [
        { label: "HTTP endpoint", description: "a streamable HTTP MCP server (url)", tpl: "http" as const },
        { label: "Command", description: "a program that serves MCP on stdio", tpl: "stdio" as const },
      ],
      { title: "Add an MCP server", placeHolder: "How does crew reach the server?" },
    );
    if (!pick) {
      return undefined;
    }
    tpl = pick.tpl;
  }
  const free = (n: string) => !taken.includes(n);
  let value = suggested && free(suggested) ? suggested : "";
  if (!value && suggested) {
    for (let i = 2; i < 10 && !value; i++) {
      value = free(`${suggested}-${i}`) ? `${suggested}-${i}` : "";
    }
  }
  const name = await vscode.window.showInputBox({
    title: "Server name",
    prompt: "Agents see its tools as <name>__<tool>.",
    value,
    ignoreFocusOut: true,
    validateInput: (v) =>
      !MCP_SERVER_NAME.test(v) || v === "crew"
        ? "1-16 lowercase letters, digits or hyphens, starting with a letter (not crew)"
        : !free(v)
          ? `The team already has a server named ${v}`
          : undefined,
  });
  if (!name) {
    return undefined;
  }
  let target = "";
  if (tpl === "jenkins" || tpl === "http") {
    const url = await vscode.window.showInputBox({
      title: tpl === "jenkins" ? "Jenkins MCP endpoint" : "Server URL",
      prompt: tpl === "jenkins" ? "The endpoint of the Jenkins MCP Server plugin, usually <your Jenkins URL>/mcp-server/mcp. Credentials are not part of the URL." : "The server's streamable HTTP endpoint. Credentials are not part of the URL.",
      placeHolder: "https://jenkins.example.com/mcp-server/mcp",
      ignoreFocusOut: true,
      validateInput: (v) => {
        try {
          const u = new URL(v);
          if (u.protocol !== "http:" && u.protocol !== "https:") {
            return "Use an http or https URL";
          }
          return u.username || u.password ? "Leave credentials out of the URL; crew sends them from environment variables" : undefined;
        } catch {
          return "Enter a URL, such as https://jenkins.example.com/mcp-server/mcp";
        }
      },
    });
    if (!url) {
      return undefined;
    }
    target = url.trim();
  } else if (tpl === "stdio") {
    const cmd = await vscode.window.showInputBox({
      title: "Server command",
      prompt: "The command line that starts the server. Reference secrets as ${NAME}, never their values.",
      placeHolder: "my-mcp-server --stdio",
      ignoreFocusOut: true,
      validateInput: (v) => (v.trim() ? undefined : "Enter a command"),
    });
    if (!cmd) {
      return undefined;
    }
    target = cmd.trim();
  } else if (tpl === "proxmox") {
    return askProxmox(name);
  }
  return { name, server: serverTemplate(tpl, target) };
}

/** Asks for the Proxmox node, the token's user and the node's certificate fingerprint. */
async function askProxmox(name: string): Promise<{ name: string; server: MCPServer } | undefined> {
  const host = await vscode.window.showInputBox({
    title: "Proxmox VE host",
    prompt: "The node agents reach the Proxmox API on, as in the web UI's address (port 8006 unless you add another). crew runs commands in its containers through this node too.",
    placeHolder: "pve.lan or 192.168.1.10:8006",
    ignoreFocusOut: true,
    validateInput: (v) => {
      const a = proxmoxAddress(v);
      return typeof a === "string" ? a : undefined;
    },
  });
  if (!host) {
    return undefined;
  }
  const user = await vscode.window.showInputBox({
    title: "Proxmox user",
    prompt: "The user the API token belongs to (Datacenter > Permissions > API Tokens). Its token name and secret go under Environment as PROXMOX_TOKEN_NAME and PROXMOX_API_TOKEN.",
    value: "crew@pve",
    ignoreFocusOut: true,
    validateInput: (v) => proxmoxUserProblem(v) || undefined,
  });
  if (!user) {
    return undefined;
  }
  const fp = await vscode.window.showInputBox({
    title: "Node certificate fingerprint (SHA-256)",
    prompt: "From the node's System > Certificates, or pvenode cert info on the node. The server sends the token only to a node with this certificate. Leave empty to set PROXMOX_TLS_FINGERPRINT under Environment later.",
    placeHolder: "AB:CD:…",
    ignoreFocusOut: true,
    validateInput: (v) => (!v.trim() || tlsFingerprint(v) ? undefined : "Paste the SHA-256 fingerprint: 32 pairs of hex digits, such as AB:CD:…"),
  });
  if (fp === undefined) {
    return undefined;
  }
  const pick = await vscode.window.showQuickPick(
    [
      { label: "Run without asking", description: "crew's runner reaches only unprivileged containers in crew's pool", ask: false },
      { label: "Ask before each command", description: "every command waits for your approval", ask: true },
    ],
    { title: "Commands in containers", placeHolder: "Should agents' commands in containers wait for your approval?", ignoreFocusOut: true },
  );
  if (!pick) {
    return undefined;
  }
  return { name, server: serverTemplate("proxmox", host, { user, fingerprint: fp, ask: pick.ask }) };
}

/** Says which environment variables a new server needs, by name only, and offers to set the missing ones. */
async function announceServer(name: string, server: MCPServer, env: KeyList | null | undefined, listTools: () => Thenable<unknown>, showEnv: () => void): Promise<void> {
  const refs = serverEnvRefs(server);
  // Saved in crew's keychain or set in the environment crew api runs in.
  const set = new Set(envSetNames(env));
  const missing = refs.filter((r) => !set.has(r.toUpperCase()) && !process.env[r]);
  const one = missing.length === 1;
  const needs = refs.length ? ` It reads ${refs.join(" and ")}.` : "";
  const unset = missing.length ? ` ${missing.join(" and ")} ${one ? "has" : "have"} no value yet: set ${one ? "it" : "them"} under Environment, and runs started afterwards get ${one ? "it" : "them"}.` : "";
  const setup = serverSetupNote(server);
  const pick = await vscode.window.showInformationMessage(`crew: added the ${name} server.${needs}${unset}${setup ? ` ${setup}.` : ""}`, ...(missing.length ? ["Set Values"] : []), "List Tools");
  if (pick === "List Tools") {
    await listTools();
  } else if (pick === "Set Values") {
    showEnv();
  }
}

export class TeamPanels implements vscode.Disposable {
  private readonly panels = new Map<string, TeamPanel>();

  constructor(
    private readonly ext: vscode.Uri,
    private readonly state: CrewState,
    private readonly log: (line: string) => void,
  ) {}

  /** Opens the settings of a repository's team file (or the given file), optionally at a section. */
  async show(repo: string, file = "", section = ""): Promise<void> {
    const info = await this.state.client.team(repo, file);
    const key = process.platform === "win32" ? info.path.toLowerCase() : info.path;
    const open = this.panels.get(key);
    if (open) {
      // Keep unsaved edits; the file watcher reports changes on disk.
      open.panel.reveal(undefined, false);
      if (section) {
        open.jump(section);
      }
      return;
    }
    const panel = vscode.window.createWebviewPanel("crew.team", `crew: team · ${path.basename(path.dirname(info.path))}`, vscode.ViewColumn.Active, {
      enableScripts: true,
      // Unsaved edits survive switching tabs.
      retainContextWhenHidden: true,
      localResourceRoots: [vscode.Uri.joinPath(this.ext, "media")],
    });
    panel.iconPath = panelIcon(this.ext);
    panel.webview.html = shell(panel.webview, this.ext, "team.js", "crew team settings", SAVE_BAR);
    const tp = new TeamPanel(panel, repo, info.path, this.state, this.log);
    tp.info = info;
    tp.pendingJump = section || undefined;
    this.panels.set(key, tp);
    panel.onDidDispose(() => this.panels.delete(key));
  }

  dispose(): void {
    for (const p of [...this.panels.values()]) {
      p.panel.dispose();
    }
  }
}

/** A message from the Build a team page. */
type BuilderMessage = { cmd: "ready" } | { cmd: "refreshModels" } | { cmd: "build"; spec: BuildSpec; replace?: boolean };

/**
 * The Build a team page, one per folder: a preset, how many agents of each
 * kind, and each agent's AI and model. Building writes the folder's
 * team.yaml (`crew api build_team`) and opens its team settings.
 */
export class BuilderPanels implements vscode.Disposable {
  private readonly panels = new Map<string, vscode.WebviewPanel>();

  constructor(
    private readonly ext: vscode.Uri,
    private readonly state: CrewState,
    private readonly log: (line: string) => void,
    private readonly teams: TeamPanels,
  ) {}

  /** Opens the page for a folder, with a preset chosen already when one is given. */
  show(repo: string, preset = ""): void {
    const key = process.platform === "win32" ? repo.toLowerCase() : repo;
    const open = this.panels.get(key);
    if (open) {
      open.reveal(undefined, false);
      return;
    }
    const panel = vscode.window.createWebviewPanel("crew.builder", `crew: build a team · ${path.basename(repo)}`, vscode.ViewColumn.Active, {
      enableScripts: true,
      retainContextWhenHidden: true,
      localResourceRoots: [vscode.Uri.joinPath(this.ext, "media")],
    });
    panel.iconPath = panelIcon(this.ext);
    panel.webview.html = shell(panel.webview, this.ext, "builder.js", "crew: build a team");
    this.panels.set(key, panel);
    panel.onDidDispose(() => this.panels.delete(key));

    let info: BuilderInfo | undefined;
    let firstRender = true;
    const post = (m: unknown) => void panel.webview.postMessage(m);
    const render = () => {
      if (info) {
        post({ type: "render", html: builderPage(info, firstRender ? preset : "") });
        firstRender = false;
      }
    };
    // Fresh model lists, and the presets' picks from them; choices stay.
    const models = async (refresh: boolean) => {
      try {
        const fresh = await this.state.client.teamBuilder(repo, { refresh });
        info = fresh;
        post({ type: "models", html: modelCatalogHtml(fresh.models, fresh.backends), presets: fresh.presets });
      } catch (err) {
        this.log(`build a team: listing models: ${(err as Error).message}`);
      }
    };
    panel.webview.onDidReceiveMessage((m: BuilderMessage) => {
      void (async () => {
        switch (m.cmd) {
          case "ready":
            if (info) {
              render();
              return;
            }
            // The page opens with the model lists crew has, then asks for fresh ones.
            info = await this.state.client.teamBuilder(repo, { cached: true });
            render();
            void models(false);
            return;
          case "refreshModels":
            await models(true);
            return;
          case "build": {
            if (m.replace) {
              const ok = await vscode.window.showWarningMessage(
                `Replace ${info ? path.basename(info.path) : "team.yaml"} in ${path.basename(repo)}?`,
                { modal: true, detail: "The team file is written again from the builder; changes made in it by hand are lost." },
                "Replace",
              );
              if (ok !== "Replace") {
                post({ type: "cancelled" });
                return;
              }
            }
            const team = await this.state.client.buildTeam(repo, m.spec, !!m.replace);
            panel.dispose();
            void vscode.window.showInformationMessage(`crew: wrote ${path.basename(team.path)} with ${Object.keys(team.team?.agents ?? {}).length} agents.`);
            await this.teams.show(repo, team.path);
            await this.state.refreshRuns();
            return;
          }
        }
      })().catch((err) => {
        const text = (err as Error).message;
        this.log(`build a team: ${text}`);
        post({ type: "error", text });
      });
    });
  }

  dispose(): void {
    for (const p of [...this.panels.values()]) {
      p.dispose();
    }
  }
}
