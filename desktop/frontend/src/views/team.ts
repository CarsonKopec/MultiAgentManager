// A repository's team settings: the VS Code extension's team page (html.ts
// teamPage and team.js) in a frame, saved through crew api set_team. Values
// of environment variables are typed into the app's own password box and go
// to crew api set_key; the page only ever sees names. With file GLOBAL_TOOLS
// it is the page of the MCP servers for every project (crew api
// global_tools and set_global_tools), reached from a project's Tools.

import { SAVE_BAR, envSection, globalToolsPage, modelCatalogHtml, teamPage } from "../../../../editors/vscode/src/html";
import { AGENT_KINDS, MCPServer, SERVER_KINDS, MCP_SERVER_NAME, ServerTemplate, TeamChange, TeamInfo, agentChanges, agentKind, globalSkipList, agentNameProblem, newAgentName, proxmoxAddress, proxmoxUserProblem, serverChanges, serverEnvRefs, serverSetupNote, serverTemplate, tlsFingerprint } from "../../../../editors/vscode/src/model";
import { app } from "../bridge";
import { KEY_NAME, envSetNames, type KeyList } from "../keystate";
import type { Crumb, Ctx, View } from "../context";
import { PageFrame, type FrameMessage } from "../frame";
import { baseName } from "../paths";
import { choose, confirm, fill, guard, h, icon, modal, prompt, showOutput, toast } from "../ui";
import { pickPreset } from "./project";

/** The team route's file for the page of the MCP servers for every project. */
export const GLOBAL_TOOLS = "crew:global-tools";

export class TeamView implements View {
  private frame?: PageFrame;
  private info?: TeamInfo;
  private saving = false;
  private poll?: ReturnType<typeof setInterval>;
  private pendingJump?: string;
  private modelsAsked = false;
  /** The page of the servers for every project, not a team's. */
  private readonly global: boolean;

  constructor(
    private readonly ctx: Ctx,
    private readonly repo: string,
    private file = "",
    section = "",
  ) {
    this.pendingJump = section || undefined;
    this.global = file === GLOBAL_TOOLS;
  }

  crumbs(): Crumb[] {
    if (this.global && !this.repo) {
      // Opened from the app's Settings.
      return [{ label: "Settings", route: { view: "settings", section: "tools" } }, { label: "Servers for every project", title: this.info?.path }];
    }
    const project: Crumb = { label: baseName(this.repo), title: this.repo, route: { view: "project", repo: this.repo } };
    if (this.global) {
      return [project, { label: "Team settings", route: { view: "team", repo: this.repo } }, { label: "Servers for every project", title: this.info?.path }];
    }
    return [project, { label: "Team settings", title: this.info?.path }];
  }

  /** Reads the page's settings: the team file, or the servers for every project. */
  private read(): Promise<TeamInfo> {
    return this.global ? this.ctx.client.request<TeamInfo>("global_tools") : this.ctx.client.team(this.repo, this.file);
  }

  actions(): Node[] {
    const path = this.info?.exists ? this.info.path : "";
    const out: Node[] = [];
    if (!this.global && this.info) {
      out.push(
        h("button", { class: "btn ghost small", title: "Make the team again from a preset: how many agents of each kind and each one's AI and model", onclick: () => this.ctx.nav({ view: "build", repo: this.repo }) }, icon("users"), "Build a team"),
      );
    }
    if (path) {
      out.push(h("button", { class: "btn ghost small", title: path, onclick: () => void guard(() => app().OpenFile(path, 1)) }, icon("folder"), this.ctx.info.vscode ? "Open in VS Code" : "Show file"));
    }
    return out;
  }

  mount(el: HTMLElement): void {
    // The page keeps which agents are open; they stay open when you come back.
    const key = `team:${this.repo}:${this.global ? GLOBAL_TOOLS : ""}`;
    this.frame = new PageFrame({
      scripts: ["team.js"],
      extra: SAVE_BAR,
      title: "crew team settings",
      state: this.ctx.settings.pageState[key],
      onState: (st) => {
        this.ctx.settings.pageState[key] = st;
        this.ctx.saveSettings();
      },
      onMessage: (m) => void this.onMessage(m).catch((err) => toast((err as Error).message, "bad")),
    });
    el.appendChild(this.frame.el);
    // The file may change on disk (an editor, crew doctor --use-containers).
    this.poll = setInterval(() => void this.checkDisk(), 3000);
  }

  private async checkDisk(): Promise<void> {
    if (this.saving || !this.info || document.hidden) {
      return;
    }
    try {
      const fresh = await this.read();
      if (fresh.hash !== this.info.hash || fresh.exists !== this.info.exists) {
        this.frame?.post({ type: "changed" });
      }
    } catch {
      // Reported when the page reloads.
    }
  }

  private async load(keepBanner = false): Promise<void> {
    try {
      this.info = await this.read();
      if (this.info.exists && !this.global) {
        this.file = this.info.path;
      }
      this.post(keepBanner);
      this.ctx.refreshBar();
      if (!this.modelsAsked && !this.global) {
        this.modelsAsked = true;
        void this.loadModels(false);
      }
    } catch (err) {
      this.frame?.post({ type: "error", text: (err as Error).message });
    }
  }

  /**
   * Asks each backend for its models (the page opens with the lists crew
   * already had) and gives the page the new lists; values stay as they are.
   */
  private async loadModels(refresh: boolean): Promise<void> {
    try {
      const models = await this.ctx.client.models(this.repo, this.info?.path ?? this.file, refresh);
      if (this.info) {
        this.info.choices.models = models;
        this.frame?.post({ type: "models", html: modelCatalogHtml(models, this.info.choices.backends) });
      }
    } catch (err) {
      if (refresh) {
        toast(`Could not list models: ${(err as Error).message}`, "bad");
      }
    }
  }

  private post(keepBanner = false): void {
    if (!this.info) {
      return;
    }
    const html = this.global ? globalToolsPage(this.info) : teamPage(this.info);
    this.frame?.post({ type: "render", html, hash: this.info.hash ?? "", choices: this.info.choices, keepBanner });
  }

  private async save(changes: TeamChange[], hash: string, done: string): Promise<boolean> {
    this.saving = true;
    try {
      if (this.global) {
        this.info = await this.ctx.client.request<TeamInfo>("set_global_tools", { changes, if_hash: hash });
      } else {
        this.info = await this.ctx.client.setTeam(this.repo, changes, hash, this.file);
        this.file = this.info.path;
      }
      this.post();
      this.frame?.post({ type: "saved", text: done });
      return true;
    } catch (err) {
      const text = (err as Error).message;
      this.frame?.post({ type: "error", text: `Not saved: ${text}`, reload: /changed on disk/.test(text) });
      return false;
    } finally {
      setTimeout(() => (this.saving = false), 800);
    }
  }

  private async listTools(server: string): Promise<void> {
    const args = this.global ? ["mcp", "--global", server] : ["mcp", ...(this.info?.path ? ["--team", this.info.path] : []), server];
    toast(`Connecting to ${server}…`);
    const res = await app().RunCrew(args, this.repo);
    await showOutput(
      res.code === 0 ? `${server}: tools and their policy` : `Could not list ${server}'s tools`,
      res.output,
      (t) => void app().CopyText(t),
      res.code === 0 ? "Each tool shows its policy: run, ask or hidden." : undefined,
    );
  }

  private async init(): Promise<void> {
    const preset = await pickPreset(`Writes a starter team file at the root of ${baseName(this.repo)}.`);
    if (!preset) {
      return;
    }
    if (preset.startsWith("build:")) {
      this.ctx.nav({ view: "build", repo: this.repo, preset: preset.slice("build:".length) });
      return;
    }
    const res = await app().RunCrew(["init", "--preset", preset], this.repo);
    if (res.code !== 0) {
      throw new Error(res.output.trim() || "crew init failed");
    }
    toast(res.output.trim() || "Created team.yaml", "good");
    this.file = "";
    await this.load();
  }

  private async onMessage(m: FrameMessage): Promise<void> {
    const changes = (m.changes as TeamChange[] | undefined) ?? [];
    const hash = String(m.hash ?? "");
    switch (m.cmd) {
      case "ready":
        if (this.info) {
          this.post();
        } else {
          await this.load();
        }
        if (this.pendingJump) {
          this.frame?.post({ type: "jump", section: this.pendingJump });
          this.pendingJump = undefined;
        }
        return;
      case "reload":
        return this.load();
      case "refreshModels":
        return this.loadModels(true);
      case "save":
        if (changes.length) {
          await this.save(changes, hash, `Saved ${changes.length} change${changes.length === 1 ? "" : "s"}`);
        }
        return;
      case "addServer": {
        const kind = m.arg || (await choose("Add server", SERVER_KINDS.map((k) => ({ label: k.label, description: k.description, value: k.value })), "Agents use the server's tools as server__tool, through crew's policy."));
        if (!kind) {
          return;
        }
        const added = await askServer(String(kind), Object.keys(this.info?.team?.mcp_servers ?? {}));
        if (!added) {
          return;
        }
        if (await this.save([...changes, ...serverChanges(added.name, added.server)], hash, `Added ${added.name}`)) {
          await this.announce(added.name, added.server);
        }
        return;
      }
      case "addAgent": {
        const added = await askAgent(Object.keys(this.info?.team?.agents ?? {}), String(m.arg || "worker"));
        if (added) {
          const { role, size } = agentKind(added.kind);
          await this.save([...changes, ...agentChanges(added.name, role, size, this.info?.team)], hash, `Added ${added.name}`);
        }
        return;
      }
      case "listTools":
        if (m.arg) {
          await this.listTools(String(m.arg));
        }
        return;
      case "globalTools":
        this.ctx.nav({ view: "team", repo: this.repo, file: GLOBAL_TOOLS });
        return;
      case "skipGlobal":
      case "useGlobal": {
        const name = String(m.arg ?? "");
        const all = Object.keys(this.info?.global?.servers ?? {});
        const skip = m.cmd === "skipGlobal";
        const list = globalSkipList(this.info?.team?.skip_global_mcp_servers, all, name, skip);
        await this.save([...changes, { path: ["skip_global_mcp_servers"], value: list }], hash, skip ? `${name} is skipped in this project` : `This project uses ${name} again`);
        return;
      }
      case "open":
        if (this.info?.exists) {
          await app().OpenFile(this.info.path, 1);
        }
        return;
      case "init":
        return this.init();
      case "extendHelp":
        toast("Extend a running run's limits, or switch them off, from its dashboard with Extend…; these values apply to new runs.");
        return;
      case "setEnv":
        await this.setEnv(String(m.arg ?? ""));
        return;
      case "newEnv":
        return this.newEnv();
      case "removeEnv":
        return this.removeEnv(String(m.arg ?? ""));
      case "refToEnv":
        return this.refToEnv(String(m.value ?? ""), String(m.suggest ?? ""), String(m.path ?? ""));
    }
  }

  private keychain(): string {
    return this.info?.env?.keychain || "the system keychain";
  }

  /**
   * Keeps a variable's value in crew's keychain: the one given (a secret
   * pasted into a field), or one asked for in the app's password box.
   */
  private async setEnv(name: string, given?: string): Promise<boolean> {
    if (!name) {
      return false;
    }
    const value =
      given ??
      (await prompt({
        title: `Set ${name}`,
        prompt: `Paste the key or token. crew keeps it in ${this.keychain()}, never in the team file, and never shows it again.`,
        placeholder: name,
        ok: "Save",
        secret: true,
        validate: (v) => (v.trim() ? "" : "Paste the value first."),
      }));
    if (value === undefined) {
      return false;
    }
    const res = await this.ctx.client.request<{ warning?: string }>("set_key", { name, value });
    toast(`Saved ${name}. Runs started from now on get it.`, "good");
    await this.refreshEnv();
    if (res.warning) {
      await confirm({ title: `Check ${name}`, detail: res.warning, ok: "OK" });
    }
    return true;
  }

  private async newEnv(): Promise<void> {
    const name = await prompt({
      title: "New variable",
      prompt: "The name the team file references as ${NAME}, for example JENKINS_API_TOKEN. You paste its value next.",
      placeholder: "JENKINS_API_TOKEN",
      ok: "Next",
      validate: (v) => (KEY_NAME.test(v.trim()) ? "" : "Use letters, digits and _, starting with a letter or _."),
    });
    if (name !== undefined) {
      await this.setEnv(name.trim());
    }
  }

  private async removeEnv(name: string): Promise<void> {
    const k = this.info?.env?.keys?.find((x) => x.name === name);
    const pick = await confirm({
      title: `Remove the saved ${name}?`,
      detail: `crew deletes its value from ${this.keychain()}. ${k?.env ? "Runs started afterwards use the value in your environment again." : "Runs started afterwards no longer get it."} Running runs keep the value they started with.`,
      ok: "Remove",
      danger: true,
    });
    if (pick !== "ok") {
      return;
    }
    await this.ctx.client.request("delete_key", { name });
    toast(`Removed the saved ${name}`, "good");
    await this.refreshEnv();
  }

  /** A secret pasted where a ${NAME} reference belongs: keep it in crew and reference it. */
  private async refToEnv(value: string, suggest: string, path: string): Promise<void> {
    if (!value.trim()) {
      return;
    }
    const name = await prompt({
      title: "Save it as a variable",
      prompt: `crew keeps the value you pasted in ${this.keychain()} under this name, and the field references it as \${NAME}.`,
      value: suggest,
      placeholder: "JENKINS_API_TOKEN",
      ok: "Save",
      validate: (v) => (KEY_NAME.test(v.trim()) ? "" : "Use letters, digits and _, starting with a letter or _."),
    });
    if (name === undefined) {
      return;
    }
    const n = name.trim();
    if (await this.setEnv(n, value)) {
      this.frame?.post({ type: "useRef", path, ref: `\${${n}}` });
      toast(`Saved the value as ${n}; save the team to use it`, "good");
    }
  }

  /** Redraws the Environment section alone, so unsaved edits on the page stay. */
  private async refreshEnv(): Promise<void> {
    const env = this.global
      ? ((await this.read()).env ?? null)
      : await this.ctx.client.request<KeyList>("keys", { repo: this.repo, team: this.info?.path || this.file });
    if (this.info) {
      this.info.env = env;
    }
    this.frame?.post({ type: "env", html: envSection(env, this.global), set: envSetNames(env) });
  }

  /** Says which keys a new server needs, by name only, and offers to save the missing ones. */
  private async announce(name: string, server: MCPServer): Promise<void> {
    const refs = serverEnvRefs(server);
    // Saved in crew's keychain or set in the environment (the team the save
    // returned says which).
    const set = new Set(envSetNames(this.info?.env));
    const missing = refs.filter((r) => !set.has(r.toUpperCase()));
    const needs = refs.length ? ` It reads ${refs.join(" and ")}.` : "";
    const one = missing.length === 1;
    const unset = missing.length ? ` ${missing.join(" and ")} ${one ? "has" : "have"} no value yet: set ${one ? "it" : "them"} under Environment, and runs started afterwards get ${one ? "it" : "them"}.` : "";
    const setup = serverSetupNote(server);
    const pick = await confirm({
      title: `Added the ${name} server`,
      detail: `${needs}${unset}${setup ? ` ${setup}.` : ""}`.trim() || undefined,
      ok: "List tools",
      extra: missing.length ? "Set values…" : undefined,
    });
    if (pick === "ok") {
      await this.listTools(name);
    } else if (pick === "extra") {
      this.frame?.post({ type: "jump", section: "env" });
    }
  }

  dispose(): void {
    clearInterval(this.poll);
    this.frame?.dispose();
  }
}

/**
 * Asks for a new agent: its role, from a list, and its name, which follows
 * the role until it is typed over.
 */
function askAgent(taken: string[], initial: string): Promise<{ name: string; kind: string } | undefined> {
  return modal<{ name: string; kind: string }>(({ box, close }) => {
    box.setAttribute("aria-labelledby", "add-agent-title");
    const kind = h("select", { id: "add-agent-kind", autofocus: true }, AGENT_KINDS.map((k) => h("option", { value: k.value, selected: k.value === initial }, k.label)));
    const about = h("p", { class: "form-note", id: "add-agent-about" });
    kind.setAttribute("aria-describedby", "add-agent-about");
    const name = h("input", { type: "text", id: "add-agent-name", spellcheck: "false", autocomplete: "off" });
    const err = h("p", { class: "error hidden", role: "alert" });
    let typed = false;
    const sync = () => {
      about.textContent = AGENT_KINDS.find((k) => k.value === kind.value)?.description ?? "";
      if (!typed) {
        const { role, size } = agentKind(kind.value);
        name.value = newAgentName(role, size, taken);
      }
    };
    const submit = () => {
      const v = name.value.trim();
      const why = agentNameProblem(v, taken);
      if (why) {
        err.textContent = why;
        err.classList.remove("hidden");
        name.focus();
        return;
      }
      close({ name: v, kind: kind.value });
    };
    kind.addEventListener("change", sync);
    name.addEventListener("input", () => {
      typed = name.value.trim() !== "";
      err.classList.add("hidden");
    });
    box.addEventListener("keydown", (e) => {
      if (e.key === "Enter" && !e.isComposing && (e.target === name || e.target === kind)) {
        e.preventDefault();
        submit();
      }
    });
    fill(
      box,
      h("h2", { id: "add-agent-title" }, "Add agent"),
      h("p", { class: "detail" }, "It starts on a teammate's backend and model. Change them, and its other settings, on its card."),
      h(
        "div",
        { class: "form" },
        h("div", { class: "form-field" }, h("label", { for: "add-agent-kind" }, "Role"), kind, about),
        h("div", { class: "form-field" }, h("label", { for: "add-agent-name" }, "Name"), name, h("p", { class: "form-note" }, "What the team file, the run and other agents call it.")),
      ),
      err,
      h(
        "div",
        { class: "actions" },
        h("span", { class: "grow" }),
        h("button", { class: "btn secondary", onclick: () => close(undefined) }, "Cancel"),
        h("button", { class: "btn primary", onclick: submit }, "Add agent"),
      ),
    );
    sync();
  });
}

/** Asks for a new MCP server: its kind, name and endpoint or command. */
async function askServer(kind: string, taken: string[]): Promise<{ name: string; server: MCPServer } | undefined> {
  let tpl: ServerTemplate | undefined;
  let suggested = "";
  if (kind === "jenkins") {
    tpl = "jenkins";
    suggested = "jenkins";
  } else if (kind === "proxmox") {
    tpl = "proxmox";
    suggested = "proxmox";
  } else if (kind === "github") {
    tpl = await choose<ServerTemplate>("Add GitHub", [
      { label: "GitHub's hosted server", description: "api.githubcopilot.com, nothing to install", value: "github-hosted" },
      { label: "github-mcp-server on this machine", description: "a stdio server on PATH", value: "github-local" },
      { label: "github-mcp-server in Docker", description: "ghcr.io/github/github-mcp-server", value: "github-docker" },
    ], "How should crew reach GitHub's MCP server?");
    suggested = "github";
  } else {
    tpl = await choose<ServerTemplate>("Add an MCP server", [
      { label: "HTTP endpoint", description: "a streamable HTTP MCP server (url)", value: "http" },
      { label: "Command", description: "a program that serves MCP on stdio", value: "stdio" },
    ], "How does crew reach the server?");
  }
  if (!tpl) {
    return undefined;
  }
  const free = (n: string) => !taken.includes(n);
  let value = suggested && free(suggested) ? suggested : "";
  if (!value && suggested) {
    for (let i = 2; i < 10 && !value; i++) {
      value = free(`${suggested}-${i}`) ? `${suggested}-${i}` : "";
    }
  }
  const name = await prompt({
    title: "Server name",
    prompt: "Agents see its tools as <name>__<tool>.",
    value,
    validate: (v) =>
      !MCP_SERVER_NAME.test(v) || v === "crew"
        ? "1-16 lowercase letters, digits or hyphens, starting with a letter (not crew)"
        : !free(v)
          ? `The team already has a server named ${v}`
          : "",
  });
  if (!name) {
    return undefined;
  }
  let target = "";
  if (tpl === "jenkins" || tpl === "http") {
    const url = await prompt({
      title: tpl === "jenkins" ? "Jenkins MCP endpoint" : "Server URL",
      prompt:
        tpl === "jenkins"
          ? "The endpoint of the Jenkins MCP Server plugin, usually <your Jenkins URL>/mcp-server/mcp. Credentials are not part of the URL."
          : "The server's streamable HTTP endpoint. Credentials are not part of the URL.",
      placeholder: "https://jenkins.example.com/mcp-server/mcp",
      validate: (v) => {
        try {
          const u = new URL(v);
          if (u.protocol !== "http:" && u.protocol !== "https:") {
            return "Use an http or https URL";
          }
          return u.username || u.password ? "Leave credentials out of the URL; crew sends them from environment variables" : "";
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
    const cmd = await prompt({
      title: "Server command",
      prompt: "The command line that starts the server. Reference secrets as ${NAME}, never their values.",
      placeholder: "my-mcp-server --stdio",
      validate: (v) => (v.trim() ? "" : "Enter a command"),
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
  const host = await prompt({
    title: "Proxmox VE host",
    prompt: "The node agents reach the Proxmox API on, as in the web UI's address (port 8006 unless you add another). crew runs commands in its containers through this node too.",
    placeholder: "pve.lan or 192.168.1.10:8006",
    validate: (v) => {
      const a = proxmoxAddress(v);
      return typeof a === "string" ? a : "";
    },
  });
  if (!host) {
    return undefined;
  }
  const user = await prompt({
    title: "Proxmox user",
    prompt: "The user the API token belongs to (Datacenter > Permissions > API Tokens). Its token name and secret go under Environment as PROXMOX_TOKEN_NAME and PROXMOX_API_TOKEN.",
    value: "crew@pve",
    validate: proxmoxUserProblem,
  });
  if (!user) {
    return undefined;
  }
  const fp = await prompt({
    title: "Node certificate fingerprint (SHA-256)",
    prompt: "From the node's System > Certificates, or pvenode cert info on the node. The server sends the token only to a node with this certificate. Leave empty to set PROXMOX_TLS_FINGERPRINT under Environment later.",
    placeholder: "AB:CD:…",
    validate: (v) => (!v.trim() || tlsFingerprint(v) ? "" : "Paste the SHA-256 fingerprint: 32 pairs of hex digits, such as AB:CD:…"),
  });
  if (fp === undefined) {
    return undefined;
  }
  const ask = await choose<boolean>("Commands in containers", [
    { label: "Run without asking", description: "crew's runner reaches only unprivileged containers in crew's pool", value: false },
    { label: "Ask before each command", description: "every command waits for your approval", value: true },
  ], "Should agents' commands in containers wait for your approval?");
  if (ask === undefined) {
    return undefined;
  }
  return { name, server: serverTemplate("proxmox", host, { user, fingerprint: fp, ask }) };
}
