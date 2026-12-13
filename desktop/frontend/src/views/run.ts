// A run's dashboard: the VS Code extension's run page (html.ts runPage and
// run.js) in a frame, with its commands handled here.

import { COMPOSER, composerData, runPage } from "../../../../editors/vscode/src/html";
import { type AgentEvent, firstLine, isTerminal, matchFiles, sessionLead, taskTitle } from "../../../../editors/vscode/src/model";
import * as act from "../actions";
import { app } from "../bridge";
import type { Crumb, Ctx, Route, View } from "../context";
import { PageFrame, type FrameMessage } from "../frame";
import { baseName } from "../paths";
import { confirm, guard, h, icon, toast } from "../ui";

function names(list: string[]): string {
  return list.length <= 1 ? list.join("") : `${list.slice(0, -1).join(", ")} and ${list[list.length - 1]}`;
}

export class RunView implements View {
  private frame?: PageFrame;
  private ready = false;
  private timer?: ReturnType<typeof setTimeout>;
  private compose?: { agent?: string; task?: string };
  private offEvents?: () => void;

  constructor(
    private readonly ctx: Ctx,
    private readonly run: string,
    compose?: { agent?: string; task?: string },
  ) {
    this.compose = compose;
  }

  private get key(): string {
    return `run:${this.run}`;
  }

  crumbs(): Crumb[] {
    const s = this.ctx.store.snapshots.get(this.run) ?? this.ctx.store.summary(this.run);
    const repo = s?.run.repo_path;
    const out: Crumb[] = [];
    if (repo) {
      out.push({ label: baseName(repo), title: repo, route: { view: "project", repo } });
    }
    out.push({ label: s ? firstLine(s.run.goal, 70) || this.run : this.run, title: this.run });
    return out;
  }

  actions(): Node[] {
    const s = this.ctx.store.snapshots.get(this.run) ?? this.ctx.store.summary(this.run);
    const out: Node[] = [];
    if (s?.run.worktree_path) {
      out.push(
        h("button", { class: "btn ghost small", title: s.run.worktree_path, onclick: () => void guard(() => app().OpenFolder(s.run.worktree_path)) }, icon("folder"), "Worktree"),
      );
    }
    if (s && isTerminal(s.run.status)) {
      out.push(
        h(
          "button",
          {
            class: "btn ghost small danger-text",
            title: "Delete this run's worktree, checkouts and records (reports are kept)",
            onclick: () =>
              void guard(async () => {
                const repo = s.run.repo_path;
                if (await act.deleteRun(this.ctx, this.run)) {
                  this.ctx.nav({ view: "project", repo }, true);
                }
              }),
          },
          icon("trash"),
          "Delete",
        ),
      );
    }
    return out;
  }

  mount(el: HTMLElement): void {
    this.frame = new PageFrame({
      scripts: ["mentions.js", "run.js"],
      extra: COMPOSER,
      state: this.ctx.settings.pageState[this.key],
      title: `crew run ${this.run}`,
      onMessage: (m) => void this.onMessage(m).catch((err) => toast((err as Error).message, "bad")),
      onState: (st) => {
        this.ctx.settings.pageState[this.key] = st;
        this.ctx.saveSettings();
      },
    });
    el.appendChild(this.frame.el);
    this.offEvents = this.ctx.store.onEvent((run, ev) => this.onEvent(run, ev));
    if (!this.ctx.store.snapshots.has(this.run)) {
      void this.ctx.store.load(this.run);
    }
  }

  changed(run: string | undefined): void {
    if (run && run !== this.run) {
      return;
    }
    if (this.timer) {
      return;
    }
    this.timer = setTimeout(() => {
      this.timer = undefined;
      this.render();
      this.ctx.refreshBar();
    }, 200);
  }

  tick(): void {
    this.render();
  }

  private render(): void {
    const s = this.ctx.store.snapshots.get(this.run);
    if (!this.frame || !this.ready || !s) {
      return;
    }
    const sum = this.ctx.store.summary(this.run);
    this.frame.post({ type: "render", html: runPage(s, { live: this.ctx.store.live.has(this.run), interrupted: sum?.interrupted }), composer: composerData(s) });
  }

  /** In a session, what the supervisor writes streams under its typing dots. */
  private onEvent(run: string, ev: AgentEvent): void {
    if (run !== this.run || ev.type !== "turn.text" || !this.ready) {
      return;
    }
    const s = this.ctx.store.snapshots.get(this.run);
    const lead = s ? sessionLead(s.run) : "";
    if (lead && ev.actor === lead) {
      this.frame?.post({ type: "stream", text: String(ev.payload?.text ?? ev.summary ?? "") });
    }
  }

  private async publish(): Promise<void> {
    const res = await this.ctx.client.publish(this.run);
    toast(res.message, "good", 8000);
    await this.ctx.store.afterAction(this.run);
  }

  private async endSession(): Promise<void> {
    const ok = await confirm({
      title: "End this session?",
      detail: "The supervisor stops taking requests. The session's branch and reviewed work stay, and so does its pull request if it has one.",
      ok: "End session",
    });
    if (ok !== "ok") {
      return;
    }
    await this.ctx.client.endSession(this.run);
    toast("Session ended");
    await this.ctx.store.afterAction(this.run);
  }

  /** Opens the composer addressed to an agent or about a task. */
  private postCompose(req: { agent?: string; task?: string }): void {
    const s = this.ctx.store.snapshots.get(this.run);
    if (s && isTerminal(s.run.status)) {
      toast(`The run has ${s.run.status}; its agents no longer take messages.`);
      return;
    }
    const task = req.task ? s?.tasks?.find((t) => t.id === req.task) : undefined;
    this.frame?.post({ type: "compose", agent: req.agent, task: task ? { id: task.id, seq: task.seq, title: firstLine(taskTitle(task), 60) } : undefined });
  }

  private async send(m: FrameMessage): Promise<void> {
    const replyTo = (r: { ok: boolean; sent?: string[]; error?: string }) => this.frame?.post({ type: "sendResult", ...r });
    const text = String(m.text ?? "").trim();
    const known = new Set((this.ctx.store.snapshots.get(this.run)?.agents ?? []).map((a) => a.name));
    const to = [...new Set((m.to as string[] | undefined) ?? [])];
    const stranger = to.find((n) => !known.has(n));
    if (!text || to.length === 0 || stranger) {
      replyTo({ ok: false, error: !text ? "Write a message first." : stranger ? `${stranger} is not an agent of this run.` : "Choose who the message is for." });
      return;
    }
    const sent: string[] = [];
    try {
      for (const name of to) {
        await this.ctx.client.message(this.run, name, text, String(m.task ?? ""));
        sent.push(name);
      }
    } catch (err) {
      const why = (err as Error).message;
      const rest = to.filter((n) => !sent.includes(n));
      replyTo({ ok: false, sent, error: sent.length ? `Sent to ${names(sent)}, but not to ${names(rest)}: ${why}` : `Not sent: ${why}` });
      return;
    }
    replyTo({ ok: true, sent });
    await this.ctx.store.afterAction(this.run);
  }

  private async files(query: string): Promise<void> {
    const s = this.ctx.store.snapshots.get(this.run);
    if (!s) {
      return;
    }
    let files: string[] = [];
    try {
      files = matchFiles((await app().RepoFiles(s.run.repo_path)) ?? [], query);
    } catch {
      // Not a git checkout: no suggestions; @path still works.
    }
    this.frame?.post({ type: "files", query, files });
  }

  private async onMessage(m: FrameMessage): Promise<void> {
    const arg = String(m.arg ?? "");
    const ctx = this.ctx;
    const run = this.run;
    const nav = (r: Route) => ctx.nav(r);
    switch (m.cmd) {
      case "ready":
        this.ready = true;
        this.render();
        if (this.compose) {
          this.postCompose(this.compose);
          this.compose = undefined;
        }
        return;
      case "send":
        return this.send(m);
      case "files":
        return this.files(arg);
      case "approve":
        return act.approve(ctx, run, arg);
      case "reject":
        return act.reject(ctx, run, arg);
      case "approval":
        return nav({ view: "doc", run, kind: "approval", id: arg });
      case "reply":
        return act.reply(ctx, run, arg);
      case "timeline":
        return act.showTimeline(ctx, run, arg);
      case "diff":
        return nav({ view: "doc", run, kind: "diff", id: arg || undefined });
      case "messageAgent": {
        const a = ctx.store.snapshots.get(run)?.agents?.find((x) => x.id === arg);
        this.postCompose({ agent: a?.name });
        return;
      }
      case "message":
        this.postCompose({});
        return;
      case "openUrl":
        return app().OpenURL(arg);
      case "openFile":
        return act.openRunFile(await ctx.store.snapshot(run), arg);
      case "copy":
        return act.copy(arg);
      case "settings": {
        const s = ctx.store.snapshots.get(run);
        if (s) {
          nav({ view: "team", repo: s.run.repo_path });
        }
        return;
      }
      case "plan":
        return nav({ view: "doc", run, kind: "plan" });
      case "report":
        return act.showReport(ctx, run, arg);
      case "terminal":
        return act.openTerminal(ctx, run);
      case "pause":
      case "resume":
      case "cancel":
        return act.control(ctx, run, m.cmd);
      case "extend":
        return act.extend(ctx, run);
      case "apply":
        return act.apply(ctx, run);
      case "ciLog":
        return act.showCILog(ctx, run);
      case "retry":
        return act.retry(ctx, run, arg);
      case "reassign":
        return act.reassign(ctx, run, arg);
      case "addTask":
        return act.addTask(ctx, run);
      case "publish":
        return this.publish();
      case "endSession":
        return this.endSession();
    }
  }

  dispose(): void {
    this.offEvents?.();
    clearTimeout(this.timer);
    this.frame?.dispose();
  }
}
