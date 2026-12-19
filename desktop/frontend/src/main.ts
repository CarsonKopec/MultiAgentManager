// The app shell: the sidebar (what needs you, projects and their runs), the
// bar above the current view, routing and settings.

import { approvalLabel, firstLine, isTerminal } from "../../../editors/vscode/src/model";
import * as act from "./actions";
import { app, asError, type AppInfo } from "./bridge";
import { CrewClient } from "./client";
import { DEFAULT_SETTINGS, type Ctx, type Route, type Settings, type View, routeKey } from "./context";
import { newPending, pendingKey } from "./notify";
import { baseName, pathKey, setPlatform } from "./paths";
import { pickRepo, placeButton, placeLabel, syncServerProjects } from "./servers";
import { startSession } from "./session";
import { runState } from "./status";
import { Store } from "./store";
import { initTheme, pickTheme } from "./theme";
import { windowControls } from "./titlebar";
import { Updates } from "./updates";
import { fill, guard, h, icon, quickOpen, toast, toastArea, wordmark } from "./ui";
import { DocView } from "./views/doc";
import { DoctorView } from "./views/doctor";
import { PluginsView } from "./views/plugins";
import { ProjectView } from "./views/project";
import { RunView } from "./views/run";
import { SETTINGS_SECTIONS, SettingsView } from "./views/settings";
import { BuilderView } from "./views/builder";
import { TeamView } from "./views/team";
import { WelcomeView } from "./views/welcome";

const RUNS_PER_PROJECT = 6;

/**
 * A project in the sidebar. Redraws refill its parts but keep these
 * elements, so opening or closing it can transition and its twisty keeps
 * keyboard focus.
 */
interface ProjectParts {
  el: HTMLElement;
  row: HTMLElement;
  twisty: HTMLButtonElement;
  /** Holds the run list; its height and the list's opacity transition. */
  body: HTMLElement;
  runs: HTMLElement;
}

class Shell implements Ctx {
  store: Store;
  client: CrewClient;
  info: AppInfo;
  settings: Settings;
  updates: Updates;

  private route: Route = { view: "welcome" };
  private view?: View;
  private history: Route[] = [];
  private saveTimer?: ReturnType<typeof setTimeout>;
  private sideTimer?: ReturnType<typeof setTimeout>;
  private seenPending?: Set<string>;
  private version = "";
  private expanded = new Set<string>();
  private readonly projectParts = new Map<string, ProjectParts>();
  private needsEl?: HTMLElement;

  private readonly side = h("nav", { class: "side-scroll", "aria-label": "Projects and runs" });
  private readonly projectList = h("div", { class: "project-list" });
  private readonly projectsSection = h(
    "div",
    { class: "side-section" },
    h("div", { class: "side-title" }, "Projects", h("span", { class: "grow" }), h("button", { class: "icon-btn small", title: "Add a repository", onclick: () => this.pickProject() }, icon("plus", "icon small"))),
    this.projectList,
  );
  private readonly status = h("div", { class: "side-status" });
  /** A newer release, beside the connection status; kept across status redraws. */
  private readonly updateSlot = h("span", { class: "update-slot" });
  private readonly crumbsEl = h("div", { class: "crumbs" });
  private readonly actionsEl = h("div", { class: "bar-actions" });
  private readonly backBtn = h("button", { class: "icon-btn", title: "Back (Alt+Left)", onclick: () => this.back() }, icon("back"));
  private readonly viewEl = h("div", { class: "view" });

  constructor(info: AppInfo, settings: Settings) {
    this.info = info;
    this.settings = settings;
    this.client = new CrewClient();
    this.store = new Store(this.client, () => this.settings.projects, (line) => console.warn(line));
    this.store.onChange((run) => this.onStoreChange(run));
    this.client.on("exit", (msg) => this.drawStatus(msg));
    this.updates = new Updates(this);
    this.updates.onChange(() => this.drawUpdate());
    this.side.append(this.projectsSection);
  }

  // ---- layout ---------------------------------------------------------------

  mount(root: HTMLElement, controls?: HTMLElement): void {
    fill(
      root,
      h(
        "aside",
        { class: "sidebar" },
        h(
          "div",
          { class: "side-head" },
          h("button", { class: "brand", title: "Welcome", onclick: () => this.nav({ view: "welcome" }) }, wordmark()),
          h("span", { class: "grow" }),
          h("button", { class: "icon-btn", title: "Color theme", "aria-label": "Color theme", "aria-haspopup": "dialog", onclick: () => pickTheme(this) }, icon("palette")),
          h("button", { class: "icon-btn", title: "Refresh (F5)", onclick: () => void this.refresh() }, icon("refresh")),
          h("button", { class: "icon-btn", title: `Settings (${this.info.platform === "darwin" ? "⌘," : "Ctrl+,"})`, "aria-label": "Settings", onclick: () => this.nav({ view: "settings" }) }, icon("gear")),
        ),
        h("button", { class: "jump", onclick: () => void this.jump() }, icon("search"), "Quick open", h("span", { class: "grow" }), h("kbd", {}, this.info.platform === "darwin" ? "⌘ K" : "Ctrl K")),
        this.side,
        h("button", { class: "add-project", onclick: () => this.pickProject() }, icon("plus"), "Add repository"),
        // Toasts sit here, clear of the page and its message box. Sidebar
        // redraws refill the parts around it, never this.
        toastArea(),
        this.status,
      ),
      h("section", { class: "content" },
        h("header", { class: "bar" }, this.backBtn, this.crumbsEl, h("span", { class: "grow" }), this.actionsEl, controls),
        this.viewEl),
    );
    document.addEventListener("keydown", (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        void this.jump();
      } else if ((e.ctrlKey || e.metaKey) && e.key === ",") {
        e.preventDefault();
        if (!document.querySelector(".overlay")) {
          this.nav({ view: "settings" });
        }
      } else if (e.key === "F5" || ((e.ctrlKey || e.metaKey) && e.key === "r")) {
        e.preventDefault();
        void this.refresh();
      } else if ((e.altKey && e.key === "ArrowLeft") || ((e.metaKey || e.ctrlKey) && e.key === "[")) {
        e.preventDefault();
        this.back();
      }
    });
    // Mouse back buttons.
    window.addEventListener("mouseup", (e) => {
      if (e.button === 3) {
        this.back();
      }
    });
    this.drawSidebar();
    this.drawStatus();
  }

  // ---- navigation -------------------------------------------------------------

  nav(route: Route, replace = false): void {
    if (!replace && this.view && routeKey(route) !== routeKey(this.route)) {
      this.history.push(this.route);
      if (this.history.length > 50) {
        this.history.shift();
      }
    }
    this.show(route);
  }

  back(): void {
    const prev = this.history.pop();
    if (prev) {
      this.show(prev);
    }
  }

  private show(route: Route): void {
    this.view?.dispose();
    this.route = route;
    this.viewEl.replaceChildren();
    this.viewEl.className = `view view-${route.view}`;
    switch (route.view) {
      case "welcome":
        this.view = new WelcomeView(this, () => this.pickProject());
        break;
      case "project":
        this.expanded.add(pathKey(route.repo));
        this.view = new ProjectView(this, route.repo);
        break;
      case "run":
        this.view = new RunView(this, route.run, route.compose);
        break;
      case "team":
        this.view = new TeamView(this, route.repo, route.file, route.section);
        break;
      case "build":
        this.view = new BuilderView(this, route.repo, route.preset);
        break;
      case "doc":
        this.view = new DocView(this, route.run, route.kind, route.id);
        break;
      case "doctor":
        this.view = new DoctorView(this, route.repo);
        break;
      case "plugins":
        this.view = new PluginsView(this, route.repo);
        break;
      case "settings":
        this.view = new SettingsView(this, route.section);
        break;
    }
    this.view.mount(this.viewEl);
    this.refreshBar();
    this.drawSidebar();
    if (route.view !== "doc") {
      this.settings.last = route;
      this.saveSettings();
    }
  }

  refreshBar(): void {
    const v = this.view;
    if (!v) {
      return;
    }
    const crumbs = v.crumbs();
    fill(
      this.crumbsEl,
      crumbs.map((c, i) => [
        i > 0 ? h("span", { class: "sep" }, "›") : null,
        c.route ? h("button", { class: "crumb link", title: c.title ?? "", onclick: () => this.nav(c.route!) }, c.label) : h("span", { class: "crumb", title: c.title ?? "" }, c.label),
      ]),
    );
    fill(this.actionsEl, (v.actions?.() ?? []).map(labelled));
    this.backBtn.disabled = this.history.length === 0;
    void app().SetTitle(this.title(crumbs.map((c) => c.label)));
  }

  private title(parts: string[]): string {
    const n = this.store.pending().length;
    const t = parts.length ? `${parts[parts.length - 1]} · crew` : "crew";
    return n > 0 ? `(${n}) ${t}` : t;
  }

  // ---- projects -----------------------------------------------------------------

  projects(): string[] {
    const hidden = new Set(this.settings.hidden.map((p) => pathKey(p)));
    const seen = new Map<string, string>();
    for (const p of this.settings.projects) {
      seen.set(pathKey(p), p);
    }
    for (const r of this.store.runs) {
      const k = pathKey(r.run.repo_path);
      if (!seen.has(k) && !hidden.has(k)) {
        seen.set(k, r.run.repo_path);
      }
    }
    // Most recently active first; projects without runs at the end.
    const last = (p: string) => this.store.runsOf(p)[0]?.run.created_at ?? "";
    return [...seen.values()].sort((a, b) => last(b).localeCompare(last(a)) || baseName(a).localeCompare(baseName(b)));
  }

  addProject(repo: string): void {
    const k = pathKey(repo);
    if (!this.settings.projects.some((p) => pathKey(p) === k)) {
      this.settings.projects.push(repo);
    }
    this.settings.hidden = this.settings.hidden.filter((p) => pathKey(p) !== k);
    this.saveSettings();
    this.nav({ view: "project", repo });
    void this.store.refreshRuns();
  }

  removeProject(repo: string): void {
    const k = pathKey(repo);
    this.settings.projects = this.settings.projects.filter((p) => pathKey(p) !== k);
    if (!this.settings.hidden.some((p) => pathKey(p) === k)) {
      this.settings.hidden.push(repo);
    }
    this.saveSettings();
    if ((this.route.view === "project" || this.route.view === "team" || this.route.view === "build") && pathKey(this.route.repo) === k) {
      this.nav(this.projects()[0] ? { view: "project", repo: this.projects()[0] } : { view: "welcome" }, true);
    }
    this.drawSidebar();
    toast(`Removed ${baseName(repo)} from the sidebar. Its runs are untouched; add it again any time.`);
  }

  restoreProject(repo: string): void {
    const k = pathKey(repo);
    this.settings.hidden = this.settings.hidden.filter((p) => pathKey(p) !== k);
    if (!this.settings.projects.some((p) => pathKey(p) === k)) {
      this.settings.projects.push(repo);
    }
    this.saveSettings();
    this.drawSidebar();
  }

  crewVersion(): string {
    return this.version;
  }

  private pickProject(): void {
    void guard(async () => {
      const repo = await pickRepo(this);
      if (repo) {
        this.addProject(repo);
      }
    }).catch((err) => toast(asError(err).message, "bad"));
  }

  // ---- sidebar ------------------------------------------------------------------

  private async jump(): Promise<void> {
    if (document.querySelector(".overlay")) return;
    const entries = [
      { label: "Add a repository", detail: "Action", value: () => this.pickProject() },
      { label: "Color theme", detail: "Appearance", value: () => pickTheme(this) },
      { label: "Check setup", detail: "Action", value: () => this.nav({ view: "doctor", repo: this.currentRepo() }) },
      { label: "Plugins", detail: "Add-ons for your teams", value: () => this.nav({ view: "plugins", repo: this.currentRepo() }) },
      { label: "Settings", detail: "App", value: () => this.nav({ view: "settings" }) },
      ...SETTINGS_SECTIONS.map((sec) => ({ label: sec.title, detail: "Settings", value: () => this.nav({ view: "settings", section: sec.id }) })),
    ];
    const projects = this.projects();
    for (const repo of projects) {
      entries.push({ label: baseName(repo), detail: repo, value: () => this.nav({ view: "project", repo }) });
    }
    for (const repo of projects) {
      for (const { run } of this.store.runsOf(repo)) {
        entries.push({ label: firstLine(run.goal, 100) || run.id, detail: baseName(repo) + " / " + run.id,
          value: () => this.nav({ view: "run", run: run.id }) });
      }
    }
    const open = await quickOpen(entries);
    open?.();
  }

  private scheduleSidebar(): void {
    if (this.sideTimer) {
      return;
    }
    this.sideTimer = setTimeout(() => {
      this.sideTimer = undefined;
      this.drawSidebar();
    }, 150);
  }

  private drawSidebar(): void {
    const now = Date.now();
    const pending = this.store.pending();
    const current = this.route.view === "run" || this.route.view === "doc" ? this.route.run : "";
    const currentRepo = this.route.view === "project" || this.route.view === "team" || this.route.view === "build" ? pathKey(this.route.repo) : "";
    // Projects move only when their order changes; put focus back on one that moved.
    const focused = document.activeElement;

    this.needsEl?.remove();
    this.needsEl = undefined;
    if (pending.length > 0) {
      this.needsEl = h(
        "div",
        { class: "side-section needs" },
        h("div", { class: "side-title" }, icon("bell", "icon small"), "Needs you", h("span", { class: "badge" }, String(pending.length))),
        pending.map((p) => {
          const s = this.store.summary(p.run);
          const label = p.approval ? approvalLabel(p.approval) : `${p.question?.asker ?? "An agent"} asks: ${firstLine(p.question?.text ?? "", 80)}`;
          return h(
            "div",
            { class: "need" },
            h("button", { class: "need-main", title: s?.run.goal ?? p.run, onclick: () => this.nav({ view: "run", run: p.run }) }, h("span", { class: "need-label" }, label), h("span", { class: "muted small" }, firstLine(s?.run.goal ?? p.run, 50))),
            h(
              "div",
              { class: "need-actions" },
              p.approval
                ? [
                    h("button", { class: "btn primary tiny", onclick: () => void guard(() => act.approve(this, p.run, p.approval!.id)) }, "Approve…"),
                    h("button", { class: "btn ghost tiny", onclick: () => void guard(() => act.reject(this, p.run, p.approval!.id)) }, "Reject…"),
                  ]
                : h("button", { class: "btn primary tiny", onclick: () => void guard(() => act.reply(this, p.run, p.question!.id)) }, "Reply…"),
            ),
          );
        }),
      );
      this.side.insertBefore(this.needsEl, this.projectsSection);
    }

    const projects = this.projects();
    const keys = new Set(projects.map((repo) => pathKey(repo)));
    for (const k of [...this.projectParts.keys()]) {
      if (!keys.has(k)) {
        this.projectParts.delete(k);
      }
    }
    place(
      this.projectList,
      projects.length === 0
        ? [h("p", { class: "muted small pad" }, this.store.loaded ? "No repositories yet. Add one to start a run." : "Loading…")]
        : projects.map((repo) => this.drawProject(repo, current, currentRepo, now)),
    );
    if (focused instanceof HTMLElement && focused !== document.activeElement && focused.isConnected && this.side.contains(focused)) {
      focused.focus({ preventScroll: true });
    }
  }

  /** Draws a project's row and run list into its lasting elements. */
  private drawProject(repo: string, current: string, currentRepo: string, now: number): HTMLElement {
    const k = pathKey(repo);
    let p = this.projectParts.get(k);
    if (!p) {
      const twisty = h("button", { class: "twisty", onclick: () => this.toggle(k) }, icon("chevron", "icon small"));
      const runs = h("div", { class: "project-runs" });
      const body = h("div", { class: "project-body" }, h("div", { class: "project-clip" }, runs));
      const row = h("div", { class: "project-row" }, twisty);
      p = { el: h("div", { class: "project" }, row, body), row, twisty, body, runs };
      this.projectParts.set(k, p);
    }
    const runs = this.store.runsOf(repo);
    const needs = runs.reduce((n, r) => n + (isTerminal(r.run.status) ? 0 : runState(r).needs), 0);
    const active = runs.filter((r) => !isTerminal(r.run.status)).length;
    const shown = this.expanded.has(k) ? runs : runs.slice(0, RUNS_PER_PROJECT);
    this.setOpen(p, !this.settings.collapsed.includes(k));
    p.row.classList.toggle("current", currentRepo === k);
    // Everything after the twisty is new; the twisty stays, focus and all.
    while (p.twisty.nextSibling) {
      p.twisty.nextSibling.remove();
    }
    p.row.append(
      h(
        "button",
        { class: "project-name", title: repo, onclick: () => this.nav({ view: "project", repo }) },
        icon("folder", "icon small"),
        h("span", { class: "label" }, baseName(repo)),
      ),
    );
    if (needs > 0) {
      p.row.append(h("span", { class: "badge", title: "Approvals and questions waiting for you" }, String(needs)));
    } else if (active > 0) {
      p.row.append(h("span", { class: "count", title: "Active runs" }, String(active)));
    }
    p.row.append(h("button", { class: "icon-btn small reveal", title: "Remove from the sidebar", onclick: () => this.removeProject(repo) }, icon("x", "icon small")));
    // A closed project keeps its list, out of sight and out of the tab
    // order, so opening it again can show it growing back.
    fill(
      p.runs,
      shown.map((r) => {
        const st = runState(r);
        return h(
          "button",
          { class: `side-run${current === r.run.id ? " current" : ""}`, title: `${r.run.goal}\n${r.run.id} · ${st.label}`, onclick: () => this.nav({ view: "run", run: r.run.id }) },
          h("span", { class: `dot tone-${st.tone}${st.live ? " live" : ""}` }),
          h("span", { class: "side-run-goal" }, firstLine(r.run.goal, 60) || r.run.id),
          st.needs > 0 && !isTerminal(r.run.status) ? h("span", { class: "badge" }, String(st.needs)) : h("span", { class: "muted tiny" }, shortAgo(r.run.created_at, now)),
        );
      }),
      runs.length > shown.length ? h("button", { class: "side-more", onclick: () => (this.expanded.add(k), this.drawSidebar()) }, `${runs.length - shown.length} more…`) : null,
      h("button", { class: "side-new", onclick: () => this.nav({ view: "project", repo }) }, icon("plus", "icon small"), "New run"),
      h("button", { class: "side-new", title: "Talk with the team's supervisor", onclick: () => void guard(() => startSession(this, repo)) }, icon("users", "icon small"), "New session"),
    );
    return p.el;
  }

  /**
   * Opens or closes a project's run list. Only toggle() changes whether a
   * project is open, so only the user's click or key moves it; a redraw sets
   * the state it already has and leaves any motion under way alone.
   */
  private setOpen(p: ProjectParts, open: boolean): void {
    p.el.classList.toggle("open", open);
    p.body.inert = !open;
    p.twisty.title = open ? "Collapse" : "Expand";
    p.twisty.setAttribute("aria-expanded", String(open));
  }

  /** The twisty's click or Enter/Space: each one flips the project, so quick repeats end where the last one asked. */
  private toggle(k: string): void {
    const c = this.settings.collapsed;
    this.settings.collapsed = c.includes(k) ? c.filter((x) => x !== k) : [...c, k];
    this.saveSettings();
    const p = this.projectParts.get(k);
    if (p) {
      this.setOpen(p, !this.settings.collapsed.includes(k));
    }
    this.drawSidebar();
  }

  private drawStatus(problem = ""): void {
    const err = problem || this.info.crew_error || this.store.error;
    fill(
      this.status,
      h("span", { class: `dot ${err ? "tone-bad" : this.version ? "tone-good" : "tone-dim"}` }),
      h("span", { class: "status-text", title: err || this.info.crew }, err ? firstLine(err, 60) : this.version ? `crew ${this.version}${placeLabel(this)}` : "connecting…"),
      h("span", { class: "grow" }),
      this.updateSlot,
      placeButton(this),
      h("button", { class: "icon-btn small", title: "Check setup", onclick: () => this.nav({ view: "doctor", repo: this.currentRepo() }) }, icon("stethoscope", "icon small")),
    );
  }

  private drawUpdate(): void {
    const u = this.updates;
    const i = u.info;
    if (i?.installed) {
      fill(
        this.updateSlot,
        h("button", { class: "update-pill", title: `crew ${i.latest} is installed; restart the app to use it`, onclick: () => void u.restart() }, icon("refresh", "icon small"), "Restart"),
      );
    } else if (i?.newer) {
      fill(
        this.updateSlot,
        h(
          "button",
          { class: "update-pill", title: `crew ${i.latest} is available`, onclick: () => this.nav({ view: "settings", section: "updates" }) },
          icon("download", "icon small"),
          u.installing ? `${Math.round(u.progress * 100)}%` : "Update",
        ),
      );
    } else {
      fill(this.updateSlot);
    }
  }

  private currentRepo(): string | undefined {
    const r = this.route;
    if (r.view === "project" || r.view === "team" || r.view === "build") {
      return r.repo;
    }
    if (r.view === "run" || r.view === "doc") {
      return this.store.summary(r.run)?.run.repo_path;
    }
    return undefined;
  }

  // ---- updates ------------------------------------------------------------------

  private onStoreChange(run: string | undefined): void {
    this.view?.changed?.(run);
    this.scheduleSidebar();
    if (!run) {
      this.drawStatus();
      this.refreshBar();
      if (this.route.view === "welcome" && this.projects().length > 0 && !this.info.crew_error) {
        this.nav({ view: "project", repo: this.projects()[0] }, true);
      }
    }
    this.checkPending();
  }

  /** Notifies about decisions that appeared since the last look. */
  private checkPending(): void {
    if (!this.store.loaded) {
      return;
    }
    const pending = this.store.pending();
    const keys = new Set(pending.map(pendingKey));
    if (this.seenPending === undefined) {
      this.seenPending = keys;
      return;
    }
    const fresh = newPending(pending, this.seenPending);
    this.seenPending = keys;
    if (fresh.length === 0 || !this.settings.notifications || !this.info.notify || document.hasFocus()) {
      return;
    }
    for (const p of fresh.slice(0, 3)) {
      const s = this.store.summary(p.run);
      const title = p.approval ? approvalLabel(p.approval) : `${p.question?.asker ?? "An agent"} has a question`;
      const body = p.question ? firstLine(p.question.text, 160) : firstLine(s?.run.goal ?? p.run, 160);
      void app().Notify(pendingKey(p), title, body, p.run).catch(() => undefined);
    }
  }

  async refresh(): Promise<void> {
    await this.store.refreshRuns();
    const r = this.route;
    if (r.view === "run" || r.view === "doc") {
      await this.store.load(r.run);
    }
  }

  async connect(): Promise<void> {
    try {
      const v = await this.client.version();
      this.version = v.version;
      if (v.api !== 1) {
        toast(`crew speaks editor API ${v.api}; this app speaks 1. Update ${v.api > 1 ? "the app" : "crew"}.`, "bad", 10000);
      }
    } catch (err) {
      this.drawStatus((err as Error).message);
    }
    this.drawStatus();
  }

  // ---- settings -----------------------------------------------------------------

  saveSettings(): void {
    clearTimeout(this.saveTimer);
    this.saveTimer = setTimeout(() => {
      // Keep page state for runs that still exist, at most 80 entries.
      const known = new Set(this.store.runs.map((r) => `run:${r.run.id}`));
      const entries = Object.entries(this.settings.pageState).filter(([k]) => !k.startsWith("run:") || known.size === 0 || known.has(k));
      this.settings.pageState = Object.fromEntries(entries.slice(-80));
      void app().SaveSettings(JSON.stringify(this.settings)).catch((err) => console.warn(asError(err).message));
    }, 500);
  }

  tick(): void {
    this.view?.tick?.();
    this.scheduleSidebar();
  }
}

/**
 * Makes parent's children exactly these, in order, moving only the ones out
 * of place: the rest stay put, so their transitions run on and focus stays.
 */
function place(parent: Element, children: Element[]): void {
  const keep = new Set<Node>(children);
  for (const c of [...parent.childNodes]) {
    if (!keep.has(c)) {
      c.remove();
    }
  }
  children.forEach((c, i) => {
    const at = parent.children[i];
    if (at !== c) {
      parent.insertBefore(c, at ?? null);
    }
  });
}

function shortAgo(iso: string, now: number): string {
  const s = Math.max(0, (now - new Date(iso).getTime()) / 1000);
  if (s < 60) {
    return "now";
  }
  if (s < 3600) {
    return `${Math.floor(s / 60)}m`;
  }
  if (s < 86400) {
    return `${Math.floor(s / 3600)}h`;
  }
  return `${Math.floor(s / 86400)}d`;
}

// labelled puts a top-bar button's text in a span, so a narrow window can
// show the icon alone; the text stays as its accessible name and tooltip.
function labelled(node: Node): Node {
  if (!(node instanceof HTMLElement)) {
    return node;
  }
  for (const child of [...node.childNodes]) {
    const text = child.nodeType === Node.TEXT_NODE ? (child.textContent ?? "").trim() : "";
    if (text) {
      child.replaceWith(h("span", { class: "label" }, text));
      node.setAttribute("aria-label", text);
      node.title ||= text;
    }
  }
  return node;
}

function loadSettings(raw: string): Settings {
  try {
    const s = JSON.parse(raw) as Partial<Settings>;
    return { ...DEFAULT_SETTINGS, ...s, pageState: s.pageState ?? {}, projects: s.projects ?? [], hidden: s.hidden ?? [], collapsed: s.collapsed ?? [] };
  } catch {
    return { ...DEFAULT_SETTINGS };
  }
}

async function main(): Promise<void> {
  const root = document.getElementById("app");
  if (!root) {
    return;
  }
  // Keep the window usable while connecting and if startup fails.
  const controls = windowControls();
  if (controls) root.prepend(h("header", { class: "bar startup-bar" }, wordmark(), h("span", { class: "grow" }), controls));
  let info: AppInfo;
  let settings: Settings;
  try {
    [info, settings] = await Promise.all([app().Info(), app().LoadSettings().then(loadSettings)]);
  } catch (err) {
    root.querySelector(".boot")?.replaceWith(h("div", { class: "page" }, h("h1", {}, "crew could not start"), h("p", { class: "tone-bad" }, asError(err).message)));
    return;
  }
  setPlatform(info.platform);
  initTheme(settings);
  document.documentElement.dataset.platform = info.platform;
  // The system backdrop (Mica, vibrancy) shows only through the native
  // window, not when the page is opened in a browser from wails dev.
  const native = location.protocol === "wails:" || location.hostname === "wails.localhost";
  document.documentElement.classList.toggle("backdrop", info.backdrop && native);
  const shell = new Shell(info, settings);
  shell.mount(root, controls);
  window.runtime?.EventsOn("crew:open-run", (run) => shell.nav({ view: "run", run: String(run) }));
  // Start where the app was left, or on a project, or the welcome screen.
  const last = settings.last;
  if (info.crew_error) {
    shell.nav({ view: "welcome" }, true);
  } else if (last && last.view !== "welcome" && last.view !== "doc") {
    shell.nav(last, true);
  } else if (settings.projects[0]) {
    shell.nav({ view: "project", repo: settings.projects[0] }, true);
  } else {
    shell.nav({ view: "welcome" }, true);
  }
  if (!info.crew_error) {
    await shell.connect();
    await syncServerProjects(shell);
    await shell.store.refreshRuns();
  }
  // Keep the list fresh: runs started elsewhere, runners that stopped.
  setInterval(() => {
    if (!document.hidden && !info.crew_error) {
      void shell.store.refreshRuns();
    }
  }, 15_000);
  setInterval(() => shell.tick(), 30_000);
  shell.updates.start();
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) {
      void shell.refresh();
    }
  });
}

void main();
