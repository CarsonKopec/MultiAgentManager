// The first screen: add a repository, or find out why crew is missing.

import { app } from "../bridge";
import type { Crumb, Ctx, View } from "../context";
import { brandMark, fill, guard, h, icon } from "../ui";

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
        h("div", { class: "hero-logo" }, brandMark(true)),
        h("h1", {}, "Your AI engineering team, ", h("span", { class: "accent" }, "supervised"), "."),
        h("p", { class: "lead" }, "crew puts a planner, developers and reviewers on your repository. You approve the plan, answer their questions and review the changes; they do the work."),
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
              { class: "row center" },
              h("button", { class: "btn primary big", onclick: () => this.add() }, icon("plus"), "Add a repository"),
              h("button", { class: "btn secondary big", onclick: () => this.ctx.nav({ view: "doctor" }) }, icon("stethoscope"), "Check setup"),
            ),
        h(
          "div",
          { class: "features" },
          step("1", "active", "Plan", "A planner breaks your goal into tasks. Nothing starts until you approve the plan."),
          step("2", "good", "Build", "Developers work in their own git worktree, asking you when they need a decision."),
          step("3", "warn", "Review", "Reviewers check every change, and you see the diff, the report and the CI results."),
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
