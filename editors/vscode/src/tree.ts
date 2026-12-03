// The Runs and "Needs you" tree views.

import * as vscode from "vscode";
import {
  Agent,
  Approval,
  Question,
  RunSummary,
  Snapshot,
  Stage,
  Task,
  agentName,
  approvalLabel,
  firstLine,
  groupByStage,
  isTerminal,
  runIcon,
  stageState,
  taskIcon,
  taskTitle,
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
  | { kind: "approval"; run: string; approval: string }
  | { kind: "question"; run: string; question: string }
  | { kind: "info"; run?: string; text: string; icon?: string; command?: vscode.Command };

const MAX_RUNS = 30;

function stateColor(s: string): vscode.ThemeColor | undefined {
  switch (s) {
    case "completed":
    case "pass":
      return new vscode.ThemeColor("testing.iconPassed");
    case "failed":
    case "blocked":
    case "changes_requested":
      return new vscode.ThemeColor("problemsWarningIcon.foreground");
    case "running":
    case "reviewing":
      return new vscode.ThemeColor("charts.blue");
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
    const parts = [r.run.status as string];
    if (!isTerminal(r.run.status) && !live && r.runner !== "running") {
      parts.push("runner stopped");
    }
    if (waiting > 0) {
      parts.push(`${waiting} waiting for you`);
    }
    parts.push(relTime(r.run.created_at));
    it.description = parts.join(" · ");
    it.iconPath = new vscode.ThemeIcon(waiting > 0 ? "bell-dot" : runIcon(r.run.status, live), stateColor(r.run.status));
    it.contextValue = `run.${isTerminal(r.run.status) ? "done" : "active"}.${r.run.status}`;
    const tip = new vscode.MarkdownString(undefined, true);
    tip.appendMarkdown(`**${escapeMd(firstLine(r.run.goal, 200))}**\n\n`);
    tip.appendMarkdown(`\`${r.run.id}\` · ${r.run.status}${r.run.status_reason ? " — " + escapeMd(r.run.status_reason) : ""}\n\n`);
    const snap = this.state.snapshots.get(r.run.id);
    if (snap) {
      tip.appendMarkdown(`${escapeMd(pipeline(snap))}\n\n`);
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
    it.iconPath = new vscode.ThemeIcon(a.kind === "plan" ? "checklist" : a.kind === "publish" ? "cloud-upload" : "tools", new vscode.ThemeColor("notificationsWarningIcon.foreground"));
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
        const it = new vscode.TreeItem(n.stage, active ? vscode.TreeItemCollapsibleState.Expanded : vscode.TreeItemCollapsibleState.Collapsed);
        it.id = `stage/${n.run}/${n.stage}`;
        it.description = `${st}${ts.length > 1 ? ` · ${ts.length} tasks` : ""}`;
        it.iconPath = new vscode.ThemeIcon(
          st === "done" ? "pass" : st === "active" ? "sync~spin" : st === "needs attention" ? "warning" : st === "waiting" ? "watch" : "circle-large-outline",
          stateColor(st === "done" ? "completed" : st === "needs attention" ? "blocked" : st === "active" ? "running" : ""),
        );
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
        if ((s.agents ?? []).length > 0) {
          out.push({ kind: "agents", run: n.run });
        }
        return out;
      }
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
  it.iconPath = new vscode.ThemeIcon(taskIcon(t.state), stateColor(t.state));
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
  it.description = [a.role, a.backend + (a.model ? `/${a.model}` : ""), a.state.replace(/_/g, " "), task ? `#${task.seq}` : ""].filter(Boolean).join(" · ");
  it.iconPath = new vscode.ThemeIcon(a.state === "running" ? "sync~spin" : a.state.startsWith("waiting") ? "watch" : a.state === "blocked" ? "warning" : "person");
  it.contextValue = "agent";
  it.tooltip = `${a.name} (${a.role}) — ${a.backend}${a.model ? " " + a.model : ""}, ${a.location}, ${a.permissions}\n${a.turn_count} turns${a.cost_known ? `, $${a.cost_usd.toFixed(2)}` : ""}${a.state_reason ? "\n" + a.state_reason : ""}`;
  return it;
}

function escapeMd(s: string): string {
  return (s ?? "").replace(/([\\`*_{}\[\]<>#|])/g, "\\$1");
}
