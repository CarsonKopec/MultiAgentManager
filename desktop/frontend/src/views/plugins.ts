// The Plugins page: the add-ons installed on this computer (each a folder
// with a crew-plugin.yaml), what each gives a team (MCP servers with their
// tool policy, skills, settings) and whether it is healthy, and turning one
// on or off for a project. Enabling shows the servers and their policy
// before anything changes; nothing here publishes or approves on a plugin's
// behalf.

import { app, asError } from "../bridge";
import type { Crumb, Ctx, View } from "../context";
import { baseName } from "../paths";
import {
  agentsText,
  pluginState,
  policyLines,
  secretProblem,
  settingsToSend,
  skillText,
  type Plugin,
  type PluginHealth,
  type PluginServer,
  type PluginServerTools,
  type PluginsResult,
} from "../pluginstate";
import { confirm, fill, guard, h, icon, modal, prompt, showOutput, toast } from "../ui";

export class PluginsView implements View {
  private body?: HTMLElement;
  private list?: PluginsResult;
  private health = new Map<string, PluginHealth | "busy">();
  private tools = new Map<string, PluginServerTools[] | string | "busy">();
  private disposed = false;

  constructor(
    private readonly ctx: Ctx,
    private repo = "",
  ) {}

  crumbs(): Crumb[] {
    const out: Crumb[] = [];
    if (this.repo) {
      out.push({ label: baseName(this.repo), title: this.repo, route: { view: "project", repo: this.repo } });
    }
    out.push({ label: "Plugins" });
    return out;
  }

  actions(): Node[] {
    return [
      h("button", { class: "btn ghost small", onclick: () => void this.load(true) }, icon("refresh"), "Check again"),
      h("button", { class: "btn secondary small", onclick: () => void guard(() => this.add()) }, icon("plus"), "Add plugin"),
    ];
  }

  mount(el: HTMLElement): void {
    this.body = h("div", { class: "plugins" });
    fill(
      el,
      h(
        "div",
        { class: "page" },
        h(
          "header",
          { class: "page-head" },
          h("h1", {}, "Plugins"),
          h(
            "p",
            { class: "muted" },
            "Add-ons installed on this computer. A plugin can give a team MCP servers and skills, but none of it reaches a team until you enable the plugin for that project, and you see its servers and their tool policy first. A team file can only tighten that policy.",
          ),
        ),
        this.body,
      ),
    );
    void this.load(true);
  }

  /** Reads the list; with checks, runs each plugin's doctor and lists its tools again. */
  private async load(checks: boolean): Promise<void> {
    try {
      this.list = await this.ctx.client.request<PluginsResult>("plugins", this.repo ? { repo: this.repo } : {});
    } catch (err) {
      if (this.body) {
        fill(this.body, h("p", { class: "tone-bad" }, `Could not list the plugins: ${asError(err).message}`));
      }
      return;
    }
    if (checks) {
      this.health.clear();
      this.tools.clear();
      for (const p of this.list.plugins) {
        void this.check(p);
      }
    }
    this.draw();
  }

  /** Runs a plugin's doctor and lists its servers' tools, side by side. */
  private async check(p: Plugin): Promise<void> {
    const params = this.repo ? { repo: this.repo, id: p.id } : { id: p.id };
    const doctor = async () => {
      if (!p.has_doctor) {
        return;
      }
      this.health.set(p.id, "busy");
      try {
        this.health.set(p.id, await this.ctx.client.request<PluginHealth>("plugin_doctor", params, 11 * 60_000));
      } catch (err) {
        this.health.set(p.id, { plugin: p.id, status: "fail", summary: asError(err).message, exit_code: -1, seconds: 0 });
      }
      this.draw();
    };
    const tools = async () => {
      if (!p.servers.length) {
        return;
      }
      this.tools.set(p.id, "busy");
      try {
        this.tools.set(p.id, await this.ctx.client.request<PluginServerTools[]>("plugin_tools", params, 150_000));
      } catch (err) {
        this.tools.set(p.id, asError(err).message);
      }
      this.draw();
    };
    this.draw();
    await Promise.all([doctor(), tools()]);
  }

  private draw(): void {
    const body = this.body;
    const list = this.list;
    if (!body || !list || this.disposed) {
      return;
    }
    const hasTeam = !!this.repo && list.team_exists;
    fill(
      body,
      this.projectCard(list),
      list.plugins.length === 0 && !list.broken?.length
        ? h(
            "section",
            { class: "card empty" },
            h("p", {}, "No plugins are installed."),
            h("p", { class: "muted" }, "A plugin is a folder with a crew-plugin.yaml at its top, such as a tool's repository. Add one to see what it offers; adding it changes no team."),
            h("button", { class: "btn primary", onclick: () => void guard(() => this.add()) }, icon("plus"), "Add plugin"),
          )
        : null,
      list.plugins.map((p) => this.pluginCard(p, hasTeam)),
      (list.missing ?? []).map((id) =>
        h(
          "section",
          { class: "card tone-bad" },
          h("h2", {}, id),
          h("p", {}, `${baseName(list.team ?? "")} enables ${id}, which is not installed on this computer, so the team does not load. Add its folder, or turn it off.`),
          h("div", { class: "row" }, h("button", { class: "btn ghost small", onclick: () => void guard(() => this.disable(id, id)) }, "Turn it off for this project")),
        ),
      ),
      (list.broken ?? []).map((b) =>
        h(
          "section",
          { class: "card" },
          h("div", { class: "card-head" }, h("h2", { class: "tone-bad" }, baseName(b.dir)), h("span", { class: "grow" }),
            h("button", { class: "btn ghost tiny danger-text", onclick: () => void guard(() => this.remove(b.dir, baseName(b.dir))) }, "Remove")),
          h("p", { class: "mono small muted" }, b.dir),
          h("pre", { class: "output" }, b.error),
        ),
      ),
    );
  }

  private projectCard(list: PluginsResult): HTMLElement | null {
    const projects = this.ctx.projects();
    const pick = h(
      "select",
      {
        "aria-label": "Project",
        onchange: (e: Event) => {
          this.repo = (e.target as HTMLSelectElement).value;
          this.ctx.refreshBar();
          void this.load(true);
        },
      },
      h("option", { value: "", selected: !this.repo }, "No project (just this computer)"),
      projects.map((r) => h("option", { value: r, selected: r === this.repo }, baseName(r))),
    );
    let note: Node | string;
    if (!this.repo) {
      note = "Pick a project to enable plugins for its team.";
    } else if (!list.team_exists) {
      note = h("span", {}, "This project has no team file yet. ", h("button", { class: "link", onclick: () => this.ctx.nav({ view: "build", repo: this.repo }) }, "Build a team"), " first.");
    } else {
      note = h("span", {}, "Team file ", h("span", { class: "mono" }, list.team ?? ""), list.team_problem ? h("span", { class: "tone-warn" }, ` · ${list.team_problem}`) : null);
    }
    return h("section", { class: "card plugin-project" }, h("div", { class: "row" }, h("strong", {}, "Project"), pick, h("span", { class: "muted small" }, note)));
  }

  private pluginCard(p: Plugin, hasTeam: boolean): HTMLElement {
    const state = pluginState(p, hasTeam);
    const project = baseName(this.repo);
    return h(
      "section",
      { class: "card plugin" },
      h(
        "div",
        { class: "card-head" },
        h("h2", {}, p.name),
        h("span", { class: "pill" }, p.version),
        h("span", { class: `pill tone-${state.tone}` }, state.text),
        h("span", { class: "grow" }),
        p.docs ? h("button", { class: "btn ghost tiny", title: p.docs, onclick: () => void guard(() => app().OpenFile(p.docs!, 0)) }, "Docs") : null,
        hasTeam && p.listed && p.settings.length ? h("button", { class: "btn ghost tiny", onclick: () => void guard(() => this.editSettings(p)) }, "Settings…") : null,
        hasTeam
          ? p.enabled
            ? h("button", { class: "btn ghost tiny", onclick: () => void guard(() => this.disable(p.id, p.name)) }, "Turn off")
            : h("button", { class: "btn primary tiny", title: `Enable for ${project}`, onclick: () => void guard(() => this.enable(p)) }, "Enable…")
          : null,
        h("button", { class: "btn ghost tiny danger-text", onclick: () => void guard(() => this.remove(p.id, p.name)) }, "Remove"),
      ),
      p.description ? h("p", { class: "plugin-desc" }, p.description) : null,
      h("p", { class: "mono small muted" }, p.dir),
      (p.problems ?? []).length
        ? h("div", { class: "problems" }, icon("alert"), h("div", {}, h("strong", {}, p.enabled ? "The team does not load while these are unfixed:" : "Enabling it would fail until these are fixed:"), h("ul", {}, p.problems!.map((q) => h("li", {}, q)))))
        : null,
      this.healthRow(p),
      p.servers.length ? h("h3", {}, "MCP servers") : null,
      p.servers.map((s) => this.serverBlock(p, s)),
      p.skills.length ? h("h3", {}, "Skills") : null,
      p.skills.length
        ? h(
            "ul",
            { class: "plugin-list" },
            p.skills.map((s) => h("li", { title: (s.files ?? []).join("\n") }, h("span", { class: "mono" }, s.path), h("span", { class: "muted" }, ` · ${skillText(s)}`))),
          )
        : null,
      p.settings.length ? h("h3", {}, "Settings") : null,
      p.settings.length
        ? h(
            "dl",
            { class: "plugin-settings" },
            p.settings.map((s) =>
              h(
                "div",
                {},
                h("dt", {}, s.label),
                h(
                  "dd",
                  {},
                  h("span", { class: "mono" }, s.effective || "(not set)"),
                  h("span", { class: "muted small" }, s.value ? " · team file" : " · default"),
                  s.type === "secret" && s.env_set === false ? h("span", { class: "tone-warn small" }, " · not set in this environment") : null,
                ),
              ),
            ),
          )
        : null,
    );
  }

  private healthRow(p: Plugin): HTMLElement | null {
    if (!p.has_doctor) {
      return h("p", { class: "muted small" }, "This plugin has no health check.");
    }
    const hl = this.health.get(p.id);
    if (!hl || hl === "busy") {
      return h("p", { class: "plugin-health muted" }, h("span", { class: "sym" }, "…"), " Checking its health…");
    }
    const tone = hl.status === "ok" ? "good" : hl.status === "fail" ? "bad" : "dim";
    const sym = hl.status === "ok" ? "✓" : hl.status === "fail" ? "✗" : "-";
    return h(
      "p",
      { class: `plugin-health tone-${tone}` },
      h("span", { class: "sym" }, sym),
      ` ${hl.status === "ok" ? "Healthy" : hl.summary}`,
      hl.command ? h("span", { class: "muted small" }, ` · ${hl.command}`) : null,
      hl.output ? [" ", h("button", { class: "link", onclick: () => void showOutput(`${p.name} health check`, hl.output ?? "", (t) => void app().CopyText(t), hl.command) }, "Show output")] : null,
    );
  }

  private serverBlock(p: Plugin, s: PluginServer, withTools = true): HTMLElement {
    const lines = policyLines(s);
    return h(
      "div",
      { class: "plugin-server" },
      h(
        "div",
        { class: "plugin-server-head" },
        h("strong", { class: "mono" }, s.name),
        h("span", { class: "muted" }, ` for ${agentsText(s.agents)}`),
        s.local ? h("span", { class: "pill tone-good" }, "local") : null,
      ),
      h("p", { class: "mono small muted" }, s.target),
      h(
        "dl",
        { class: "plugin-policy" },
        lines.map((l) => h("div", { class: `tone-${l.tone}` }, h("dt", {}, l.label), h("dd", { class: l.label === "Any other tool" ? "" : "mono" }, l.tools))),
      ),
      s.tightened ? h("p", { class: "small" }, `This team file: ${s.tightened}`) : null,
      s.broad?.length ? h("p", { class: "tone-warn small" }, `${s.broad.join(", ")} lets agents run tools nobody named without asking.`) : null,
      withTools ? this.toolsBlock(p, s.name) : null,
    );
  }

  private toolsBlock(p: Plugin, server: string): HTMLElement | null {
    const t = this.tools.get(p.id);
    if (t === undefined) {
      return null;
    }
    if (t === "busy") {
      return h("p", { class: "muted small" }, "Starting the server to list its tools…");
    }
    if (typeof t === "string") {
      return h("p", { class: "tone-warn small" }, `Could not list the tools: ${t}`);
    }
    const st = t.find((x) => x.name === server);
    if (!st) {
      return null;
    }
    if (st.error) {
      return h("p", { class: "tone-bad small" }, `Could not connect: ${st.error}`);
    }
    const order = { run: 0, ask: 1, hidden: 2 } as Record<string, number>;
    const tools = [...st.tools].sort((a, b) => (order[a.policy] ?? 3) - (order[b.policy] ?? 3) || a.name.localeCompare(b.name));
    return h(
      "details",
      { class: "plugin-tools" },
      h("summary", {}, `${st.tools.length} tools${st.server ? ` from ${st.server}` : ""}: ${count(st.tools, "run")} run, ${count(st.tools, "ask")} ask, ${count(st.tools, "hidden")} hidden`),
      h(
        "ul",
        {},
        tools.map((x) =>
          h(
            "li",
            {},
            h("span", { class: `pill tone-${x.policy === "run" ? "warn" : x.policy === "ask" ? "good" : "dim"}` }, x.policy),
            h("span", { class: "mono" }, x.name),
            x.description ? h("span", { class: "muted small" }, x.description) : null,
          ),
        ),
      ),
    );
  }

  // ---- actions -----------------------------------------------------------------

  private async add(): Promise<void> {
    let dir = "";
    if (this.ctx.info.server) {
      dir =
        (
          await prompt({
            title: `Add a plugin on ${this.ctx.info.server}`,
            prompt: "The folder on the server that holds the plugin's crew-plugin.yaml.",
            placeholder: "/root/tools/my-plugin",
          })
        )?.trim() ?? "";
    } else {
      dir = await app().PickFolder("Choose a plugin folder (the one with crew-plugin.yaml)");
    }
    if (!dir) {
      return;
    }
    const p = await this.ctx.client.request<Plugin>("add_plugin", { dir });
    toast(`Installed ${p.name}. It reaches a team only once you enable it there.`, "good", 6000);
    await this.load(true);
  }

  private async remove(ref: string, name: string): Promise<void> {
    const ok = await confirm({
      title: `Remove ${name} from this computer?`,
      detail: "crew stops listing it; its folder stays as it is. Team files that enable it stop loading until you add it again or turn it off there.",
      ok: "Remove",
      danger: true,
    });
    if (ok !== "ok") {
      return;
    }
    const res = await this.ctx.client.request<{ dir: string; teams: string[] }>("remove_plugin", { id: ref });
    if (res.teams.length) {
      await confirm({ title: `${name} is still enabled in some teams`, detail: `These team files enable it and will not load until you turn it off there or add it again:\n${res.teams.join("\n")}`, ok: "OK" });
    } else {
      toast(`Removed ${name}`, "good");
    }
    await this.load(false);
  }

  private async disable(id: string, name: string): Promise<void> {
    const ok = await confirm({
      title: `Turn ${name} off for ${baseName(this.repo)}?`,
      detail: "Runs started afterwards go without its servers and skills. Its settings stay in the team file, so turning it on again keeps them. Running runs keep what they started with.",
      ok: "Turn off",
    });
    if (ok !== "ok") {
      return;
    }
    this.list = await this.ctx.client.request<PluginsResult>("disable_plugin", { repo: this.repo, id, if_hash: this.list?.team_hash ?? "" });
    toast(`${name} is off for ${baseName(this.repo)}`, "good");
    this.draw();
  }

  /** Shows what the plugin gives the team, asks for its settings, then turns it on. */
  private async enable(p: Plugin): Promise<void> {
    const done = await this.settingsDialog(p, true);
    if (done) {
      toast(`${p.name} is on for ${baseName(this.repo)}. Runs started from now on get its servers and skills.`, "good", 6000);
      await this.load(true);
    }
  }

  private async editSettings(p: Plugin): Promise<void> {
    if (await this.settingsDialog(p, false)) {
      toast(`Saved ${p.name}'s settings`, "good");
      await this.load(true);
    }
  }

  /** The settings form; enabling also lists the servers, their policy and the skills. */
  private settingsDialog(p: Plugin, enabling: boolean): Promise<boolean | undefined> {
    const project = baseName(this.repo);
    return modal<boolean>(({ box, close }) => {
      const inputs = new Map<string, HTMLInputElement>();
      const err = h("p", { class: "error hidden" });
      const fields = p.settings.map((s) => {
        const input = h("input", {
          type: "text",
          value: s.value,
          placeholder: s.default || (s.type === "secret" ? "NAME_OF_THE_VARIABLE" : s.required ? "required" : ""),
          spellcheck: "false",
          autocomplete: "off",
          "aria-label": s.label,
        });
        inputs.set(s.key, input);
        const browse =
          s.type === "path" && !this.ctx.info.server
            ? h(
                "button",
                {
                  class: "btn ghost small",
                  type: "button",
                  onclick: () =>
                    void guard(async () => {
                      const d = await app().PickFolder(s.label);
                      if (d) {
                        input.value = d;
                      }
                    }),
                },
                "Browse…",
              )
            : null;
        const note = [
          s.description ?? "",
          s.default ? `Default: ${s.default}.` : "",
          s.type === "secret"
            ? "Give the name of the environment variable that holds the secret, never the secret itself: crew never writes secrets to the team file. Save the value under Check setup › API keys."
            : "",
        ]
          .filter(Boolean)
          .join(" ");
        return h(
          "div",
          { class: "form-field" },
          h("label", {}, s.label, s.required ? h("span", { class: "muted" }, " (required)") : null, h("span", { class: "muted mono small" }, `  ${s.key} · ${s.type}`)),
          h("div", { class: "row tight" }, input, browse),
          note ? h("p", { class: "form-note" }, note) : null,
        );
      });
      const submit = async () => {
        const values: Record<string, string> = {};
        for (const [k, input] of inputs) {
          values[k] = input.value;
        }
        for (const s of p.settings) {
          const why = s.type === "secret" ? secretProblem(values[s.key] ?? "") : "";
          if (why) {
            err.textContent = `${s.label}: ${why}`;
            err.classList.remove("hidden");
            return;
          }
        }
        try {
          this.list = await this.ctx.client.request<PluginsResult>(enabling ? "enable_plugin" : "set_plugin_settings", {
            repo: this.repo,
            id: p.id,
            settings: settingsToSend(p.settings, values),
            if_hash: this.list?.team_hash ?? "",
          });
          close(true);
        } catch (e) {
          err.textContent = asError(e).message;
          err.classList.remove("hidden");
        }
      };
      fill(
        box,
        h("h2", {}, enabling ? `Enable ${p.name} for ${project}?` : `${p.name} settings for ${project}`),
        enabling
          ? h(
              "p",
              { class: "detail" },
              `Runs started in ${project} from now on get ${[p.servers.length ? "these MCP servers, under this tool policy" : "", p.skills.length ? "these skills" : ""].filter(Boolean).join(", and ")}.${p.servers.length ? ` The team file can tighten the policy later (plugins.${p.id}.servers), never loosen it.` : ""}`,
            )
          : null,
        enabling ? h("div", { class: "plugin-review" }, p.servers.map((s) => this.serverBlock(p, s, false)),
          p.skills.length ? h("p", { class: "small" }, h("strong", {}, "Skills: "), p.skills.map((s) => `${s.path} (${skillText(s)})`).join("; ")) : null) : null,
        p.settings.length ? h("div", { class: "form" }, fields) : null,
        err,
        h(
          "div",
          { class: "actions" },
          h("span", { class: "muted small" }, `Saved in ${baseName(this.list?.team ?? "team.yaml")}`),
          h("span", { class: "grow" }),
          h("button", { class: "btn secondary", onclick: () => close(undefined) }, "Cancel"),
          h("button", { class: "btn primary", onclick: () => void submit() }, enabling ? "Enable for this project" : "Save settings"),
        ),
      );
    }, true);
  }

  dispose(): void {
    this.disposed = true;
    this.body = undefined;
  }
}

function count(tools: { policy: string }[], policy: string): number {
  return tools.filter((t) => t.policy === policy).length;
}
