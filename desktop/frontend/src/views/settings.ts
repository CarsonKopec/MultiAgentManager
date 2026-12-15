// The app's settings: how it looks and notifies, where crew runs, the
// projects in the sidebar, the keys crew keeps, the MCP servers every project
// gets, updates, and which app and crew these are. Each section saves as you
// change it; there is no Save button.

import type { MCPServer, TeamInfo } from "../../../../editors/vscode/src/model";
import { app, asError, type ServersState } from "../bridge";
import type { Crumb, Ctx, View } from "../context";
import { renderMarkdown, safeHref } from "../markdown";
import { baseName } from "../paths";
import { addServer, chooseLink, forgetServer, pickRepo, useServer } from "../servers";
import { applyTheme, resolveTheme, themes } from "../theme";
import { fill, guard, h, icon, showOutput, toast } from "../ui";
import { KeysCard } from "./keys";
import { GLOBAL_TOOLS } from "./team";

/** The page's sections, in order; a route's section names one. */
export const SETTINGS_SECTIONS = [
  { id: "appearance", title: "Appearance" },
  { id: "notifications", title: "Notifications" },
  { id: "servers", title: "Where crew runs" },
  { id: "projects", title: "Projects" },
  { id: "keys", title: "API keys" },
  { id: "tools", title: "Servers for every project" },
  { id: "updates", title: "Updates" },
  { id: "about", title: "About" },
] as const;

const LIGHT = "(prefers-color-scheme: light)";

export class SettingsView implements View {
  private scroller?: HTMLElement;
  private readonly links = new Map<string, HTMLButtonElement>();
  private readonly sections = new Map<string, HTMLElement>();
  private readonly onScroll = () => this.spy();
  private spyQueued = false;
  private offUpdates?: () => void;
  /** Whether "What's new" is open; redraws (download progress) keep it so. */
  private notesOpen = false;

  constructor(
    private readonly ctx: Ctx,
    private readonly start = "",
  ) {}

  crumbs(): Crumb[] {
    return [{ label: "Settings" }];
  }

  mount(el: HTMLElement): void {
    this.scroller = el;
    const nav = h(
      "nav",
      { class: "settings-side", "aria-label": "Settings sections" },
      SETTINGS_SECTIONS.map((s) => {
        const b = h("button", { class: "settings-link", onclick: () => this.jump(s.id, true) }, s.title);
        this.links.set(s.id, b);
        return b;
      }),
    );
    const keys = new KeysCard(this.ctx, "", () => undefined);
    keys.el.id = "settings-keys";
    keys.el.classList.add("settings-section");
    this.sections.set("keys", keys.el);
    fill(
      el,
      h(
        "div",
        { class: "page settings-page" },
        h("header", { class: "page-head" }, h("h1", {}, "Settings"), h("p", { class: "muted" }, "How the app looks and notifies you, where crew runs, and what every project shares. Changes apply as you make them.")),
        h(
          "div",
          { class: "settings-grid" },
          nav,
          h(
            "div",
            { class: "settings-main" },
            this.appearance(),
            this.notifications(),
            this.servers(),
            this.projects(),
            keys.el,
            this.tools(),
            this.updates(),
            this.about(),
          ),
        ),
      ),
    );
    void keys.load();
    el.addEventListener("scroll", this.onScroll, { passive: true });
    if (this.start) {
      requestAnimationFrame(() => this.jump(this.start, false));
    }
    this.spy();
  }

  dispose(): void {
    this.scroller?.removeEventListener("scroll", this.onScroll);
    this.offUpdates?.();
  }

  // ---- layout -------------------------------------------------------------------

  private section(id: string, title: string, intro: string, ...body: (Node | null)[]): HTMLElement {
    const el = h(
      "section",
      { class: "card settings-section", id: `settings-${id}`, "aria-labelledby": `settings-${id}-title` },
      h("div", { class: "card-head" }, h("h2", { id: `settings-${id}-title` }, title)),
      intro ? h("p", { class: "muted section-intro" }, intro) : null,
      ...body,
    );
    this.sections.set(id, el);
    return el;
  }

  /** A setting's row: what it is, and its control or actions at the end. */
  private row(title: string, detail: string | Node | null, ...end: (Node | null)[]): HTMLElement {
    return h(
      "div",
      { class: "setting-row" },
      h("div", { class: "setting-text" }, h("strong", {}, title), detail ? (typeof detail === "string" ? h("p", {}, detail) : detail) : null),
      h("div", { class: "setting-end" }, ...end),
    );
  }

  private jump(id: string, smooth: boolean): void {
    const el = this.sections.get(id);
    if (!el) {
      return;
    }
    el.scrollIntoView({ block: "start", behavior: smooth ? "smooth" : "auto" });
    el.classList.remove("flash");
    void el.offsetWidth;
    el.classList.add("flash");
  }

  /** Marks the link of the section at the top of the page. */
  private spy(): void {
    if (this.spyQueued) {
      return;
    }
    this.spyQueued = true;
    requestAnimationFrame(() => {
      this.spyQueued = false;
      const box = this.scroller;
      if (!box) {
        return;
      }
      const top = box.getBoundingClientRect().top;
      let cur: string = SETTINGS_SECTIONS[0].id;
      for (const s of SETTINGS_SECTIONS) {
        const el = this.sections.get(s.id);
        if (el && el.getBoundingClientRect().top - top <= 120) {
          cur = s.id;
        }
      }
      if (box.scrollTop + box.clientHeight >= box.scrollHeight - 4) {
        cur = SETTINGS_SECTIONS[SETTINGS_SECTIONS.length - 1].id;
      }
      for (const [id, b] of this.links) {
        b.classList.toggle("current", id === cur);
        if (id === cur) {
          b.setAttribute("aria-current", "true");
        } else {
          b.removeAttribute("aria-current");
        }
      }
    });
  }

  // ---- sections -----------------------------------------------------------------

  private appearance(): HTMLElement {
    const light = matchMedia(LIGHT).matches;
    const grid = h(
      "div",
      { class: "theme-grid", role: "radiogroup", "aria-label": "Color theme" },
      themes.map((name) => {
        const input = h("input", { type: "radio", name: "settings-theme", value: name, checked: (this.ctx.settings.theme ?? "System") === name });
        input.addEventListener("change", () => {
          this.ctx.settings.theme = name;
          applyTheme(name);
          this.ctx.saveSettings();
        });
        return h(
          "label",
          { class: "theme-card" },
          input,
          h("span", { class: "swatch", "data-theme": resolveTheme(name, light), "aria-hidden": "true" }),
          h("span", { class: "theme-name" }, name === "System" ? `Follow system (${resolveTheme("System", light)})` : name),
        );
      }),
    );
    return this.section("appearance", "Appearance", "The app's colors. The run dashboards and team settings follow them.", grid);
  }

  private notifications(): HTMLElement {
    const can = this.ctx.info.notify;
    const box = h("input", { type: "checkbox", role: "switch", checked: can && this.ctx.settings.notifications, disabled: !can, "aria-label": "Notify me when a run needs me" });
    box.addEventListener("change", () => {
      this.ctx.settings.notifications = box.checked;
      this.ctx.saveSettings();
      toast(box.checked ? "The app notifies you when a run needs you." : "No more notifications; the sidebar still shows what needs you.");
    });
    return this.section(
      "notifications",
      "Notifications",
      "",
      this.row(
        "Notify me when a run needs me",
        can
          ? "A system notification when an agent asks you something or an approval waits, while the app is in the background. Clicking it opens the run."
          : "System notifications are not available on this computer. Needs you in the sidebar still lists what waits for you.",
        h("label", { class: "switch" }, box, h("span", { class: "slider", "aria-hidden": "true" })),
      ),
    );
  }

  private servers(): HTMLElement {
    const list = h("div", { class: "setting-list" }, h("p", { class: "muted" }, "Loading…"));
    const el = this.section(
      "servers",
      "Where crew runs",
      "The app shows crew on this computer or on a server you reach over SSH, such as a container on a Proxmox node. It shows one place at a time, and each keeps its own projects.",
      list,
    );
    const draw = async () => {
      let st: ServersState;
      try {
        st = await app().Servers();
      } catch (err) {
        fill(list, h("p", { class: "tone-bad" }, asError(err).message));
        return;
      }
      const here = this.ctx.info.server ?? "";
      const place = (host: string, title: string, detail: string) =>
        this.row(
          title,
          detail,
          host === here ? h("span", { class: "pill tone-good" }, "Showing") : h("button", { class: "btn ghost small", onclick: () => void guard(() => useServer(host)) }, "Show"),
          host ? h("button", { class: "btn ghost small", title: `Forget ${host}`, onclick: () => void guard(() => forgetServer(host, here)).then(draw) }, "Remove") : null,
        );
      fill(
        list,
        place("", "This computer", "crew and the projects on this computer."),
        st.servers.map((s) => place(s, s, st.link === s ? "crew on this server, over SSH. This computer is linked to it." : "crew on this server, over SSH.")),
        st.servers.length
          ? this.row(
              "Link this computer",
              st.link
                ? `Linked to ${st.link} while the app is open: the server reaches this computer's sessions (for Discord) and runs the work it queued for it.`
                : "While the app is open, a server you link to reaches this computer's sessions (for Discord) and runs the work it queued for it.",
              h("button", { class: "btn ghost small", onclick: () => void guard(() => chooseLink(st.servers, st.link)).then(draw) }, st.link ? "Change…" : "Link…"),
            )
          : null,
        h("div", { class: "setting-actions" }, h("button", { class: "btn secondary small", onclick: () => void guard(() => addServer()).then(draw) }, icon("plus"), "Add a server…")),
      );
    };
    void draw();
    return el;
  }

  private projects(): HTMLElement {
    const list = h("div", { class: "setting-list" });
    const el = this.section("projects", "Projects", "The repositories in the sidebar. Taking one off the sidebar leaves its runs and its team file alone.", list);
    const draw = () => {
      const shown = this.ctx.projects();
      const hidden = this.ctx.settings.hidden;
      fill(
        list,
        shown.length === 0 ? h("p", { class: "muted" }, "No repositories yet.") : null,
        shown.map((repo) =>
          this.row(
            baseName(repo),
            h("p", { class: "mono path", title: repo }, repo),
            h("button", { class: "btn ghost small", onclick: () => this.ctx.nav({ view: "project", repo }) }, "Open"),
            h("button", { class: "btn ghost small", onclick: () => (this.ctx.removeProject(repo), draw()) }, "Remove"),
          ),
        ),
        hidden.length ? h("h3", { class: "setting-subhead" }, "Taken off the sidebar") : null,
        hidden.map((repo) =>
          this.row(baseName(repo), h("p", { class: "mono path", title: repo }, repo), h("button", { class: "btn ghost small", onclick: () => (this.ctx.restoreProject(repo), draw()) }, "Show in sidebar")),
        ),
        h(
          "div",
          { class: "setting-actions" },
          h(
            "button",
            {
              class: "btn secondary small",
              onclick: () =>
                void guard(async () => {
                  const repo = await pickRepo(this.ctx);
                  if (repo) {
                    this.ctx.addProject(repo);
                  }
                }),
            },
            icon("plus"),
            "Add repository…",
          ),
        ),
      );
    };
    draw();
    return el;
  }

  private tools(): HTMLElement {
    const list = h("div", { class: "setting-list" }, h("p", { class: "muted" }, "Loading…"));
    const edit = h("button", { class: "btn secondary small", onclick: () => this.ctx.nav({ view: "team", repo: "", file: GLOBAL_TOOLS }) }, "Edit servers…");
    const el = this.section(
      "tools",
      "Servers for every project",
      "MCP servers set up once, which every project's team gets unless it has its own server of the same name or skips them in its Tools. Their keys are kept with crew's other keys.",
      list,
      h("div", { class: "setting-actions" }, edit),
    );
    void (async () => {
      try {
        const info = await this.ctx.client.request<TeamInfo>("global_tools");
        const servers: Record<string, MCPServer> = info.team?.mcp_servers ?? {};
        const names = Object.keys(servers).sort();
        fill(
          list,
          info.problems?.length ? h("p", { class: "tone-warn" }, `${info.path} has problems: ${info.problems.join("; ")}`) : null,
          names.length === 0 ? h("p", { class: "muted" }, "None yet. Add Jenkins, GitHub, Proxmox VE or another server for every project at once.") : null,
          names.map((n) => {
            const s = servers[n] ?? {};
            const target = s.url || [s.command, ...(s.args ?? [])].filter(Boolean).join(" ");
            return this.row(n, h("p", { class: "mono path", title: target }, target));
          }),
        );
        edit.textContent = names.length ? "Edit servers…" : "Add servers…";
      } catch (err) {
        fill(list, h("p", { class: "tone-bad" }, asError(err).message));
      }
    })();
    return el;
  }

  private updates(): HTMLElement {
    const u = this.ctx.updates;
    const windows = this.ctx.info.platform === "windows";
    const body = h("div", {});
    const auto = h("input", { type: "checkbox", role: "switch", checked: u.auto, "aria-label": "Look for updates automatically" });
    auto.addEventListener("change", () => {
      u.auto = auto.checked;
    });
    const draw = () => fill(body, ...this.updateRows());
    this.offUpdates = u.onChange(draw);
    draw();
    return this.section(
      "updates",
      "Updates",
      windows
        ? "The app looks for new releases of crew on GitHub and installs them itself: it replaces the app, and the crew program beside it when it has one. Your settings, keys and runs stay as they are."
        : "The app looks for new releases of crew on GitHub. Install a new one with its installer for this system, from the release's page.",
      body,
      this.row(
        "Look for updates automatically",
        "When the app starts and twice a day while it runs. It sends GitHub nothing about you or your projects.",
        h("label", { class: "switch" }, auto, h("span", { class: "slider", "aria-hidden": "true" })),
      ),
    );
  }

  private updateRows(): Node[] {
    const u = this.ctx.updates;
    const i = u.info;
    const current = this.ctx.info.version;
    const dev = !/^\d+\.\d+\.\d+/.test(current);
    let title = `crew desktop ${current}`;
    let detail: Node | string;
    if (u.installing) {
      title = `Installing crew ${i?.latest ?? ""}`;
      detail = `Downloading… ${Math.round(u.progress * 100)}%`;
    } else if (i?.installed) {
      title = `crew ${i.latest} is installed`;
      detail = "Restart the app to use it. Runs keep going while it restarts.";
    } else if (i?.newer) {
      title = `crew ${i.latest} is available`;
      detail = `You have ${current}.${i.published ? ` Released ${new Date(i.published).toLocaleDateString()}.` : ""}`;
    } else if (u.checking) {
      detail = "Looking for updates…";
    } else if (u.error) {
      detail = h("p", { class: "tone-bad" }, u.error);
    } else if (dev) {
      detail = "A development build: it is not updated from releases.";
    } else if (i && !i.latest) {
      detail = "No release of crew is published yet.";
    } else if (i) {
      detail = `This is the newest release.${u.lastCheck ? ` Checked ${new Date(u.lastCheck).toLocaleString()}.` : ""}`;
    } else {
      detail = "Not checked yet.";
    }
    const end: (Node | null)[] = [];
    if (i?.installed) {
      end.push(h("button", { class: "btn primary small", onclick: () => void u.restart() }, icon("refresh"), "Restart now"));
    } else if (i?.newer && i.can_install) {
      end.push(h("button", { class: "btn primary small", disabled: u.installing, onclick: () => void u.install() }, icon("download"), "Update and restart"));
    } else if (i?.newer) {
      end.push(h("button", { class: "btn primary small", onclick: () => void guard(() => app().OpenURL(i.url)) }, icon("download"), "Get the installer"));
    }
    end.push(h("button", { class: "btn ghost small", disabled: u.checking || u.installing, onclick: () => void u.check() }, "Check now"));
    const rows: Node[] = [this.row(title, detail, ...end)];
    if (i?.newer && i.notes.trim()) {
      const notes = h("div", { class: "doc update-notes" });
      notes.innerHTML = renderMarkdown(i.notes);
      // Links open in the browser, never in the app's window.
      notes.addEventListener("click", (e) => {
        const a = e.target instanceof Element ? e.target.closest("a") : null;
        if (!a) {
          return;
        }
        e.preventDefault();
        const href = a.getAttribute("data-href") ?? a.getAttribute("href") ?? "";
        if (/^https?:/i.test(href) && safeHref(href)) {
          void guard(() => app().OpenURL(href));
        }
      });
      const details = h(
        "details",
        { class: "update-details", open: this.notesOpen },
        h("summary", {}, `What's new in ${i.latest}`),
        notes,
        h("button", { class: "btn ghost small", onclick: () => void guard(() => app().OpenURL(i.url)) }, "Open the release page"),
      );
      details.addEventListener("toggle", () => {
        this.notesOpen = details.open;
      });
      rows.push(details);
    }
    return rows;
  }

  private about(): HTMLElement {
    const info = this.ctx.info;
    const crew = this.ctx.crewVersion();
    const where = info.server ? `on ${info.server}` : "on this computer";
    return this.section(
      "about",
      "About",
      "",
      h(
        "dl",
        { class: "about-list" },
        h("div", {}, h("dt", {}, "App"), h("dd", {}, `crew desktop ${info.version}`)),
        h("div", {}, h("dt", {}, "crew"), h("dd", {}, crew ? `${crew}, ${where}` : info.crew_error ? "not running" : "connecting…")),
        h("div", {}, h("dt", {}, "crew program"), h("dd", { class: "mono path", title: info.crew }, info.server ? `crew over SSH (${info.server})` : info.crew || "not found")),
        info.crew_error ? h("div", {}, h("dt", {}, "Problem"), h("dd", { class: "tone-bad" }, info.crew_error)) : null,
      ),
      h(
        "div",
        { class: "setting-actions" },
        h("button", { class: "btn secondary small", onclick: () => this.ctx.nav({ view: "doctor" }) }, icon("stethoscope"), "Check setup"),
        h(
          "button",
          {
            class: "btn ghost small",
            title: "Look for crew again and restart its connection",
            onclick: () =>
              void guard(async () => {
                await app().Reconnect();
                location.reload();
              }),
          },
          icon("refresh"),
          "Reconnect to crew",
        ),
        h(
          "button",
          {
            class: "btn ghost small",
            onclick: () =>
              void guard(async () => {
                const lines = await app().Logs();
                await showOutput("The app's log", lines.join("\n"), (t) => void app().CopyText(t), "What the app noted about crew and its connection, most recent last.");
              }),
          },
          "Show the app's log",
        ),
      ),
    );
  }
}
