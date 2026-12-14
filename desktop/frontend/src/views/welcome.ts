// The first screen: add a repository, or find out why crew is missing.

import { app } from "../bridge";
import type { Crumb, Ctx, View } from "../context";
import { landscape } from "../scenery";
import { wordmark, fill, guard, h, icon } from "../ui";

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
    const step = (n: string, tone: string, title: string, text: string) =>
      h("div", { class: "feature" }, h("span", { class: `num tone-${tone}` }, n), h("strong", {}, title), h("span", {}, text));
    fill(
      el,
      h(
        "div",
        { class: "page welcome" },
        h("header", { class: "horizon" }, landscape(), h("h1", {}, wordmark())),
        h("p", { class: "lead" }, "What are we building today?"),
        h("p", { class: "intro" }, "Pick a repository to give your crew a task or talk it through with a supervisor."),
        info.crew_error
          ? h(
              "div",
              { class: "card problem" },
              h("h2", {}, "crew is not installed"),
              h("p", {}, info.crew_error),
              h("div", { class: "row" }, h("button", { class: "btn primary", onclick: () => void this.lookAgain() }, icon("refresh"), "Look again")),
            )
          : h(
              "div",
              { class: "row" },
              h("button", { class: "btn primary big", onclick: () => this.add() }, icon("plus"), "Add a repository"),
              h("button", { class: "btn secondary big", onclick: () => this.ctx.nav({ view: "doctor" }) }, icon("stethoscope"), "Check setup"),
            ),
        h(
          "div",
          { class: "features" },
          step("01", "warn", "Plan", "Describe the task and approve the plan."),
          step("02", "active", "Build", "Follow each agent’s work and answer questions."),
          step("03", "good", "Review", "Inspect the diff and check the results."),
        ),
        info.crew ? h("p", { class: "muted small" }, `Using ${info.crew}.`) : null,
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
