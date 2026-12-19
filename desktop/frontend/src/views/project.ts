// A repository's home: start a run, see the team that will work on it, and
// the runs so far.

import { ago } from "../../../../editors/vscode/src/html";
import { BUILDER_PRESETS, RunSummary, TeamInfo, isTerminal, firstLine, matchFiles } from "../../../../editors/vscode/src/model";
import { app } from "../bridge";
import type { Crumb, Ctx, View } from "../context";
import { baseName } from "../paths";
import { sessionButton } from "../session";
import { runState } from "../status";
import { scenePicker } from "../scenery";
import { choose, confirm, fill, guard, h, icon, toast } from "../ui";

/** An empty list's message, with an icon. */
export function empty(text: string, iconName: Parameters<typeof icon>[0] = "inbox"): HTMLElement {
  return h("div", { class: "empty" }, icon(iconName), h("span", {}, text));
}

/** crew init's presets, as `crew init --preset` names them. */
export const PRESETS = [
  { name: "claude", description: "Claude Code planner, developer and reviewer" },
  { name: "antigravity", description: "Google Antigravity CLI agents" },
  { name: "mixed", description: "agents on different backends" },
  { name: "grok-ollama", description: "Grok and a local Ollama model" },
  { name: "local", description: "local models only" },
  { name: "company", description: "recurring marketing and engineering jobs, questions answered by an operations agent" },
  { name: "proxmox", description: "daily health and weekly backup reports on a Proxmox VE cluster, read-only" },
  { name: "mock", description: "scripted agents, no model calls (try crew out)" },
];

/** A row for a run in a list; clicking opens it. */
export function runRow(ctx: Ctx, r: RunSummary, now = Date.now()): HTMLElement {
  const st = runState(r);
  return h(
    "button",
    { class: "run-row", title: r.run.goal, onclick: () => ctx.nav({ view: "run", run: r.run.id }) },
    h("span", { class: `pill tone-${st.tone}` }, st.live ? h("span", { class: "dot" }) : null, st.label),
    h("span", { class: "goal" }, firstLine(r.run.goal, 140) || r.run.id),
    st.needs > 0 ? h("span", { class: "badge", title: "Approvals and questions waiting for you" }, String(st.needs)) : null,
    h("span", { class: "muted small mono" }, r.run.id),
    h("span", { class: "muted small age", title: r.run.created_at }, ago(r.run.created_at, now)),
  );
}

const filters = [
  { label: "All", matches: (_r: RunSummary) => true },
  { label: "Live", matches: (r: RunSummary) => runState(r).live },
  { label: "Needs you", matches: (r: RunSummary) => !isTerminal(r.run.status) && runState(r).needs > 0 },
  { label: "Failed", matches: (r: RunSummary) => r.run.status === "failed" },
];

type ProjectState = { draft?: string; scene?: string };

export class ProjectView implements View {
  private team?: TeamInfo;
  private teamError = "";
  private files?: string[];
  private runsEl?: HTMLElement;
  private readonly search = h("input", {
    type: "search", placeholder: "Find a run", "aria-label": "Find a run by goal or ID",
  });
  private teamEl?: HTMLElement;
  private ta?: HTMLTextAreaElement;
  private startBtn?: HTMLButtonElement;
  private suggest?: HTMLElement;
  private matches: string[] = [];
  private sel = 0;
  private token?: { start: number; end: number; query: string };
  private starting = false;
  private selected = filters[0]!;
  private readonly filterButtons = filters.map((filter) =>
    h("button", {
      class: "run-filter",
      onclick: () => {
        this.selected = filter;
        this.renderRuns();
      },
    }, filter.label, h("span", {}, "–")));
  private readonly header = h("header", { class: "page-head horizon" });

  constructor(
    private readonly ctx: Ctx,
    private readonly repo: string,
  ) {}

  private get key(): string {
    return `project:${this.repo}`;
  }

  crumbs(): Crumb[] {
    return [{ label: baseName(this.repo), title: this.repo }];
  }

  actions(): Node[] {
    return [
      h("button", { class: "btn ghost small", onclick: () => this.ctx.nav({ view: "doctor", repo: this.repo }) }, icon("stethoscope"), "Check setup"),
      h("button", { class: "btn ghost small", onclick: () => this.ctx.nav({ view: "plugins", repo: this.repo }) }, icon("sparkles"), "Plugins"),
      h("button", { class: "btn ghost small", title: this.repo, onclick: () => void guard(() => app().OpenFolder(this.repo)) }, icon("folder"), "Open folder"),
    ];
  }

  mount(el: HTMLElement): void {
    const state = this.ctx.settings.pageState[this.key] as ProjectState | undefined;
    this.ta = h("textarea", {
      id: "goal",
      rows: 4,
      placeholder: "What are we building?",
      "aria-label": "Goal for a new run",
    });
    this.ta.value = state?.draft ?? "";
    const scene = scenePicker(state?.scene, (name) => this.saveState({ scene: name }));
    fill(this.header, scene, h("h1", {}, baseName(this.repo)),
      h("p", {}, h("span", { class: "path" }, icon("folder", "icon small"), this.repo)));
    this.suggest = h("div", { class: "suggest hidden", role: "listbox" });
    this.startBtn = h("button", { class: "btn primary", onclick: () => void this.start() });
    this.setStartLabel();
    this.teamEl = h("div", { class: "team-summary" }, h("p", { class: "muted" }, "Loading the team…"));
    this.runsEl = h("div", { class: "run-list" });
    fill(
      el,
      h(
        "div",
        { class: "workspace" },
        h("div", { class: "project-main" },
          this.header,
          h(
            "section",
            { class: "card compose-card" },
            h("label", { class: "prompt", for: "goal" }, "crew run"),
            h("div", { class: "compose-wrap" }, this.ta, this.suggest),
            h(
              "div",
              { class: "compose-foot" },
              h(
                "span",
                { class: "hint" },
                h("span", {}, h("kbd", {}, "@"), "Attach file"),
                h("span", { class: "optional" }, "You approve the plan before work starts"),
              ),
              h("span", { class: "grow" }),
              this.startBtn,
            ),
          ),
          h("section", { class: "history" },
            h("div", { class: "card-head history-head" },
              h("h2", {}, "Run history"),
              h("label", { class: "history-search" }, icon("search", "icon small"), this.search)),
            h("div", { class: "run-filters", role: "group", "aria-label": "Filter run history" }, this.filterButtons),
            this.runsEl),
        ),
        h("aside", { class: "inspector", "aria-label": "Project team" },
          h("div", { class: "card-head" }, h("h2", {}, "Agents"),
            h("button", { class: "btn ghost small", onclick: () => this.ctx.nav({ view: "team", repo: this.repo }) },
              icon("gear"), "Edit team")),
          this.teamEl),
      ),
    );
    this.search.addEventListener("input", () => this.renderRuns());
    this.ta.addEventListener("input", () => {
      this.saveDraft();
      void this.updateSuggest();
    });
    this.ta.addEventListener("keydown", (e) => this.onKey(e));
    this.ta.addEventListener("blur", () => setTimeout(() => this.hideSuggest(), 150));
    // A session: what is written above becomes the first message to the supervisor.
    const cleared = () => {
      if (this.ta) {
        this.ta.value = "";
      }
      this.saveDraft();
    };
    this.startBtn?.before(sessionButton(this.ctx, this.repo, () => this.ta?.value ?? "", cleared));
    this.renderRuns();
    void this.loadTeam();
    setTimeout(() => this.ta?.focus());
  }

  private setStartLabel(): void {
    if (!this.startBtn) return;
    const mac = this.ctx.info.platform === "darwin";
    this.startBtn.setAttribute("aria-keyshortcuts", mac ? "Meta+Enter" : "Control+Enter");
    fill(this.startBtn, "Start run", h("kbd", { class: "run-shortcut", "aria-hidden": "true" }, mac ? "⌘ ↵" : "Ctrl ↵"));
  }

  private saveState(patch: ProjectState): void {
    const previous = this.ctx.settings.pageState[this.key] as ProjectState | undefined;
    this.ctx.settings.pageState[this.key] = { ...previous, ...patch };
    this.ctx.saveSettings();
  }

  private saveDraft(): void {
    this.saveState({ draft: this.ta?.value ?? "" });
  }

  private async loadTeam(): Promise<void> {
    try {
      this.team = await this.ctx.client.team(this.repo);
      this.teamError = "";
    } catch (err) {
      this.teamError = (err as Error).message;
    }
    this.renderTeam();
  }

  private renderTeam(): void {
    const el = this.teamEl;
    if (!el) {
      return;
    }
    if (this.teamError) {
      fill(el, h("p", { class: "tone-bad" }, this.teamError));
      return;
    }
    const t = this.team;
    if (!t) {
      return;
    }
    if (!t.exists) {
      fill(
        el,
        h("p", {}, "This repository has no team file yet. A team file says which agents work on runs: their AIs, models and permissions."),
        h("h3", { class: "presets-head" }, "Build a team"),
        h("p", { class: "muted small" }, "Choose how the team spends tokens, then how many agents of each kind and each one's AI and model."),
        h(
          "div",
          { class: "presets" },
          BUILDER_PRESETS.map((p) =>
            h("button", { class: "choice", onclick: () => this.ctx.nav({ view: "build", repo: this.repo, preset: p.id }) }, h("span", { class: "label" }, p.title), h("span", { class: "desc" }, p.about)),
          ),
        ),
        h("h3", { class: "presets-head" }, "Or start from a ready-made team file"),
        h(
          "div",
          { class: "presets" },
          PRESETS.map((p) => h("button", { class: "choice", onclick: () => void guard(() => this.init(p.name)) }, h("span", { class: "label" }, p.name), h("span", { class: "desc" }, p.description))),
        ),
      );
      return;
    }
    const parts: Node[] = [];
    if (!t.valid || (t.problems?.length ?? 0) > 0) {
      parts.push(h("div", { class: "problems" }, icon("alert"), h("div", {}, h("strong", {}, "The team file has problems; runs cannot start until they are fixed:"), h("ul", {}, (t.problems ?? []).map((p) => h("li", {}, p))))));
    }
    const team = t.team;
    if (team) {
      const order = team.agent_order?.length ? team.agent_order : Object.keys(team.agents ?? {});
      parts.push(
        h(
          "div",
          { class: "agent-list" },
          order.map((name) => {
            const a = team.agents[name];
            if (!a) {
              return null;
            }
            const role = String(a.role ?? "");
            return h(
              "div",
              { class: "agent", title: `${name}: ${role} on ${a.backend}${a.model ? ` (${a.model})` : ""}` },
              h("span", { class: `role-avatar role-${role}`, "aria-hidden": "true" }, (name[0] ?? "?").toUpperCase()),
              h("span", { class: "who" }, h("strong", {}, name), h("span", {}, [a.backend, a.model].filter(Boolean).join(" · "))),
            );
          }),
        ),
      );
      const mode = String(team.execution?.mode ?? "");
      const setting = (key: string, value: string) =>
        h("div", {}, h("dt", {}, key), h("dd", {}, value || "—"));
      parts.push(h("section", { class: "configuration" },
        h("div", { class: "card-head" }, h("h2", {}, "Configuration")),
        h("dl", {},
          setting("Team file", t.path),
          setting("Data policy", String(team.data_policy ?? "")),
          setting("Execution", mode),
          mode === "container" && team.execution?.image ? setting("Image", String(team.execution.image)) : null)));
      if (mode === "local") {
        parts.push(
          h(
            "div",
            { class: "warning" },
            icon("alert"),
            h(
              "div",
              {},
              h("strong", {}, "No sandbox. "),
              "Agent commands run directly on this machine (execution.mode: local). ",
              h("button", { class: "link", onclick: () => this.ctx.nav({ view: "doctor", repo: this.repo }) }, "Check setup"),
              " shows how to run them in containers.",
            ),
          ),
        );
      }
    }
    fill(el, parts);
  }

  private async init(preset: string): Promise<void> {
    const res = await app().RunCrew(["init", "--preset", preset], this.repo);
    if (res.code !== 0) {
      throw new Error(res.output.trim() || "crew init failed");
    }
    toast(res.output.trim() || `Created team.yaml (preset ${preset})`, "good");
    await this.loadTeam();
  }

  private renderRuns(): void {
    if (!this.runsEl) {
      return;
    }
    const runs = this.ctx.store.runsOf(this.repo);
    const now = Date.now();
    this.filterButtons.forEach((button, i) => {
      const filter = filters[i]!;
      button.setAttribute("aria-pressed", String(filter === this.selected));
      button.lastElementChild!.textContent = this.ctx.store.loaded || runs.length
        ? String(runs.filter(filter.matches).length).padStart(2, "0") : "–";
    });
    if (runs.length === 0) {
      fill(this.runsEl, this.ctx.store.loaded ? empty("No runs yet. Describe a goal above to start one.") : h("p", { class: "muted" }, "Loading runs…"));
      return;
    }
    const query = this.search.value.trim().toLowerCase();
    const visible = runs.filter((r) => this.selected.matches(r) &&
      (!query || r.run.goal.toLowerCase().includes(query) || r.run.id.toLowerCase().includes(query)));
    fill(this.runsEl, visible.length ? visible.map((r) => runRow(this.ctx, r, now))
      : empty(query ? "No matching runs in this filter." : "No runs match this filter."));
  }

  changed(run: string | undefined): void {
    if (!run) {
      this.renderRuns();
    }
  }

  tick(): void {
    this.renderRuns();
  }

  private async start(): Promise<void> {
    const text = this.ta?.value.trim() ?? "";
    if (!text) {
      toast("Describe what the team should do first.");
      this.ta?.focus();
      return;
    }
    if (this.starting || !this.startBtn) {
      return;
    }
    if (this.team && (!this.team.exists || !this.team.valid)) {
      const ok = await confirm({
        title: this.team.exists ? "The team file has problems" : "No team file",
        detail: this.team.exists ? "crew will refuse to start the run until the team file is fixed. Try anyway?" : "crew needs a team file to start a run. Create one from a preset first, or try anyway to see crew's message.",
        ok: "Try anyway",
      });
      if (ok !== "ok") {
        return;
      }
    }
    this.starting = true;
    this.startBtn.disabled = true;
    this.startBtn.textContent = "Starting…";
    try {
      const res = await this.ctx.client.start(this.repo, text);
      if (this.ta) {
        this.ta.value = "";
      }
      this.saveDraft();
      const attached = res.documents.length ? ` Attached ${res.documents.join(", ")}.` : "";
      toast(`Started ${res.run_id} on ${res.branch}.${attached}`, "good", 6000);
      for (const w of res.warnings) {
        toast(`Warning: ${w}`, "bad");
      }
      await this.ctx.store.refreshRuns();
      void this.ctx.store.load(res.run_id);
      this.ctx.nav({ view: "run", run: res.run_id });
    } catch (err) {
      toast((err as Error).message, "bad");
    } finally {
      this.starting = false;
      if (this.startBtn) {
        this.startBtn.disabled = false;
        this.setStartLabel();
      }
    }
  }

  // ---- @path suggestions ------------------------------------------------------

  private onKey(e: KeyboardEvent): void {
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      void this.start();
      return;
    }
    if (this.suggest?.classList.contains("hidden") || this.matches.length === 0) {
      return;
    }
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      this.sel = (this.sel + (e.key === "ArrowDown" ? 1 : this.matches.length - 1)) % this.matches.length;
      this.drawSuggest();
    } else if (e.key === "Enter" || e.key === "Tab") {
      e.preventDefault();
      this.accept(this.matches[this.sel]);
    } else if (e.key === "Escape") {
      e.preventDefault();
      this.hideSuggest();
    }
  }

  private async updateSuggest(): Promise<void> {
    const ta = this.ta;
    if (!ta) {
      return;
    }
    const upto = ta.value.slice(0, ta.selectionStart ?? ta.value.length);
    const m = /(^|\s)@([^\s@"]*)$/.exec(upto);
    if (!m) {
      this.hideSuggest();
      return;
    }
    const start = upto.length - m[2].length - 1;
    this.token = { start, end: upto.length, query: m[2] };
    if (!this.files) {
      try {
        this.files = (await app().RepoFiles(this.repo)) ?? [];
      } catch {
        this.files = [];
      }
    }
    this.matches = matchFiles(this.files, m[2]);
    this.sel = 0;
    this.drawSuggest();
  }

  private drawSuggest(): void {
    if (!this.suggest) {
      return;
    }
    if (this.matches.length === 0) {
      this.hideSuggest();
      return;
    }
    fill(
      this.suggest,
      this.matches.map((f, i) =>
        h("div", { class: `item${i === this.sel ? " sel" : ""}`, role: "option", onmousedown: (e: MouseEvent) => (e.preventDefault(), this.accept(f)) }, h("span", { class: "mono" }, f)),
      ),
    );
    this.suggest.classList.remove("hidden");
  }

  private hideSuggest(): void {
    this.suggest?.classList.add("hidden");
    this.matches = [];
  }

  private accept(file: string): void {
    const ta = this.ta;
    const tok = this.token;
    if (!ta || !tok) {
      return;
    }
    const ref = /\s/.test(file) ? `@"${file}" ` : `@${file} `;
    ta.value = ta.value.slice(0, tok.start) + ref + ta.value.slice(tok.end);
    const caret = tok.start + ref.length;
    ta.setSelectionRange(caret, caret);
    this.hideSuggest();
    this.saveDraft();
    ta.focus();
  }

  dispose(): void {
    this.hideSuggest();
  }
}

/**
 * Asks which preset to create team.yaml from: a builder preset, as
 * "build:<id>" (open the builder with it), or a ready-made file's name.
 */
export function pickPreset(hint = ""): Promise<string | undefined> {
  return choose(
    "Create team.yaml",
    [
      ...BUILDER_PRESETS.map((p) => ({ label: `Build a team: ${p.title}`, description: p.about, value: `build:${p.id}` })),
      ...PRESETS.map((p) => ({ label: p.name, description: p.description, value: p.name })),
    ],
    hint,
  );
}
