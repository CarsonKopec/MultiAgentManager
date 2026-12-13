// crew doctor for a repository: backends, auth readiness, git, containers and
// policy, grouped by area, under the API keys card. Offers container mode
// when Docker is available.

import { app } from "../bridge";
import type { Crumb, Ctx, View } from "../context";
import { baseName } from "../paths";
import { confirm, fill, guard, h, icon, showOutput, toast } from "../ui";
import { KeysCard } from "./keys";

interface Check {
  area: string;
  name: string;
  status: "ok" | "warn" | "fail" | string;
  detail: string;
}

interface Report {
  checks: Check[] | null;
  ok: boolean;
}

export class DoctorView implements View {
  private body?: HTMLElement;
  private keys?: KeysCard;
  private busy = false;

  constructor(
    private readonly ctx: Ctx,
    private readonly repo = "",
  ) {}

  crumbs(): Crumb[] {
    const out: Crumb[] = [];
    if (this.repo) {
      out.push({ label: baseName(this.repo), title: this.repo, route: { view: "project", repo: this.repo } });
    }
    out.push({ label: "Check setup" });
    return out;
  }

  actions(): Node[] {
    return [
      h(
        "button",
        {
          class: "btn ghost small",
          onclick: () => {
            void this.keys?.load();
            void this.run();
          },
        },
        icon("refresh"),
        "Check again",
      ),
    ];
  }

  mount(el: HTMLElement): void {
    this.body = h("div", { class: "doctor" });
    // Saving or removing a key changes what the backends' sign-in checks find.
    this.keys = new KeysCard(this.ctx, this.repo, () => void this.run());
    fill(
      el,
      h(
        "div",
        { class: "page" },
        h("header", { class: "page-head" }, h("h1", {}, "Check setup"), h("p", { class: "muted" }, "Save the API keys your agents use, then let crew doctor check the backends, their versions and sign-in (never showing credentials), git, the container runtime and policy.")),
        this.keys.el,
        this.body,
      ),
    );
    void this.keys.load();
    void this.run();
  }

  private async run(): Promise<void> {
    const body = this.body;
    if (!body || this.busy) {
      return;
    }
    this.busy = true;
    fill(body, h("p", { class: "muted" }, "Running crew doctor…"));
    try {
      const res = await app().RunCrew(["doctor", "--json"], this.repo);
      let report: Report;
      try {
        report = JSON.parse(res.output) as Report;
      } catch {
        await showOutput("crew doctor", res.output, (t) => void app().CopyText(t));
        fill(body, h("p", { class: "tone-bad" }, "crew doctor did not return a report."));
        return;
      }
      this.draw(body, report);
    } catch (err) {
      fill(body, h("p", { class: "tone-bad" }, (err as Error).message));
    } finally {
      this.busy = false;
    }
  }

  private draw(body: HTMLElement, r: Report): void {
    const checks = r.checks ?? [];
    const areas: string[] = [];
    for (const c of checks) {
      if (!areas.includes(c.area)) {
        areas.push(c.area);
      }
    }
    const fails = checks.filter((c) => c.status === "fail").length;
    const warns = checks.filter((c) => c.status === "warn").length;
    const sym = (s: string) => (s === "ok" ? "✓" : s === "warn" ? "!" : "✗");
    const tone = (s: string) => (s === "ok" ? "good" : s === "warn" ? "warn" : "bad");
    const offer = checks.find((c) => c.name === "container mode" && c.detail.includes("--use-containers"));
    fill(
      body,
      h(
        "p",
        { class: `summary tone-${fails ? "bad" : warns ? "warn" : "good"}` },
        icon(fails || warns ? "alert" : "check"),
        fails ? `${fails} problem${fails === 1 ? "" : "s"}` : "Setup looks good",
        warns ? ` · ${warns} warning${warns === 1 ? "" : "s"}` : "",
      ),
      offer && this.repo
        ? h(
            "div",
            { class: "card offer" },
            h("strong", {}, "Run agent commands in containers"),
            h("p", {}, offer.detail),
            h("button", { class: "btn primary", onclick: () => void guard(() => this.useContainers()) }, "Use containers…"),
          )
        : null,
      areas.map((area) =>
        h(
          "section",
          { class: "card" },
          h("h2", {}, area),
          h(
            "ul",
            { class: "checks" },
            checks
              .filter((c) => c.area === area)
              .map((c) => h("li", { class: `tone-${tone(c.status)}` }, h("span", { class: "sym" }, sym(c.status)), h("span", { class: "name" }, c.name), h("span", { class: "detail" }, c.detail))),
          ),
        ),
      ),
    );
  }

  private async useContainers(): Promise<void> {
    const ok = await confirm({
      title: "Switch this team to containers?",
      detail:
        "crew doctor --use-containers sets execution.mode to container in the team file, keeping its comments, with an image that matches the repository's toolchain. The image must contain your build tools. Runs already started keep their settings.",
      ok: "Switch to containers",
    });
    if (ok !== "ok") {
      return;
    }
    const res = await app().RunCrew(["doctor", "--use-containers"], this.repo);
    const changed = res.output.split("\n").filter((l) => !/^\s*[✓!✗]/.test(l) && !/^[A-Z ]+$/.test(l.trim()));
    await showOutput(res.code === 0 ? "Switched to containers" : "Could not switch", changed.join("\n").trim() || res.output, (t) => void app().CopyText(t));
    if (res.code === 0) {
      toast("The team now runs agent commands in containers", "good");
    }
    await this.run();
  }

  dispose(): void {
    this.body = undefined;
    this.keys = undefined;
  }
}
