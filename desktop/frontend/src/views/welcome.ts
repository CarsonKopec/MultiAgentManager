// The first screen: add a repository, or find out why crew is missing.

import { app } from "../bridge";
import type { Crumb, Ctx, View } from "../context";
import { fill, guard, h, icon } from "../ui";

export class WelcomeView implements View {
  constructor(
    private readonly ctx: Ctx,
    private readonly add: () => void,
  ) {}

  crumbs(): Crumb[] {
    return [{ label: "Welcome" }];
  }

  mount(el: HTMLElement): void {
    const info = this.ctx.info;
    fill(
      el,
      h(
        "div",
        { class: "page welcome" },
        h("div", { class: "hero-logo" }, icon("logo", "logo-big")),
        h("h1", {}, "crew"),
        h("p", { class: "lead" }, "Supervise teams of AI agents working on your repositories: start runs, approve plans, answer questions, review changes and reports."),
        info.crew_error
          ? h(
              "div",
              { class: "card problem" },
              h("h2", {}, "crew is not installed"),
              h("p", {}, info.crew_error),
              h("div", { class: "row" }, h("button", { class: "btn primary", onclick: () => void this.lookAgain() }, "Look again")),
            )
          : h(
              "div",
              { class: "row center" },
              h("button", { class: "btn primary big", onclick: () => this.add() }, icon("plus"), "Add a repository…"),
              h("button", { class: "btn secondary big", onclick: () => this.ctx.nav({ view: "doctor" }) }, icon("stethoscope"), "Check setup"),
            ),
        h(
          "p",
          { class: "muted small" },
          "Repositories where you have used crew appear in the sidebar on their own. ",
          info.crew ? `Using ${info.crew}.` : "",
        ),
        info.crew
          ? null
          : h("p", { class: "muted small" }, "After installing crew, ", h("button", { class: "link", onclick: () => void this.lookAgain() }, "look for it again"), "."),
      ),
    );
  }

  /** Looks for crew again, such as after installing it. */
  private async lookAgain(): Promise<void> {
    await guard(async () => {
      this.ctx.info = await app().Reconnect();
      this.ctx.nav({ view: "welcome" }, true);
      if (!this.ctx.info.crew_error) {
        await this.ctx.store.refreshRuns();
      }
    });
  }

  dispose(): void {}
}
