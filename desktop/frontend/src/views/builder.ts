// Build a team: the VS Code extension's builder page (html.ts builderPage
// and builder.js) in a frame. Pick a preset, how many agents of each kind,
// and each agent's AI and model; building writes the project's team.yaml
// through crew api build_team and opens its team settings.

import { builderPage, modelCatalogHtml } from "../../../../editors/vscode/src/html";
import type { BuildSpec, BuilderInfo } from "../../../../editors/vscode/src/model";
import type { Crumb, Ctx, View } from "../context";
import { PageFrame, type FrameMessage } from "../frame";
import { baseName } from "../paths";
import { confirm, toast } from "../ui";

export class BuilderView implements View {
  private frame?: PageFrame;
  private info?: BuilderInfo;
  private firstRender = true;
  private disposed = false;

  constructor(
    private readonly ctx: Ctx,
    private readonly repo: string,
    private readonly preset = "",
  ) {}

  crumbs(): Crumb[] {
    return [{ label: baseName(this.repo), title: this.repo, route: { view: "project", repo: this.repo } }, { label: "Build a team", title: this.info?.path }];
  }

  actions(): Node[] {
    return [];
  }

  mount(el: HTMLElement): void {
    // What was chosen stays when you come back to the page.
    const key = `build:${this.repo}`;
    this.frame = new PageFrame({
      scripts: ["builder.js"],
      extra: "",
      title: "crew: build a team",
      state: this.ctx.settings.pageState[key],
      onState: (st) => {
        this.ctx.settings.pageState[key] = st;
        this.ctx.saveSettings();
      },
      onMessage: (m) => void this.onMessage(m).catch((err) => this.frame?.post({ type: "error", text: (err as Error).message })),
    });
    el.appendChild(this.frame.el);
  }

  private render(): void {
    if (!this.info) {
      return;
    }
    this.frame?.post({ type: "render", html: builderPage(this.info, this.firstRender ? this.preset : "") });
    this.firstRender = false;
  }

  /** Fresh model lists, and the presets' picks from them; the page keeps its choices. */
  private async models(refresh: boolean): Promise<void> {
    try {
      const fresh = await this.ctx.client.teamBuilder(this.repo, { refresh });
      if (this.disposed) {
        return;
      }
      this.info = fresh;
      this.frame?.post({ type: "models", html: modelCatalogHtml(fresh.models, fresh.backends), presets: fresh.presets });
    } catch (err) {
      if (refresh) {
        toast(`Could not list models: ${(err as Error).message}`, "bad");
      }
    }
  }

  private async onMessage(m: FrameMessage): Promise<void> {
    switch (m.cmd) {
      case "ready":
        if (this.info) {
          this.render();
          return;
        }
        // The page opens with the model lists crew has, then asks for fresh ones.
        this.info = await this.ctx.client.teamBuilder(this.repo, { cached: true });
        this.ctx.refreshBar();
        this.render();
        void this.models(false);
        return;
      case "refreshModels":
        return this.models(true);
      case "build": {
        const replace = m.replace === true;
        if (replace) {
          const ok = await confirm({
            title: `Replace ${this.info ? baseName(this.info.path) : "team.yaml"}?`,
            detail: "The team file is written again from the builder; changes made in it by hand are lost.",
            ok: "Replace",
            danger: true,
          });
          if (ok !== "ok") {
            this.frame?.post({ type: "cancelled" });
            return;
          }
        }
        const team = await this.ctx.client.buildTeam(this.repo, m.spec as BuildSpec, replace);
        const n = Object.keys(team.team?.agents ?? {}).length;
        toast(`Wrote ${baseName(team.path)} with ${n} agent${n === 1 ? "" : "s"}`, "good");
        this.ctx.nav({ view: "team", repo: this.repo, file: team.path }, true);
        return;
      }
    }
  }

  dispose(): void {
    this.disposed = true;
    this.frame?.dispose();
  }
}
