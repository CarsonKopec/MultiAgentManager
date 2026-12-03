// Types mirroring crew's JSON (internal/model, internal/coord, internal/runner)
// and small helpers shared by the views. No vscode dependency.

export type RunStatus = "created" | "running" | "paused" | "blocked" | "cancelling" | "cancelled" | "completed" | "failed";

export type TaskState =
  | "queued"
  | "running"
  | "waiting"
  | "ready_for_review"
  | "reviewing"
  | "changes_requested"
  | "blocked"
  | "completed"
  | "failed"
  | "cancelled";

export type TaskKind = "plan" | "implement" | "review" | "general";

export interface Run {
  id: string;
  status: RunStatus;
  goal: string;
  issue_ref?: string;
  repo_path: string;
  base_commit: string;
  branch: string;
  worktree_path: string;
  data_policy: string;
  total_turns: number;
  status_reason?: string;
  created_at: string;
  started_at?: string;
  finished_at?: string;
  cost_usd: number;
  cost_known: boolean;
  input_tokens: number;
  output_tokens: number;
  pr_url?: string;
}

export interface Task {
  id: string;
  run_id: string;
  parent_id?: string;
  seq: number;
  kind: TaskKind;
  title: string;
  description: string;
  state: TaskState;
  state_reason?: string;
  owner_agent_id?: string;
  candidate_commit?: string;
  reviewed_commit?: string;
  revision: number;
  plan_version: number;
  attempts: number;
  created_at: string;
  updated_at: string;
}

export interface Agent {
  id: string;
  name: string;
  role: string;
  backend: string;
  model?: string;
  location: string;
  permissions: string;
  state: string;
  state_reason?: string;
  current_task?: string;
  turn_count: number;
  cost_usd: number;
  cost_known: boolean;
  tokens: number;
}

export interface Question {
  id: string;
  task_id?: string;
  asker: string;
  addressee: string;
  text: string;
  status: string;
  answer?: string;
  created_at: string;
}

export interface Approval {
  id: string;
  task_id?: string;
  kind: "plan" | "publish" | "tool";
  action: string;
  target: string;
  args?: unknown;
  revision?: string;
  requester: string;
  status: string;
  note?: string;
  created_at: string;
}

export interface Plan {
  id: string;
  task_id: string;
  version: number;
  author: string;
  summary: string;
  body: string;
  acceptance_criteria: string[] | null;
  status: string;
  edited_by?: string;
  created_at: string;
}

export interface Finding {
  severity: string;
  file?: string;
  line?: number;
  text: string;
}

export interface Review {
  id: string;
  task_id: string;
  revision: string;
  reviewer: string;
  verdict: string;
  summary: string;
  findings: Finding[] | null;
  created_at: string;
}

export interface Check {
  id: string;
  task_id: string;
  revision: string;
  command: string;
  required: boolean;
  status: string;
  exit_code?: number;
  duration_ms: number;
  output_artifact_id?: string;
  summary?: string;
}

export interface Artifact {
  id: string;
  task_id?: string;
  kind: string;
  name?: string;
  path: string;
  size: number;
  revision?: string;
  created_at: string;
}

export interface AgentEvent {
  seq: number;
  type: string;
  task_id?: string;
  agent_id?: string;
  actor?: string;
  summary?: string;
  payload?: any;
  created_at: string;
}

export interface Snapshot {
  run: Run;
  agents: Agent[] | null;
  tasks: Task[] | null;
  questions: Question[] | null;
  approvals: Approval[] | null;
  plans: Plan[] | null;
  checks: Check[] | null;
  reviews: Review[] | null;
  last_seq: number;
  limits?: Record<string, unknown>;
  data_policy: string;
  execution_mode: string;
  now: string;
}

/** A run as `crew api runs` lists it (runner.Status). */
export interface RunSummary {
  run: Run;
  runner: "running" | "stopped";
  open_human_questions: number;
  pending_approvals: number;
}

export interface DiffView {
  label: string;
  revision: string;
  diff: string;
}

export interface StartResult {
  run_id: string;
  branch: string;
  base: string;
  warnings: string[];
  documents: string[];
}

export interface VersionInfo {
  version: string;
  api: number;
  home: string;
}

export const HUMAN = "human";

export function isTerminal(s: RunStatus): boolean {
  return s === "cancelled" || s === "completed" || s === "failed";
}

export function taskDone(s: TaskState): boolean {
  return s === "completed" || s === "failed" || s === "cancelled";
}

// ---- stages ---------------------------------------------------------------

export type Stage = "Plan" | "Build" | "Review" | "Other";

export const STAGES: Stage[] = ["Plan", "Build", "Review", "Other"];

export function stageOf(kind: TaskKind): Stage {
  switch (kind) {
    case "plan":
      return "Plan";
    case "implement":
      return "Build";
    case "review":
      return "Review";
  }
  return "Other";
}

/** Groups tasks by stage, each group ordered by sequence number. */
export function groupByStage(tasks: Task[]): Map<Stage, Task[]> {
  const out = new Map<Stage, Task[]>();
  for (const st of STAGES) {
    const ts = tasks.filter((t) => stageOf(t.kind) === st).sort((a, b) => a.seq - b.seq);
    if (ts.length > 0) {
      out.set(st, ts);
    }
  }
  return out;
}

/** Summarizes a stage the way the TUI's pipeline line does. */
export function stageState(tasks: Task[]): string {
  if (tasks.some((t) => t.state === "running" || t.state === "reviewing")) {
    return "active";
  }
  if (tasks.some((t) => t.state === "blocked" || t.state === "failed")) {
    return "needs attention";
  }
  if (tasks.some((t) => t.state === "waiting" || t.state === "ready_for_review" || t.state === "changes_requested")) {
    return "waiting";
  }
  if (tasks.every((t) => taskDone(t.state))) {
    return "done";
  }
  return "queued";
}

/** A task's title without a leading "Kind: " the planner may have added. */
export function taskTitle(t: Task): string {
  const m = /^(plan|implement|review|general)\s*:\s*/i.exec(t.title);
  return m ? t.title.slice(m[0].length) : t.title;
}

export function firstLine(s: string, max = 80): string {
  const line = (s ?? "").split(/\r?\n/).find((l) => l.trim() !== "")?.trim() ?? "";
  return line.length > max ? line.slice(0, max - 1) + "…" : line;
}

export function agentName(agents: Agent[] | null, id?: string): string {
  if (!id) {
    return "";
  }
  return agents?.find((a) => a.id === id)?.name ?? "";
}

export function shortRev(rev?: string): string {
  if (!rev) {
    return "";
  }
  const i = rev.indexOf("+");
  const base = i >= 0 ? rev.slice(0, i) : rev;
  return (base.length > 10 ? base.slice(0, 10) : base) + (i >= 0 ? rev.slice(i) : "");
}

/** Codicon names for states, shared by tree items and the status bar. */
export function runIcon(s: RunStatus, live: boolean): string {
  switch (s) {
    case "running":
      return live ? "sync~spin" : "circle-large-outline";
    case "created":
      return "circle-large-outline";
    case "paused":
      return "debug-pause";
    case "blocked":
      return "warning";
    case "cancelling":
      return "loading~spin";
    case "cancelled":
      return "circle-slash";
    case "completed":
      return "pass";
    case "failed":
      return "error";
  }
  return "circle-large-outline";
}

export function taskIcon(s: TaskState): string {
  switch (s) {
    case "queued":
      return "circle-large-outline";
    case "running":
      return "sync~spin";
    case "waiting":
      return "watch";
    case "ready_for_review":
      return "eye";
    case "reviewing":
      return "eye";
    case "changes_requested":
      return "edit";
    case "blocked":
      return "warning";
    case "completed":
      return "pass";
    case "failed":
      return "error";
    case "cancelled":
      return "circle-slash";
  }
  return "circle-large-outline";
}

export function approvalLabel(a: Approval): string {
  switch (a.kind) {
    case "plan":
      return "Approve the plan";
    case "publish":
      return `Publish: ${a.action}`;
    case "tool":
      return `Run ${a.action}`;
  }
  return a.action;
}

/** Files changed in a unified diff, in order. */
export interface DiffFile {
  path: string;
  oldPath: string;
  status: "added" | "deleted" | "modified" | "renamed";
}

export function parseDiffFiles(diff: string): DiffFile[] {
  const out: DiffFile[] = [];
  let cur: DiffFile | undefined;
  for (const line of diff.split(/\r?\n/)) {
    const m = /^diff --git a\/(.+) b\/(.+)$/.exec(line);
    if (m) {
      cur = { oldPath: unquote(m[1]), path: unquote(m[2]), status: "modified" };
      out.push(cur);
      continue;
    }
    if (!cur) {
      continue;
    }
    if (line.startsWith("new file mode")) {
      cur.status = "added";
    } else if (line.startsWith("deleted file mode")) {
      cur.status = "deleted";
    } else if (line.startsWith("rename from ")) {
      cur.status = "renamed";
    }
  }
  return out;
}

function unquote(p: string): string {
  if (p.startsWith('"') && p.endsWith('"')) {
    try {
      return JSON.parse(p);
    } catch {
      return p.slice(1, -1);
    }
  }
  return p;
}
