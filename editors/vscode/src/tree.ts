// The Runs and "Needs you" tree views.

import * as vscode from "vscode";
import {
  Agent,
  Approval,
  CIStatus,
  Question,
  RunSummary,
  Snapshot,
  Stage,
  Task,
  Tone,
  agentName,
  agentStateLabel,
  approvalLabel,
  checkLabel,
  checkMark,
  ciDone,
  ciMark,
  currentStage,
  duration,
  firstLine,
  groupByStage,
  stageName,
  isTerminal,
  prLabel,
  runIcon,
  runTone,
  severityTone,
  shortRev,
  stageMark,
  stageState,
  taskIcon,
  taskTitle,
  taskTone,
} from "./model";
import { pipeline } from "./render";
import { CrewState } from "./state";

export type Node =
  | { kind: "run"; run: string }
  | { kind: "pending"; run: string }
  | { kind: "stage"; run: string; stage: Stage }
  | { kind: "task"; run: string; task: string }
  | { kind: "agents"; run: string }
  | { kind: "agent"; run: string; agent: string }
  | { kind: "ci"; run: string }
  | { kind: "check"; run: string; index: number }
  | { kind: "coderabbit"; run: string }
  | { kind: "comment"; run: string; index: number }
  | { kind: "approval"; run: string; approval: string }
  | { kind: "question"; run: string; question: string }
  | { kind: "info"; run?: string; text: string; icon?: string; command?: vscode.Command };

const MAX_RUNS = 30;

export function toneColor(t: Tone): vscode.ThemeColor | undefined {
  switch (t) {
    case "good":
      return new vscode.ThemeColor("testing.iconPassed");
    case "bad":
      return new vscode.ThemeColor("testing.iconFailed");
    case "warn":
      return new vscode.ThemeColor("problemsWarningIcon.foreground");
    case "active":
      return new vscode.ThemeColor("charts.blue");
    case "dim":
      return new vscode.ThemeColor("disabledForeground");
  }
  return undefined;
}

export function runLabel(r: RunSummary | Snapshot): string {
  return firstLine(r.run.goal, 70) || r.run.id;
}

function relTime(iso: string): string {
  const ms = Date.now() - new Date(iso).getTime();
  if (isNaN(ms)) {
    return "";
  }
  const m = Math.round(ms / 60000);
  if (m < 1) {
    return "just now";
  }
  if (m < 60) {
    return `${m}m ago`;
  }
  const h = Math.round(m / 60);
  if (h < 48) {
    return `${h}h ago`;
  }
  return `${Math.round(h / 24)}d ago`;
}

/** Shared item builders so both views render runs, approvals and questions alike. */
export class Items {
  constructor(private readonly state: CrewState) {}

  run(r: RunSummary, expand: boolean): vscode.TreeItem {
    const live = this.state.live.has(r.run.id);
    const it = new vscode.TreeItem(runLabel(r), expand ? vscode.TreeItemCollapsibleState.Expanded : vscode.TreeItemCollapsibleState.Collapsed);
    it.id = `run/${r.run.id}`;
    const waiting = r.pending_approvals + r.open_human_questions;
    const snap = this.state.snapshots.get(r.run.id);
    const stuck = !!r.interrupted && !live;
    const parts = [stuck ? "interrupted" : (r.run.status as string)];
    if (snap?.ci) {
      const m = ciMark(snap.ci);
      parts.push(`CI ${m.sym} ${m.word}`);
    } else if (snap && !isTerminal(r.run.status)) {
      const stage = currentStage(snap);
      if (stage) {
        parts.push(stage);
      }
    }
    if (!isTerminal(r.run.status) && !live && r.runner !== "running" && !stuck) {
      parts.push("runner stopped");
    }
    if (waiting > 0) {
      parts.push(`${waiting} waiting for you`);
    }
    parts.push(relTime(r.run.created_at));
    it.description = parts.join(" · ");
    it.iconPath = stuck
      ? new vscode.ThemeIcon("warning", toneColor("warn"))
      : waiting > 0
        ? new vscode.ThemeIcon("bell-dot", toneColor("warn"))
        : snap?.ci?.state === "failed" && !isTerminal(r.run.status)
          ? new vscode.ThemeIcon("error", toneColor("bad"))
          : new vscode.ThemeIcon(runIcon(r.run.status, live), toneColor(runTone(r.run.status)));
    it.contextValue = `run.${isTerminal(r.run.status) ? "done" : "active"}.${stuck ? "interrupted" : r.run.status}`;
    const tip = new vscode.MarkdownString(undefined, true);
    tip.appendMarkdown(`**${escapeMd(firstLine(r.run.goal, 200))}**\n\n`);
    tip.appendMarkdown(`\`${r.run.id}\` · ${r.run.status}${r.run.status_reason ? " — " + escapeMd(r.run.status_reason) : ""}\n\n`);
    if (stuck) {
      tip.appendMarkdown(`**Interrupted:** its runner stopped. Resume or cancel it from the context menu.\n\n`);
    }
    if (snap) {
      tip.appendMarkdown(`${escapeMd(pipeline(snap))}\n\n`);
    }
    if (r.run.pr_url) {
      tip.appendMarkdown(`Pull request: ${escapeMd(r.run.pr_url)}\n\n`);
    }
    tip.appendMarkdown(`Branch \`${r.run.branch}\` · ${r.run.total_turns} turns${r.run.cost_known ? ` · $${r.run.cost_usd.toFixed(2)}` : ""}\n\n`);
    tip.appendMarkdown(`${escapeMd(r.run.repo_path)}`);
    it.tooltip = tip;
    it.command = { command: "crew.showRun", title: "Show Run", arguments: [{ kind: "run", run: r.run.id } satisfies Node] };
    return it;
  }

  approval(run: string, a: Approval, withRun: boolean): vscode.TreeItem {
    const it = new vscode.TreeItem(approvalLabel(a), vscode.TreeItemCollapsibleState.None);
    it.id = `${withRun ? "inbox/" : ""}approval/${run}/${a.id}`;
    it.description = `${a.requester}${withRun ? " · " + this.runName(run) : ""}`;
    const icon = { plan: "checklist", publish: "cloud-upload", ci_fix: "github-action", tool: "tools" }[a.kind] ?? "tools";
    it.iconPath = new vscode.ThemeIcon(icon, new vscode.ThemeColor("notificationsWarningIcon.foreground"));
    it.contextValue = "approval";
    const tip = new vscode.MarkdownString();
    tip.appendMarkdown(`**${escapeMd(approvalLabel(a))}** (${a.kind} approval)\n\n`);
    if (a.target) {
      tip.appendMarkdown(`Target: ${escapeMd(a.target)}\n\n`);
    }
    if (a.args !== undefined && a.args !== null) {
      tip.appendCodeblock(JSON.stringify(a.args, null, 2).slice(0, 2000), "json");
    }
    it.tooltip = tip;
    it.command =
      a.kind === "plan"
        ? { command: "crew.showPlan", title: "Show Plan", arguments: [{ kind: "run", run } satisfies Node] }
        : { command: "crew.showApproval", title: "Show Approval", arguments: [{ kind: "approval", run, approval: a.id } satisfies Node] };
    return it;
  }

  question(run: string, q: Question, withRun: boolean): vscode.TreeItem {
    const it = new vscode.TreeItem(firstLine(q.text, 80), vscode.TreeItemCollapsibleState.None);
    it.id = `${withRun ? "inbox/" : ""}question/${run}/${q.id}`;
    it.description = `${q.asker} asks${withRun ? " · " + this.runName(run) : ""}`;
    it.iconPath = new vscode.ThemeIcon("question", new vscode.ThemeColor("notificationsInfoIcon.foreground"));
    it.contextValue = "question";
    it.tooltip = new vscode.MarkdownString(`**${escapeMd(q.asker)} asks:**\n\n${escapeMd(q.text)}`);
    it.command = { command: "crew.reply", title: "Reply", arguments: [{ kind: "question", run, question: q.id } satisfies Node] };
    return it;
  }

  private runName(run: string): string {
    const r = this.state.summary(run);
    return r ? firstLine(r.run.goal, 30) : run;
  }
}

export class RunsProvider implements vscode.TreeDataProvider<Node> {
  private readonly changed = new vscode.EventEmitter<Node | undefined>();
  readonly onDidChangeTreeData = this.changed.event;
  private timer?: NodeJS.Timeout;
  private readonly items: Items;

  constructor(private readonly state: CrewState) {
    this.items = new Items(state);
    state.onDidChange(() => this.refresh());
  }

  /** Coalesces bursts of updates into one redraw. */
  refresh(): void {
    if (this.timer) {
      return;
    }
    this.timer = setTimeout(() => {
      this.timer = undefined;
      this.changed.fire(undefined);
    }, 150);
  }

  getTreeItem(n: Node): vscode.TreeItem {
    const s = this.state.snapshots.get(n.run ?? "");
    switch (n.kind) {
      case "run": {
        const r = this.state.summary(n.run);
        if (!r) {
          return new vscode.TreeItem(n.run);
        }
        const first = this.state.runs.find((x) => !isTerminal(x.run.status));
        return this.items.run(r, first?.run.id === n.run);
      }
      case "pending": {
        const count = s ? pendingOf(s).length : 0;
        const it = new vscode.TreeItem(`Waiting for you (${count})`, vscode.TreeItemCollapsibleState.Expanded);
        it.id = `pending/${n.run}`;
        it.iconPath = new vscode.ThemeIcon("bell-dot", new vscode.ThemeColor("notificationsWarningIcon.foreground"));
        return it;
      }
      case "stage": {
        const ts = groupByStage(s?.tasks ?? []).get(n.stage) ?? [];
        const st = stageState(ts);
        const active = st === "active" || st === "needs attention" || st === "waiting";
        const it = new vscode.TreeItem(stageName(n.stage, ts), active ? vscode.TreeItemCollapsibleState.Expanded : vscode.TreeItemCollapsibleState.Collapsed);
        it.id = `stage/${n.run}/${n.stage}`;
        const done = ts.filter((t) => t.state === "completed").length;
        it.description = `${st}${ts.length > 1 ? ` · ${done}/${ts.length}` : ""}`;
        const m = stageMark(st);
        it.iconPath = new vscode.ThemeIcon(m.icon, toneColor(m.tone));
        return it;
      }
      case "ci":
        return s?.ci ? ciItem(s, s.ci) : new vscode.TreeItem("CI");
      case "check": {
        const c = s?.ci?.checks?.[n.index];
        if (!s || !c) {
          return new vscode.TreeItem("check");
        }
        const m = checkMark(c);
        const it = new vscode.TreeItem(checkLabel(c), vscode.TreeItemCollapsibleState.None);
        it.id = `check/${n.run}/${checkLabel(c)}/${n.index}`;
        it.description = [m.word, c.required ? "" : "optional", duration(c.started_at, c.completed_at)].filter(Boolean).join(" · ");
        it.iconPath = new vscode.ThemeIcon(m.icon, toneColor(m.tone));
        it.tooltip = [checkLabel(c), c.description ?? "", c.link ?? ""].filter(Boolean).join("\n");
        it.contextValue = c.link ? "check.link" : "check";
        if (c.link) {
          it.command = { command: "crew.openLink", title: "Open Check", arguments: [c.link] };
        }
        return it;
      }
      case "coderabbit": {
        const ci = s?.ci;
        const comments = ci?.comments ?? [];
        const it = new vscode.TreeItem("CodeRabbit", comments.length ? vscode.TreeItemCollapsibleState.Expanded : vscode.TreeItemCollapsibleState.None);
        it.id = `coderabbit/${n.run}`;
        const reviewed = ci?.coderabbit === "reviewed";
        it.description = reviewed ? (comments.length ? `${comments.length} comment${comments.length === 1 ? "" : "s"}` : "no comments") : ci?.coderabbit === "requested" ? "review requested" : "waiting for its review";
        it.iconPath = new vscode.ThemeIcon(reviewed ? "comment-discussion" : "loading~spin", toneColor(!reviewed ? "active" : comments.length ? "warn" : "good"));
        return it;
      }
      case "comment": {
        const f = s?.ci?.comments?.[n.index];
        if (!f) {
          return new vscode.TreeItem("comment");
        }
        const loc = f.file ? `${f.file}${f.line ? ":" + f.line : ""}` : "";
        const it = new vscode.TreeItem(loc || firstLine(f.text, 70), vscode.TreeItemCollapsibleState.None);
        it.id = `comment/${n.run}/${n.index}`;
        it.description = loc ? `${f.severity} · ${firstLine(f.text, 90)}` : f.severity;
        it.iconPath = new vscode.ThemeIcon("comment", toneColor(severityTone(f.severity)));
        it.tooltip = new vscode.MarkdownString(`**${escapeMd(f.severity)}**${loc ? ` \`${loc}\`` : ""}\n\n${escapeMd(f.text)}`);
        if (f.file) {
          it.command = { command: "crew.openFileAt", title: "Open", arguments: [n.run, loc] };
        }
        return it;
      }
      case "task": {
        const t = s?.tasks?.find((x) => x.id === n.task);
        if (!s || !t) {
          return new vscode.TreeItem(n.task);
        }
        return taskItem(s, t, n);
      }
      case "agents": {
        const it = new vscode.TreeItem("Agents", vscode.TreeItemCollapsibleState.Collapsed);
        it.id = `agents/${n.run}`;
        it.description = `${s?.agents?.length ?? 0}`;
        it.iconPath = new vscode.ThemeIcon("organization");
        return it;
      }
      case "agent": {
        const a = s?.agents?.find((x) => x.id === n.agent);
        if (!s || !a) {
          return new vscode.TreeItem(n.agent);
        }
        return agentItem(s, a, n.run);
      }
      case "approval": {
        const a = s?.approvals?.find((x) => x.id === n.approval);
        return a ? this.items.approval(n.run, a, false) : new vscode.TreeItem(n.approval);
      }
      case "question": {
        const q = s?.questions?.find((x) => x.id === n.question);
        return q ? this.items.question(n.run, q, false) : new vscode.TreeItem(n.question);
      }
      case "info": {
        const it = new vscode.TreeItem(n.text, vscode.TreeItemCollapsibleState.None);
        it.iconPath = n.icon ? new vscode.ThemeIcon(n.icon) : undefined;
        it.command = n.command;
        return it;
      }
    }
  }

  getChildren(n?: Node): Node[] {
    if (!n) {
      if (this.state.error && this.state.runs.length === 0) {
        return [
          { kind: "info", text: this.state.error, icon: "error" },
          { kind: "info", text: "Check setup (crew doctor)", icon: "tools", command: { command: "crew.doctor", title: "crew doctor" } },
        ];
      }
      return this.state.runs.slice(0, MAX_RUNS).map((r) => ({ kind: "run", run: r.run.id }));
    }
    const s = this.state.snapshots.get(n.run ?? "");
    switch (n.kind) {
      case "run": {
        if (!s) {
          void this.state.load(n.run);
          return [{ kind: "info", run: n.run, text: "Loading…", icon: "loading~spin" }];
        }
        const out: Node[] = [];
        if (pendingOf(s).length > 0) {
          out.push({ kind: "pending", run: n.run });
        }
        for (const stage of groupByStage(s.tasks ?? []).keys()) {
          out.push({ kind: "stage", run: n.run, stage });
        }
        if (s.ci) {
          out.push({ kind: "ci", run: n.run });
        }
        if ((s.agents ?? []).length > 0) {
          out.push({ kind: "agents", run: n.run });
        }
        return out;
      }
      case "ci": {
        const ci = s?.ci;
        if (!ci) {
          return [];
        }
        const out: Node[] = (ci.checks ?? []).map((_, index) => ({ kind: "check", run: n.run, index }));
        if (ci.coderabbit) {
          out.push({ kind: "coderabbit", run: n.run });
        }
        if (ci.log_artifact) {
          out.push({ kind: "info", run: n.run, text: "Failure log", icon: "output", command: { command: "crew.showCILog", title: "Show CI Log", arguments: [{ kind: "run", run: n.run } satisfies Node] } });
        }
        if ((ci.checks ?? []).length === 0 && !ci.coderabbit) {
          out.push({ kind: "info", run: n.run, text: ci.state === "waiting" ? "No checks reported yet" : "No checks ran", icon: "info" });
        }
        return out;
      }
      case "coderabbit":
        return (s?.ci?.comments ?? []).map((_, index) => ({ kind: "comment", run: n.run, index }));
      case "pending":
        return s ? pendingOf(s).map((p) => (p.approval ? { kind: "approval", run: n.run, approval: p.approval.id } : { kind: "question", run: n.run, question: p.question!.id })) : [];
      case "stage":
        return (groupByStage(s?.tasks ?? []).get(n.stage) ?? []).map((t) => ({ kind: "task", run: n.run, task: t.id }));
      case "agents":
        return (s?.agents ?? []).map((a) => ({ kind: "agent", run: n.run, agent: a.id }));
    }
    return [];
  }
}

export class InboxProvider implements vscode.TreeDataProvider<Node> {
  private readonly changed = new vscode.EventEmitter<Node | undefined>();
  readonly onDidChangeTreeData = this.changed.event;
  private readonly items: Items;
  private timer?: NodeJS.Timeout;

  constructor(private readonly state: CrewState) {
    this.items = new Items(state);
    state.onDidChange(() => {
      if (this.timer) {
        return;
      }
      this.timer = setTimeout(() => {
        this.timer = undefined;
        this.changed.fire(undefined);
      }, 150);
    });
  }

  getTreeItem(n: Node): vscode.TreeItem {
    const s = this.state.snapshots.get(n.run ?? "");
    if (n.kind === "approval") {
      const a = s?.approvals?.find((x) => x.id === n.approval);
      return a ? this.items.approval(n.run, a, true) : new vscode.TreeItem(n.approval);
    }
    if (n.kind === "question") {
      const q = s?.questions?.find((x) => x.id === n.question);
      return q ? this.items.question(n.run, q, true) : new vscode.TreeItem(n.question);
    }
    return new vscode.TreeItem("");
  }

  getChildren(n?: Node): Node[] {
    if (n) {
      return [];
    }
    return this.state.pending().map((p) => (p.approval ? { kind: "approval", run: p.run, approval: p.approval.id } : { kind: "question", run: p.run, question: p.question!.id }));
  }
}

function pendingOf(s: Snapshot): { approval?: Approval; question?: Question }[] {
  return [
    ...(s.approvals ?? []).filter((a) => a.status === "pending").map((approval) => ({ approval })),
    ...(s.questions ?? []).filter((q) => q.status === "open" && q.addressee === "human").map((question) => ({ question })),
  ];
}

function taskItem(s: Snapshot, t: Task, n: Node): vscode.TreeItem {
  const it = new vscode.TreeItem(`#${t.seq} ${taskTitle(t)}`, vscode.TreeItemCollapsibleState.None);
  it.id = `task/${s.run.id}/${t.id}`;
  const owner = agentName(s.agents, t.owner_agent_id);
  it.description = [t.state.replace(/_/g, " "), owner, t.revision > 1 ? `rev ${t.revision}` : ""].filter(Boolean).join(" · ");
  it.iconPath = new vscode.ThemeIcon(taskIcon(t.state), toneColor(taskTone(t.state)));
  it.contextValue = `task.${t.kind}.${t.state}`;
  const tip = new vscode.MarkdownString();
  tip.appendMarkdown(`**#${t.seq} ${escapeMd(taskTitle(t))}** (${t.kind})\n\n${t.state}${t.state_reason ? " — " + escapeMd(t.state_reason) : ""}\n\n`);
  if (t.description) {
    tip.appendMarkdown(escapeMd(t.description.slice(0, 1500)));
  }
  it.tooltip = tip;
  it.command = { command: "crew.showTimeline", title: "Show Conversation", arguments: [n] };
  return it;
}

function agentItem(s: Snapshot, a: Agent, run: string): vscode.TreeItem {
  const it = new vscode.TreeItem(a.name, vscode.TreeItemCollapsibleState.None);
  it.id = `agent/${run}/${a.id}`;
  const task = s.tasks?.find((t) => t.id === a.current_task);
  it.description = [a.role, a.backend + (a.model ? `/${a.model}` : ""), agentStateLabel(a.state), task ? `#${task.seq}` : ""].filter(Boolean).join(" · ");
  const roleIcon = { supervisor: "lightbulb", worker: "code", planner: "lightbulb", developer: "code", reviewer: "eye", researcher: "search" }[a.role] ?? "person";
  it.iconPath =
    a.state === "running"
      ? new vscode.ThemeIcon("sync~spin", toneColor("active"))
      : a.state.startsWith("waiting")
        ? new vscode.ThemeIcon("watch", toneColor("warn"))
        : a.state === "blocked"
          ? new vscode.ThemeIcon("warning", toneColor("warn"))
          : new vscode.ThemeIcon(roleIcon);
  it.contextValue = "agent";
  it.tooltip = `${a.name} (${a.role}) — ${a.backend}${a.model ? " " + a.model : ""}, ${a.location}, ${a.permissions}\n${a.turn_count} turns${a.cost_known ? `, $${a.cost_usd.toFixed(2)}` : ""}${a.state_reason ? "\n" + a.state_reason : ""}`;
  return it;
}

function ciItem(s: Snapshot, ci: CIStatus): vscode.TreeItem {
  const m = ciMark(ci);
  const open = !ciDone(ci) || ci.state === "failed";
  const it = new vscode.TreeItem(`CI · ${prLabel(ci)}`, open ? vscode.TreeItemCollapsibleState.Expanded : vscode.TreeItemCollapsibleState.Collapsed);
  it.id = `ci/${s.run.id}`;
  it.description = `${m.word}${ci.attempt > 1 ? ` · try ${ci.attempt}` : ""}`;
  it.iconPath = new vscode.ThemeIcon(m.icon, toneColor(m.tone));
  it.contextValue = ci.log_artifact ? "ci.log" : "ci";
  const tip = new vscode.MarkdownString();
  tip.appendMarkdown(`**CI on ${escapeMd(prLabel(ci))}** — ${escapeMd(m.word)}${ci.attempt > 1 ? ` (try ${ci.attempt})` : ""}\n\n`);
  if (ci.summary) {
    tip.appendMarkdown(`${escapeMd(ci.summary)}\n\n`);
  }
  if (ci.error) {
    tip.appendMarkdown(`${escapeMd(ci.error)}\n\n`);
  }
  tip.appendMarkdown(`Commit \`${shortRev(ci.commit)}\` · ${escapeMd(ci.pr_url)}`);
  it.tooltip = tip;
  return it;
}

function escapeMd(s: string): string {
  return (s ?? "").replace(/([\\`*_{}\[\]<>#|])/g, "\\$1");
}
