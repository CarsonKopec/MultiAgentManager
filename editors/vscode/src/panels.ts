// Webview panels: the run dashboard and the team settings editor. The markup
// comes from html.ts; these classes wire it to crew api and VS Code commands.

import { randomBytes } from "node:crypto";
import * as path from "node:path";
import * as vscode from "vscode";
import { esc, runPage, teamPage } from "./html";
import { MCPServer, MCP_SERVER_NAME, ServerTemplate, TeamChange, TeamInfo, firstLine, serverChanges, serverEnvRefs, serverTemplate } from "./model";
import { CrewState } from "./state";
import type { Node } from "./tree";

function shell(webview: vscode.Webview, ext: vscode.Uri, script: string, title: string, extra = ""): string {
  const css = webview.asWebviewUri(vscode.Uri.joinPath(ext, "media", "crew.css"));
  const js = webview.asWebviewUri(vscode.Uri.joinPath(ext, "media", script));
  const nonce = randomBytes(16).toString("base64");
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
<script nonce="${nonce}" src="${js}"></script>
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
    panel.webview.html = shell(panel.webview, this.ext, "run.js", "crew run");
    const view: RunView = { panel };
    this.views.set(run, view);
    panel.webview.onDidReceiveMessage((m: { cmd?: string; arg?: string }) => {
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
    void v.panel.webview.postMessage({ type: "render", html: runPage(s, { live: this.state.live.has(run) }) });
  }

  private async onMessage(run: string, m: { cmd?: string; arg?: string }): Promise<void> {
    const arg = m.arg ?? "";
    const runNode: Node = { kind: "run", run };
    const exec = (cmd: string, node: Node = runNode) => vscode.commands.executeCommand(cmd, node);
    switch (m.cmd) {
      case "ready":
        this.render(run);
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
      case "messageAgent":
        await exec("crew.message", { kind: "agent", run, agent: arg });
        return;
      case "openUrl":
        await openLink(arg);
        return;
      case "openFile":
        await openRunFile(this.state, run, arg);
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
    }
    const simple: Record<string, string> = {
      plan: "crew.showPlan",
      report: "crew.showReport",
      terminal: "crew.openInTerminal",
      message: "crew.message",
      pause: "crew.pause",
      resume: "crew.resume",
      cancel: "crew.cancel",
      extend: "crew.extend",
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

const SAVE_BAR = `<div id="savebar" class="savebar" role="region" aria-label="Unsaved changes">
  <span id="dirty-count"></span><span class="grow"></span>
  <span class="muted small">Ctrl+S saves</span>
  <button id="discard" class="btn ghost">Discard</button>
  <button id="save" class="btn primary">Save</button>
</div>
<div id="toast" class="toast" role="status"></div>`;

class TeamPanel {
  info?: TeamInfo;
  private saving = false;
  private watcher?: vscode.FileSystemWatcher;
  private diskTimer?: NodeJS.Timeout;

  constructor(
    readonly panel: vscode.WebviewPanel,
    private readonly repo: string,
    private readonly file: string,
    private readonly state: CrewState,
    private readonly log: (line: string) => void,
  ) {
    panel.webview.onDidReceiveMessage((m: { cmd?: string; arg?: string; changes?: TeamChange[]; hash?: string }) => {
      void this.onMessage(m);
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
    } catch (err) {
      void this.panel.webview.postMessage({ type: "error", text: (err as Error).message });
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

  /** Writes changes; the page shows the result or why it was refused. */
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

  private async onMessage(m: { cmd?: string; arg?: string; changes?: TeamChange[]; hash?: string }): Promise<void> {
    switch (m.cmd) {
      case "ready":
        if (this.info) {
          this.post();
        } else {
          await this.load();
        }
        return;
      case "reload":
        await this.load();
        return;
      case "save":
        if (m.changes?.length) {
          await this.save(m.changes, m.hash ?? "", `Saved ${m.changes.length} change${m.changes.length === 1 ? "" : "s"}`);
        }
        return;
      case "addServer": {
        const added = await askServer(m.arg ?? "other", Object.keys(this.info?.team?.mcp_servers ?? {}));
        if (!added) {
          return;
        }
        const ok = await this.save([...(m.changes ?? []), ...serverChanges(added.name, added.server)], m.hash ?? "", `Added ${added.name}`);
        if (ok) {
          await announceServer(added.name, added.server, () => this.listTools(added.name));
        }
        return;
      }
      case "listTools":
        if (m.arg) {
          await this.listTools(m.arg);
        }
        return;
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
    }
  }
}

/** Asks for a new MCP server: its kind, name and endpoint or command. */
async function askServer(kind: string, taken: string[]): Promise<{ name: string; server: MCPServer } | undefined> {
  let tpl: ServerTemplate;
  let suggested = "";
  if (kind === "jenkins") {
    tpl = "jenkins";
    suggested = "jenkins";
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
  }
  return { name, server: serverTemplate(tpl, target) };
}

/** Says which environment variables a new server needs, by name only. */
async function announceServer(name: string, server: MCPServer, listTools: () => Thenable<unknown>): Promise<void> {
  const refs = serverEnvRefs(server);
  const missing = refs.filter((r) => !process.env[r]);
  const needs = refs.length ? ` It reads ${refs.join(" and ")} from the environment crew runs in.` : "";
  const unset = missing.length ? ` ${missing.join(" and ")} ${missing.length === 1 ? "is" : "are"} not set in VS Code's environment yet; set ${missing.length === 1 ? "it" : "them"} and restart VS Code so the runs it starts see ${missing.length === 1 ? "it" : "them"}.` : "";
  const pick = await vscode.window.showInformationMessage(`crew: added the ${name} server.${needs}${unset}`, "List Tools");
  if (pick === "List Tools") {
    await listTools();
  }
}

export class TeamPanels implements vscode.Disposable {
  private readonly panels = new Map<string, TeamPanel>();

  constructor(
    private readonly ext: vscode.Uri,
    private readonly state: CrewState,
    private readonly log: (line: string) => void,
  ) {}

  /** Opens the settings of a repository's team file (or the given file). */
  async show(repo: string, file = ""): Promise<void> {
    const info = await this.state.client.team(repo, file);
    const key = process.platform === "win32" ? info.path.toLowerCase() : info.path;
    const open = this.panels.get(key);
    if (open) {
      // Keep unsaved edits; the file watcher reports changes on disk.
      open.panel.reveal(undefined, false);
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
    this.panels.set(key, tp);
    panel.onDidDispose(() => this.panels.delete(key));
  }

  dispose(): void {
    for (const p of [...this.panels.values()]) {
      p.panel.dispose();
    }
  }
}
