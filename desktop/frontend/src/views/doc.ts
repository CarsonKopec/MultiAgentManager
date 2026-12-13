// Read-only documents of a run: its plan, overview, a task's conversation, an
// approval, a report or log, and its changes. Plans and conversations follow
// the run's events.

import { md, renderPlan, renderRun, renderTimeline } from "../../../../editors/vscode/src/render";
import { Snapshot, approvalLabel, firstLine, parseDiffFiles, shortRev, taskTitle } from "../../../../editors/vscode/src/model";
import { app } from "../bridge";
import type { Crumb, Ctx, DocKind, View } from "../context";
import { renderDiff } from "../diff";
import { renderMarkdown, safeHref } from "../markdown";
import { baseName, joinPath } from "../paths";
import { fill, guard, h, toast } from "../ui";

const TITLES: Record<DocKind, string> = {
  plan: "Plan",
  run: "Overview",
  timeline: "Conversation",
  approval: "Approval",
  artifact: "Report",
  diff: "Changes",
  log: "CI failure log",
};

export class DocView implements View {
  private body?: HTMLElement;
  private title = "";
  private timer?: ReturnType<typeof setTimeout>;
  private loadedOnce = false;

  constructor(
    private readonly ctx: Ctx,
    private readonly run: string,
    private readonly kind: DocKind,
    private readonly id = "",
  ) {
    this.title = TITLES[kind];
  }

  crumbs(): Crumb[] {
    const s = this.ctx.store.snapshots.get(this.run) ?? this.ctx.store.summary(this.run);
    const out: Crumb[] = [];
    if (s) {
      out.push({ label: baseName(s.run.repo_path), title: s.run.repo_path, route: { view: "project", repo: s.run.repo_path } });
      out.push({ label: firstLine(s.run.goal, 40) || this.run, title: this.run, route: { view: "run", run: this.run } });
    }
    out.push({ label: this.title });
    return out;
  }

  mount(el: HTMLElement): void {
    this.body = h("article", { class: "doc" }, h("p", { class: "muted" }, "Loading…"));
    fill(el, h("div", { class: "page doc-page" }, this.body));
    this.body.addEventListener("click", (e) => {
      const a = e.target instanceof Element ? e.target.closest("a") : null;
      if (!a) {
        return;
      }
      e.preventDefault();
      const href = a.getAttribute("data-href") ?? a.getAttribute("href") ?? "";
      if (/^https?:/i.test(href) && safeHref(href)) {
        void guard(() => app().OpenURL(href));
      } else if (href.startsWith("#")) {
        this.body?.querySelector(href)?.scrollIntoView();
      }
    });
    void this.load();
  }

  /** Plans, overviews and conversations follow the run. */
  changed(run: string | undefined): void {
    if (run !== this.run || !["plan", "run", "timeline", "approval"].includes(this.kind) || this.timer) {
      return;
    }
    this.timer = setTimeout(() => {
      this.timer = undefined;
      void this.load();
    }, 600);
  }

  private async load(): Promise<void> {
    const body = this.body;
    if (!body) {
      return;
    }
    const keep = this.loadedOnce ? body.parentElement?.scrollTop ?? 0 : 0;
    try {
      const s = await this.ctx.store.snapshot(this.run);
      await this.draw(body, s);
      this.loadedOnce = true;
      if (keep && body.parentElement) {
        body.parentElement.scrollTop = keep;
      }
    } catch (err) {
      fill(body, h("h1", {}, "Could not load this document"), h("p", { class: "tone-bad" }, (err as Error).message));
    }
    this.ctx.refreshBar();
  }

  private markdown(body: HTMLElement, src: string): void {
    body.innerHTML = renderMarkdown(src);
  }

  private async draw(body: HTMLElement, s: Snapshot): Promise<void> {
    const client = this.ctx.client;
    switch (this.kind) {
      case "plan":
        this.markdown(body, renderPlan(s));
        return;
      case "run":
        this.markdown(body, renderRun(s));
        return;
      case "timeline": {
        const task = s.tasks?.find((t) => t.id === this.id);
        if (!task) {
          this.markdown(body, `Task ${md(this.id)} is not part of run ${md(this.run)}.`);
          return;
        }
        this.title = `#${task.seq} ${firstLine(taskTitle(task), 40)}`;
        this.markdown(body, renderTimeline(s, task, await client.timeline(this.run, this.id)));
        return;
      }
      case "approval": {
        const a = s.approvals?.find((x) => x.id === this.id);
        if (!a) {
          this.markdown(body, `Approval ${md(this.id)} is not part of run ${md(this.run)}.`);
          return;
        }
        const out = [`# ${md(approvalLabel(a))}`, "", `**${a.status}** · ${a.kind} approval requested by ${md(a.requester)}`, ""];
        if (a.target) {
          out.push(`Target: ${md(a.target)}`, "");
        }
        if (a.revision) {
          out.push(`Revision: \`${shortRev(a.revision)}\``, "");
        }
        if (a.args !== undefined && a.args !== null) {
          out.push("```json", JSON.stringify(a.args, null, 2), "```", "");
        }
        if (a.note) {
          out.push(`Note: ${md(a.note)}`, "");
        }
        this.markdown(body, out.join("\n"));
        return;
      }
      case "artifact":
      case "log": {
        const a = await client.artifact(this.run, this.id);
        const meta = (await client.artifacts(this.run)).find((x) => x.id === this.id);
        if (meta?.name) {
          this.title = this.kind === "log" ? `CI log: ${meta.name}` : meta.name;
        }
        const more = a.size > a.text.length ? `\n\n(showing ${a.text.length} of ${a.size} bytes)` : "";
        if (this.kind === "log" || (meta && meta.kind !== "report")) {
          fill(body, h("pre", { class: "log" }, a.text + more));
        } else {
          this.markdown(body, a.text + more);
        }
        return;
      }
      case "diff": {
        const task = this.id ? s.tasks?.find((t) => t.id === this.id) : undefined;
        const view = await client.diff(this.run, this.id);
        this.title = task ? `Changes · #${task.seq}` : "Changes";
        const files = parseDiffFiles(view.diff);
        fill(
          body,
          h("h1", {}, view.label || "Changes"),
          h(
            "p",
            { class: "muted" },
            `${files.length} file${files.length === 1 ? "" : "s"} changed`,
            view.revision ? ` · at ${shortRev(view.revision)}` : "",
            ` · base ${shortRev(s.run.base_commit)}`,
          ),
          renderDiff(view.diff, (path) => {
            void guard(async () => {
              for (const root of [s.run.worktree_path, s.run.repo_path].filter(Boolean)) {
                try {
                  await app().OpenFile(joinPath(root, path), 1);
                  return;
                } catch {
                  // Try the next root.
                }
              }
              toast(`${path} is not in the worktree (it may have been deleted)`);
            });
          }),
        );
        return;
      }
    }
  }

  dispose(): void {
    clearTimeout(this.timer);
  }
}
