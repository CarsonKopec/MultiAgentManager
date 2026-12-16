// Types mirroring crew's JSON (internal/model, internal/coord, internal/runner)
// and small helpers shared by the views. No vscode dependency.

import type { KeyList } from "./envkeys";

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

export type TaskKind = "plan" | "implement" | "review" | "check" | "general";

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
  /** Who started the run when not by hand; "session:<supervisor>" for a session. */
  source?: string;
}

/** A message between agents, or between an agent and the human. */
export interface Message {
  id: string;
  task_id?: string;
  sender: string;
  recipient: string;
  /** message, question, reply, handoff or system (crew's own notes). */
  type: string;
  body: string;
  question_id?: string;
  created_at: string;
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
  kind: "plan" | "publish" | "tool" | "ci_fix";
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
  /** CI on the published pull request, once crew watches it. */
  ci?: CIStatus;
  last_seq: number;
  limits?: Record<string, unknown>;
  data_policy: string;
  execution_mode: string;
  now: string;
  /** The time the run's limit counts: paused and waiting time left out. */
  elapsed_ms?: number;
  /** A finished run's approved work and whether the repository has it. */
  apply?: ApplyState | null;
  /** A session's messages to and from the human, oldest first. */
  conversation?: Message[] | null;
}

/**
 * A finished run's approved work: ready to apply, applied (the branch
 * checked out in the repository has it), or failed (the last attempt
 * changed nothing; reason and message say why).
 */
export interface ApplyState {
  state: "ready" | "applied" | "failed";
  commit: string;
  repo: string;
  /** The branch it went into, or would go into (the one checked out). */
  branch?: string;
  fast_forward?: boolean;
  /** detached | busy | local_changes | conflict */
  reason?: string;
  message?: string;
  files?: string[] | null;
  /** Who applied it: "coordinator" when the run applied it on completion. */
  actor?: string;
  at?: string;
}

// ---- CI on the published pull request ---------------------------------------

export type CIState = "waiting" | "running" | "passed" | "failed" | "timed_out" | "no_checks" | "merged" | "closed" | "superseded" | "cancelled" | "error";

export type CICheckStatus = "queued" | "running" | "passed" | "failed" | "cancelled" | "skipped";

export interface CICheck {
  name: string;
  workflow?: string;
  status: CICheckStatus;
  /** As GitHub reports it (SUCCESS, FAILURE, …). */
  conclusion?: string;
  link?: string;
  description?: string;
  /** Whether the check decides the result. */
  required: boolean;
  started_at?: string;
  completed_at?: string;
}

export interface CIStatus {
  pr_url: string;
  pr?: number;
  commit: string;
  /** 1 for the first publication, +1 per CI fix. */
  attempt: number;
  state: CIState;
  summary?: string;
  checks: CICheck[] | null;
  /** "" (not used), requested, waiting or reviewed. */
  coderabbit?: string;
  comments?: Finding[] | null;
  log_artifact?: string;
  error?: string;
  started_at: string;
  updated_at: string;
  finished_at?: string;
}

/** Tones map to theme colors in the tree and the webviews. */
export type Tone = "good" | "bad" | "warn" | "active" | "dim" | "none";

export interface Mark {
  /** A one-character symbol for text: ✓ ✗ ● ◐ ○ ! – */
  sym: string;
  word: string;
  tone: Tone;
  /** A codicon name for tree items. */
  icon: string;
}

export function ciDone(ci: CIStatus): boolean {
  return ci.state !== "waiting" && ci.state !== "running";
}

/** Tallies the deciding checks the way crew does. */
export function ciCounts(ci: CIStatus): { passed: number; failed: number; pending: number; total: number } {
  const out = { passed: 0, failed: 0, pending: 0, total: 0 };
  for (const c of ci.checks ?? []) {
    if (!c.required) {
      continue;
    }
    out.total++;
    if (c.status === "passed" || c.status === "skipped") {
      out.passed++;
    } else if (c.status === "failed" || c.status === "cancelled") {
      out.failed++;
    } else {
      out.pending++;
    }
  }
  return out;
}

/** Summarizes CI the way the TUI's pipeline does: "◐ waiting", "● 3/5", "✗ failed". */
export function ciMark(ci: CIStatus): Mark {
  const n = ciCounts(ci);
  switch (ci.state) {
    case "waiting":
      return { sym: "◐", word: "waiting for checks", tone: "warn", icon: "watch" };
    case "running": {
      let word = `${n.passed}/${n.total}`;
      if (n.failed > 0) {
        word += ` (${n.failed} failed)`;
      }
      if (n.pending === 0 && ci.coderabbit && ci.coderabbit !== "reviewed") {
        word += " · CodeRabbit…";
      }
      return { sym: "●", word, tone: "active", icon: "sync~spin" };
    }
    case "passed":
      return { sym: "✓", word: n.total ? `passed ${n.passed}/${n.total}` : "passed", tone: "good", icon: "pass" };
    case "failed":
      return { sym: "✗", word: "failed", tone: "bad", icon: "error" };
    case "timed_out":
      return { sym: "!", word: "timed out", tone: "warn", icon: "watch" };
    case "no_checks":
      return { sym: "○", word: "no checks", tone: "dim", icon: "circle-large-outline" };
    case "merged":
      return { sym: "✓", word: "merged", tone: "good", icon: "git-merge" };
    case "closed":
      return { sym: "✗", word: "closed", tone: "dim", icon: "circle-slash" };
    case "superseded":
      return { sym: "○", word: "branch moved", tone: "dim", icon: "git-branch" };
    case "error":
      return { sym: "!", word: "unknown", tone: "bad", icon: "warning" };
    case "cancelled":
      return { sym: "✗", word: "cancelled", tone: "dim", icon: "circle-slash" };
  }
  return { sym: "○", word: ci.state, tone: "dim", icon: "circle-large-outline" };
}

export function checkMark(c: CICheck): Mark {
  switch (c.status) {
    case "passed":
      return { sym: "✓", word: "passed", tone: "good", icon: "pass" };
    case "failed":
      // FAILURE reads as "failed"; TIMED_OUT, STARTUP_FAILURE and the like say more.
      return { sym: "✗", word: !c.conclusion || c.conclusion === "FAILURE" ? "failed" : c.conclusion.toLowerCase().replace(/_/g, " "), tone: "bad", icon: "error" };
    case "cancelled":
      return { sym: "✗", word: "cancelled", tone: "dim", icon: "circle-slash" };
    case "skipped":
      return { sym: "–", word: "skipped", tone: "dim", icon: "debug-step-over" };
    case "running":
      return { sym: "●", word: "running", tone: "active", icon: "sync~spin" };
  }
  return { sym: "○", word: "queued", tone: "none", icon: "circle-large-outline" };
}

export function checkLabel(c: CICheck): string {
  return c.workflow ? `${c.workflow} / ${c.name}` : c.name;
}

export function prLabel(ci: CIStatus): string {
  return ci.pr ? `PR #${ci.pr}` : "pull request";
}

/** "1m 05s" between two times, or since start when the check still runs. */
export function duration(from?: string, to?: string, now = Date.now()): string {
  if (!from) {
    return "";
  }
  const a = new Date(from).getTime();
  const b = to ? new Date(to).getTime() : now;
  if (isNaN(a) || isNaN(b) || b < a) {
    return "";
  }
  const s = Math.round((b - a) / 1000);
  if (s < 60) {
    return `${s}s`;
  }
  const m = Math.floor(s / 60);
  if (m < 60) {
    return `${m}m ${String(s % 60).padStart(2, "0")}s`;
  }
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, "0")}m`;
}

// ---- team settings (crew api team / set_team) -----------------------------------

export interface TeamAgent {
  role: string;
  backend: string;
  model?: string;
  /** Workers: large (default) or small. */
  size?: string;
  /** Workers: the supervisor whose group the worker is in; none means shared. */
  supervisor?: string;
  effort?: string;
  endpoint?: string;
  api_key_env?: string;
  permissions?: string;
  instructions?: string;
  options?: Record<string, unknown>;
  context_tokens?: number;
  max_turn_minutes?: number;
}

/** A team file's effective values; JSON keys match the YAML keys. */
export interface Team {
  schema_version: number;
  data_policy: string;
  agents: Record<string, TeamAgent>;
  workflow: Record<string, unknown>;
  execution: Record<string, unknown>;
  limits: Record<string, unknown>;
  inference: Record<string, unknown>;
  publish: Record<string, unknown>;
  mcp_servers?: Record<string, MCPServer> | null;
  /** Servers for every project this team does without; "*" for all of them. */
  skip_global_mcp_servers?: string[] | null;
  agent_order: string[] | null;
  /** Where each value came from: "file:<path>", "default", "env:<VAR>". */
  sources?: Record<string, string>;
}

/** One model a backend offers (crew api models). Unknown numbers are absent. */
export interface ModelInfo {
  /** The value written to an agent's model field. */
  id: string;
  name?: string;
  /** What the model is for: the provider's description, or crew's. */
  about?: string;
  context?: number;
  output?: number;
  /** API prices in USD per million input / output tokens. */
  price_in?: number;
  price_out?: number;
  efforts?: string[];
  /** Local models: parameter count, quantization, size on disk. */
  params?: string;
  quant?: string;
  disk?: string;
  /** False when the model cannot call tools; absent when unknown. */
  tools?: boolean;
  /** Team parts it suits: supervisor, worker, small, reviewer, researcher. */
  fit?: string[];
  default?: boolean;
  note?: string;
}

/** A backend's model list and where it came from. */
export interface BackendModels {
  models: ModelInfo[] | null;
  source?: string;
  fetched_at?: string;
  /** Why the list could not be read; any model name is still accepted. */
  problem?: string;
}

export type ModelCatalog = Record<string, BackendModels>;

export interface TeamChoices {
  backends: string[];
  roles: string[];
  /** Worker sizes; absent from crew versions before supervisors. */
  sizes?: string[];
  /** Each backend's models, as far as crew knows them when the page opens. */
  models?: ModelCatalog;
  data_policy: string[];
  review_quorum: string[];
  on_failure: string[];
  /** workflow.apply; absent from crew versions before it. */
  apply?: string[];
  coderabbit: string[];
  gate: string[];
  mode: string[];
  network: string[];
  effort: Record<string, string[]>;
}

export interface TeamInfo {
  path: string;
  exists: boolean;
  hash?: string;
  valid: boolean;
  problems?: string[] | null;
  team?: Team | null;
  choices: TeamChoices;
  /** The variables the team reads keys and tokens from (names and states, never values). */
  env?: KeyList | null;
  /** The MCP servers for every project (crew's global.yaml); on a team's page only. */
  global?: GlobalUse | null;
}

/** The MCP servers every project's team gets, and which of them a team goes without. */
export interface GlobalUse {
  path: string;
  exists: boolean;
  servers: Record<string, MCPServer>;
  /** Why the team goes without a server; a server it uses is absent. */
  unused?: Record<string, string> | null;
  problem?: string;
}

/**
 * The team's skip_global_mcp_servers after it skips a server for every
 * project, or uses it again: null when it skips none.
 */
export function globalSkipList(current: string[] | null | undefined, all: string[], name: string, skip: boolean): string[] | null {
  let list = [...(current ?? [])];
  if (list.includes("*")) {
    // "*" becomes every server by name, so one can be used again.
    list = [...all];
  }
  list = list.filter((n) => n !== name && n !== "*");
  if (skip) {
    list.push(name);
  }
  list = [...new Set(list)].sort();
  return list.length ? list : null;
}

// ---- limits -------------------------------------------------------------------

/** A limit that is switched off (unlimited in a team file) is -1 in crew's JSON. */
export const NO_LIMIT = -1;

/** A run limit's value, or 0 when the run has none (unset or switched off). */
export function limitOf(limits: Record<string, unknown> | undefined, key: string): number {
  const v = limits?.[key];
  return typeof v === "number" && v > 0 ? v : 0;
}

/** One way to extend a run's limits; NO_LIMIT switches that limit off. */
export interface ExtendChoice {
  label: string;
  description?: string;
  t: number;
  m: number;
  r: number;
  c: number;
}

/**
 * The extensions that apply to a run's limits: more of each limit it has,
 * or no limit at all. Empty when the run has no limits left.
 */
export function extendChoices(limits: Record<string, unknown> | undefined): ExtendChoice[] {
  const turns = limitOf(limits, "max_total_turns");
  const minutes = limitOf(limits, "max_run_minutes");
  const revisions = limitOf(limits, "max_review_revisions");
  const cost = limitOf(limits, "max_cost_usd");
  const out: ExtendChoice[] = [];
  const add = (label: string, t: number, m: number, r: number, c: number, description?: string) => out.push({ label, description, t, m, r, c });
  if (turns) {
    add("+20 turns", 20, 0, 0, 0, `limit ${turns}`);
  }
  if (minutes) {
    add("+30 minutes", 0, 30, 0, 0, `limit ${minutes}m`);
  }
  if (turns && minutes) {
    add("+20 turns and +30 minutes", 20, 30, 0, 0);
  }
  if (revisions) {
    add("+1 review revision", 0, 0, 1, 0, `limit ${revisions}`);
  }
  if (cost) {
    add("+$5 cost limit", 0, 0, 0, 5, `now $${cost.toFixed(2)}`);
  }
  if (turns) {
    add("No turn limit", NO_LIMIT, 0, 0, 0, "agents take as many turns as the work needs");
  }
  if (minutes) {
    add("No time limit", 0, NO_LIMIT, 0, 0, "the run works for as long as it takes");
  }
  if (revisions) {
    add("No review revision limit", 0, 0, NO_LIMIT, 0, "review rounds continue until the reviewers approve");
  }
  if (cost) {
    add("No cost limit", 0, 0, 0, NO_LIMIT);
  }
  if ([turns, minutes, revisions, cost].filter((n) => n > 0).length > 1) {
    add("No limits at all", turns ? NO_LIMIT : 0, minutes ? NO_LIMIT : 0, revisions ? NO_LIMIT : 0, cost ? NO_LIMIT : 0, "the run never stops for a limit");
  }
  return out;
}

/** One value to set; a null value removes the key so the default applies. */
export interface TeamChange {
  path: string[];
  value: unknown;
}

/** An external MCP server (GitHub, Jenkins, …) the team's agents may use. */
export interface MCPServer {
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  url?: string;
  headers?: Record<string, string>;
  basic_auth?: { user: string; password: string } | null;
  agents?: string[];
  allow?: string[];
  approve?: string[];
  deny?: string[];
  read_only?: boolean;
  timeout_seconds?: number;
  local?: boolean;
}

/** Server names as crew accepts them. */
export const MCP_SERVER_NAME = /^[a-z][a-z0-9-]{0,15}$/;

export type ServerTemplate = "jenkins" | "github-hosted" | "github-local" | "github-docker" | "proxmox" | "http" | "stdio";

/** The Proxmox template's settings besides the host. */
export interface ProxmoxOptions {
  /** The Proxmox user the API token belongs to, such as crew@pve. */
  user?: string;
  /** The SHA-256 fingerprint of the node's certificate. */
  fingerprint?: string;
  /** Every command in a container waits for the human's approval. */
  ask?: boolean;
}

/**
 * Reads a Proxmox host as typed: pve.lan, pve.lan:8006 or the web UI's
 * https://pve.lan:8006/. Returns the host and port, or why it is not one.
 */
export function proxmoxAddress(input: string): { host: string; port: string } | string {
  let v = input.trim();
  if (!v) {
    return "Enter the host name or address of a Proxmox VE node, such as pve.lan";
  }
  if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(v)) {
    v = "https://" + v;
  }
  let u: URL;
  try {
    u = new URL(v);
  } catch {
    return "Enter a host name or address, such as pve.lan or 192.168.1.10:8006";
  }
  if (u.protocol !== "https:") {
    return "Proxmox VE's API is served over https";
  }
  if (u.username || u.password) {
    return "Leave credentials out; crew sends the API token from an environment variable";
  }
  // The web UI's address ends in #v1:…, which says nothing about the API.
  if ((u.pathname !== "/" && u.pathname !== "") || u.search) {
    return "Enter only the host and port, without a path";
  }
  const host = u.hostname.replace(/^\[(.*)\]$/, "$1");
  return host ? { host, port: u.port || "8006" } : "Enter a host name or address";
}

/**
 * A certificate fingerprint as the Proxmox server expects it (AB:CD:…, 32
 * pairs), from either form Proxmox and openssl print; undefined when it is
 * not a SHA-256 fingerprint.
 */
export function tlsFingerprint(input: string): string | undefined {
  let hex = input.trim().replace(/^sha256 fingerprint=/i, "");
  hex = hex.replace(/[:\s]/g, "");
  if (!/^[0-9a-f]{64}$/i.test(hex)) {
    return undefined;
  }
  return hex.toUpperCase().match(/../g)!.join(":");
}

/** Why a Proxmox user name cannot be used, or "" when it can. */
export function proxmoxUserProblem(user: string): string {
  const v = user.trim();
  if (v.includes("!")) {
    return "Enter the user without the token name: crew@pve, not crew@pve!crew";
  }
  return /^[^\s@:]+@[^\s@:]+$/.test(v) ? "" : "Enter a user with its realm, such as crew@pve or root@pam";
}

/**
 * A new server's settings. Credentials are only ever ${NAME} references to
 * environment variables, which crew resolves when it connects.
 */
export function serverTemplate(kind: ServerTemplate, target = "", opts: ProxmoxOptions = {}): MCPServer {
  switch (kind) {
    case "jenkins":
      // Jenkins' "MCP Server" plugin; read-type tools run without asking.
      return {
        url: target || "https://jenkins.example.com/mcp-server/mcp",
        basic_auth: { user: "${JENKINS_USER}", password: "${JENKINS_API_TOKEN}" },
        allow: ["get*", "search*", "find*", "whoAmI"],
      };
    case "github-hosted":
      return { url: "https://api.githubcopilot.com/mcp/", headers: { Authorization: "Bearer ${GITHUB_PERSONAL_ACCESS_TOKEN}" } };
    case "github-local":
      return {
        command: "github-mcp-server",
        args: ["stdio", "--toolsets", "repos,issues,pull_requests,actions"],
        env: { GITHUB_PERSONAL_ACCESS_TOKEN: "${GITHUB_PERSONAL_ACCESS_TOKEN}" },
      };
    case "github-docker":
      return {
        command: "docker",
        args: ["run", "-i", "--rm", "-e", "GITHUB_PERSONAL_ACCESS_TOKEN", "ghcr.io/github/github-mcp-server"],
        env: { GITHUB_PERSONAL_ACCESS_TOKEN: "${GITHUB_PERSONAL_ACCESS_TOKEN}" },
      };
    case "proxmox": {
      // crew's Proxmox server (crew proxmox mcp) is one server for the
      // cluster: the Proxmox API's tools, from the Proxmox VE MCP server
      // (github.com/ry-ops/proxmox-mcp-server) that crew runs in Docker,
      // and container_exec beside them.
      //
      // Agents read nodes, guests, storage and tasks without asking; every
      // change (start, stop, create, snapshot, backup, …) waits for the
      // human. The API server refuses deletes and commands inside guests
      // (consoles and guest passwords too), and checks the node's
      // certificate before it sends the token. crew treats every setting
      // named like a credential (TOKEN, SECRET, …) as one: the token's name
      // and secret are variables, and PROXMOX_NO_SECRETS cannot be set to a
      // plain value, so the one credential tool it would add in these
      // toolsets is denied instead.
      //
      // container_exec runs commands inside unprivileged containers in
      // crew's pool, through the runner crew proxmox setup root@<node>
      // installs; that runner, not this file, limits what it reaches, so
      // commands run without asking unless asked to ask.
      const addr = proxmoxAddress(target);
      const env: Record<string, string> = {
        PROXMOX_HOST: typeof addr === "string" ? "pve.example.lan" : addr.host,
        PROXMOX_PORT: typeof addr === "string" ? "8006" : addr.port,
        PROXMOX_USER: opts.user?.trim() || "crew@pve",
        PROXMOX_TOKEN_NAME: "${PROXMOX_TOKEN_NAME}",
        PROXMOX_TOKEN_VALUE: "${PROXMOX_API_TOKEN}",
        PROXMOX_TLS_FINGERPRINT: tlsFingerprint(opts.fingerprint ?? "") ?? "${PROXMOX_TLS_FINGERPRINT}",
        PROXMOX_TOOLSETS: "nodes,qemu,lxc,storage,cluster",
        PROXMOX_NO_DELETE: "true",
        PROXMOX_NO_GUEST_EXEC: "true",
        // Long tasks report "running" before crew's call timeout ends the call.
        PROXMOX_WAIT_TIMEOUT: "240",
      };
      // crew's longest tool call is 600 seconds; container_exec stops a
      // command before that.
      return {
        command: "crew",
        args: ["proxmox", "mcp"],
        env,
        ...(opts.ask ? {} : { allow: ["container_exec"] }),
        deny: ["set_node_subscription_key"],
        timeout_seconds: 600,
      };
    }
    case "http":
      return { url: target };
    case "stdio": {
      const [command, ...args] = splitCommand(target);
      return args.length ? { command, args } : { command };
    }
  }
}

/**
 * What to do before a new server works, beyond its environment variables:
 * commands in containers need the node set up from each computer that runs
 * the team, and the API token rights in crew's pool.
 */
export function serverSetupNote(s: MCPServer): string {
  if (s.command === "crew" && s.args?.[0] === "proxmox" && s.args?.[1] === "mcp") {
    const host = s.env?.PROXMOX_HOST || "<node>";
    const user = s.env?.PROXMOX_USER ?? "";
    const grant = user && !user.includes("${") ? ` --grant ${user}!<token name>` : "";
    return `Before agents can make containers and run commands in them, set the node up from a terminal on each computer that runs this team: crew proxmox setup root@${host}${grant}`;
  }
  return "";
}

/** The changes that write a server into the team file, one per field. */
export function serverChanges(name: string, s: MCPServer): TeamChange[] {
  const out: TeamChange[] = [];
  for (const [k, v] of Object.entries(s)) {
    if (v !== undefined && v !== null) {
      out.push({ path: ["mcp_servers", name, k], value: v });
    }
  }
  return out;
}

/** The characters an agent name may use. */
export const AGENT_NAME = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;

/** Why a new agent name cannot be used, or "" when it can. */
export function agentNameProblem(name: string, taken: string[]): string {
  if (!AGENT_NAME.test(name)) {
    return "Use letters, digits, '.', '_' and '-', starting with a letter or digit";
  }
  if (name === "human") {
    return "human is reserved for you";
  }
  return taken.includes(name) ? `The team already has an agent named ${name}` : "";
}

/** The kinds of MCP server Add server offers. */
export const SERVER_KINDS: { value: string; label: string; description: string }[] = [
  { value: "jenkins", label: "Jenkins", description: "Builds, their logs and test results, through the Jenkins MCP Server plugin" },
  { value: "github", label: "GitHub", description: "Issues, pull requests and Actions" },
  { value: "proxmox", label: "Proxmox VE", description: "Your VMs and containers, and commands in containers" },
  { value: "other", label: "Another server", description: "Any MCP server: an HTTP endpoint or a command" },
];

/** The kinds of agent Add agent offers; value is the role, or worker:small. */
export const AGENT_KINDS: { value: string; label: string; description: string }[] = [
  { value: "supervisor", label: "Supervisor", description: "Plans each request, splits it into parts for its workers and checks the combined result." },
  { value: "worker", label: "Worker", description: "Builds the core of the work." },
  { value: "worker:small", label: "Small worker", description: "Takes contained parts, such as tests, docs and small fixes, often on a cheaper model. A part it gets stuck on moves to a large worker." },
  { value: "reviewer", label: "Reviewer", description: "Reviews each part before it is merged, and asks for changes." },
  { value: "researcher", label: "Researcher", description: "Investigates when another agent asks, and writes up its findings. It never edits anything." },
];

/** The AIs' names as people know them. */
export const BACKEND_LABELS: Record<string, string> = {
  "claude-code": "Claude Code",
  codex: "Codex",
  "gemini-cli": "Gemini CLI",
  antigravity: "Antigravity",
  grok: "Grok",
  ollama: "Ollama",
  coderabbit: "CodeRabbit",
  mock: "Mock",
};

export function backendLabel(backend: string): string {
  return BACKEND_LABELS[backend] ?? backend;
}

/**
 * The team builder's presets, for pickers that list them before crew is
 * asked (`crew api team_builder` has the rest: counts, models, efforts).
 * The words are crew's (internal/teambuild); a test checks they match.
 */
export const BUILDER_PRESETS: { id: string; title: string; about: string }[] = [
  { id: "lowest-tokens", title: "Lowest token usage", about: "The cheapest model of each AI, low reasoning effort, one round of review and tight turn limits." },
  { id: "balanced", title: "Balanced", about: "A strong supervisor and reviewer, mid-size workers, and small helpers on the cheapest model." },
  { id: "best-quality", title: "Best quality", about: "Each AI's strongest model for its role at high effort, a review panel, more review rounds and the supervisor's final check." },
  { id: "local-only", title: "Local only", about: "Ollama models on this machine: nothing leaves it, no tokens are billed, and runs happen in a container with no network." },
];

/** A kind of agent the team builder counts (an AGENT_KINDS value), and how many a team may have. */
export interface BuilderKind {
  id: string;
  min: number;
  max: number;
}

/** One of the team builder's presets, as `crew api team_builder` gives it. */
export interface BuilderPreset {
  id: string;
  title: string;
  about: string;
  /** The AI each agent starts on. */
  backend: string;
  /** The only AIs the preset allows, when it limits them. */
  backends?: string[] | null;
  /** How many agents of each kind the team starts with. */
  counts: Record<string, number>;
  /** The model the preset gives each kind on each AI: backend → kind → model ("" is the AI's own default). */
  defaults: Record<string, Record<string, string>>;
  /** The reasoning effort the preset sets, by AI. */
  efforts?: Record<string, string> | null;
}

/** What the Build a team page is made from. */
export interface BuilderInfo {
  presets: BuilderPreset[];
  kinds: BuilderKind[];
  backends: string[];
  models: ModelCatalog;
  /** The team file the builder writes; exists says building replaces it. */
  path: string;
  exists: boolean;
}

/** An agent of a team to build. */
export interface BuildAgent {
  kind: string;
  backend: string;
  model?: string;
  name?: string;
}

/** A team to build: a preset and its agents. */
export interface BuildSpec {
  preset: string;
  agents: BuildAgent[];
  /** Models as given: an empty one is the AI's own default, not the preset's choice. */
  exact?: boolean;
}

/** "1 supervisor · 2 workers · 1 reviewer": how many agents of each kind, in kind order. */
export function countsText(counts: Record<string, number>, kinds: string[]): string {
  const names: Record<string, [string, string]> = {
    supervisor: ["supervisor", "supervisors"],
    worker: ["worker", "workers"],
    "worker:small": ["small worker", "small workers"],
    reviewer: ["reviewer", "reviewers"],
    researcher: ["researcher", "researchers"],
  };
  return kinds
    .filter((k) => (counts[k] ?? 0) > 0)
    .map((k) => {
      const n = counts[k];
      const [one, many] = names[k] ?? [k, k];
      return `${n} ${n === 1 ? one : many}`;
    })
    .join(" · ");
}

/** An Add agent kind's role and worker size. */
export function agentKind(value: string): { role: string; size?: string } {
  const [role, size] = value.split(":");
  return { role: role || "worker", size: size || undefined };
}

/**
 * A name for a new agent: the role's name (helper for a small worker) when
 * it is free, else that name with the first free number.
 */
export function newAgentName(role: string, size: string | undefined, taken: string[]): string {
  const base = role === "worker" && size === "small" ? "helper" : role;
  if (!taken.includes(base)) {
    return base;
  }
  for (let i = 2; ; i++) {
    if (!taken.includes(`${base}-${i}`)) {
      return `${base}-${i}`;
    }
  }
}

/**
 * The team-file changes that add an agent. It takes its backend (and model,
 * effort, endpoint) from a teammate in the same role, a worker of the same
 * size first, else from the first agent; a small Claude Code worker with no
 * small teammate gets haiku.
 */
export function agentChanges(name: string, role: string, size: string | undefined, team: Team | null | undefined): TeamChange[] {
  const agents = team?.agents ?? {};
  const order = (team?.agent_order?.length ? team.agent_order : Object.keys(agents)).filter((n) => agents[n]);
  const same = order.map((n) => agents[n]).filter((a) => a.role === role);
  const sized = role === "worker" ? same.find((a) => (a.size || "large") === (size || "large")) : undefined;
  let like: TeamAgent | undefined = sized ?? same[0] ?? (order.length ? agents[order[0]] : undefined);
  if (like?.backend === "coderabbit" && role !== "reviewer") {
    like = undefined; // CodeRabbit only reviews
  }
  const p = (k: string) => ["agents", name, k];
  const out: TeamChange[] = [{ path: p("role"), value: role }, { path: p("backend"), value: like?.backend ?? "claude-code" }];
  let model = like?.model;
  if (role === "worker" && size === "small" && !sized && (like?.backend ?? "claude-code") === "claude-code") {
    model = "haiku";
  }
  if (model) {
    out.push({ path: p("model"), value: model });
  }
  if (like?.effort && model === like.model) {
    out.push({ path: p("effort"), value: like.effort });
  }
  for (const k of ["endpoint", "api_key_env"] as const) {
    if (like?.[k]) {
      out.push({ path: p(k), value: like[k] });
    }
  }
  if (role === "worker") {
    out.push({ path: p("size"), value: size === "small" ? "small" : "large" });
  }
  return out;
}

/** Splits a command line on spaces, keeping "quoted parts" together. */
export function splitCommand(line: string): string[] {
  const out: string[] = [];
  const re = /"([^"]*)"|'([^']*)'|(\S+)/g;
  let m: RegExpExecArray | null;
  while ((m = re.exec(line))) {
    out.push(m[1] ?? m[2] ?? m[3]);
  }
  return out;
}

/**
 * Files whose path matches what follows "@", best first: names that start
 * with it, paths that start with it, then names and paths that contain it.
 */
export function matchFiles(files: string[], query: string, limit = 8): string[] {
  const q = query.replace(/\\/g, "/").toLowerCase();
  if (!q) {
    return [];
  }
  const scored: [number, string][] = [];
  for (const f of files) {
    const p = f.toLowerCase();
    const base = p.slice(p.lastIndexOf("/") + 1);
    const rank = base.startsWith(q) ? 0 : p.startsWith(q) ? 1 : base.includes(q) ? 2 : p.includes(q) ? 3 : -1;
    if (rank >= 0) {
      scored.push([rank * 1000 + Math.min(f.length, 999), f]);
    }
  }
  return scored
    .sort((a, b) => a[0] - b[0] || a[1].localeCompare(b[1]))
    .slice(0, limit)
    .map((x) => x[1]);
}

/** The ${NAME} environment variables a server's settings reference. */
export function serverEnvRefs(s: MCPServer): string[] {
  const vals = [s.command, s.url, ...(s.args ?? []), ...Object.values(s.env ?? {}), ...Object.values(s.headers ?? {}), s.basic_auth?.user, s.basic_auth?.password];
  const out: string[] = [];
  for (const v of vals) {
    for (const m of (v ?? "").matchAll(/\$\{([A-Za-z_][A-Za-z0-9_]*)\}/g)) {
      if (!out.includes(m[1])) {
        out.push(m[1]);
      }
    }
  }
  return out;
}

/** What deleting a run removed and kept (runner.Removed). */
export interface RemovedRun {
  run: Run;
  reports?: string[];
  kept_branch?: string;
  bytes: number;
}

/** A run as `crew api runs` lists it (runner.Status). */
export interface RunSummary {
  run: Run;
  runner: "running" | "stopped";
  /** The run should be making progress but its runner stopped: resume or cancel it. */
  interrupted?: boolean;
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

// ---- sessions ------------------------------------------------------------------

const SESSION_PREFIX = "session:";

/** Whether the run is a session: a conversation with one supervisor rather than a fixed goal. */
export function isSession(r: Pick<Run, "source">): boolean {
  return (r.source ?? "").startsWith(SESSION_PREFIX);
}

/** The supervisor a session talks with; "" for a run. */
export function sessionLead(r: Pick<Run, "source">): string {
  return isSession(r) ? (r.source ?? "").slice(SESSION_PREFIX.length) : "";
}

/** A session's requests (the top-level plan tasks), oldest first. */
export function sessionRequests(s: Snapshot): Task[] {
  return (s.tasks ?? []).filter((t) => t.kind === "plan" && !t.parent_id).sort((a, b) => a.seq - b.seq);
}

/** The tasks of a session's request: those made from it on, until the next request. */
export function requestTasks(s: Snapshot, req: Task): Task[] {
  const next = sessionRequests(s).find((r) => r.seq > req.seq);
  return (s.tasks ?? []).filter((t) => t.seq >= req.seq && (!next || t.seq < next.seq));
}

/** Whether a session's team is still working on a request. */
export function sessionBusy(s: Snapshot): boolean {
  return (s.tasks ?? []).some((t) => !taskDone(t.state));
}

/** The supervisors a session can be started with, in the team file's order. */
export function teamSupervisors(team: Team | null | undefined): string[] {
  if (!team) {
    return [];
  }
  const order = team.agent_order ?? Object.keys(team.agents ?? {});
  return order.filter((n) => {
    const a = team.agents?.[n];
    return !!a && a.role === "supervisor" && (!a.permissions || a.permissions === "plan");
  });
}

export interface StartSessionResult {
  run_id: string;
  branch: string;
  base: string;
  supervisor: string;
  warnings: string[];
  /** Set when the session started but the first message was not sent. */
  message_error?: string;
}

export function isTerminal(s: RunStatus): boolean {
  return s === "cancelled" || s === "completed" || s === "failed";
}

export function taskDone(s: TaskState): boolean {
  return s === "completed" || s === "failed" || s === "cancelled";
}

// ---- stages ---------------------------------------------------------------

export type Stage = "Plan" | "Build" | "Review" | "Check" | "Other";

/** The supervisor's check of the combined result comes after review. */
export const STAGES: Stage[] = ["Plan", "Build", "Review", "Check", "Other"];

export function stageOf(kind: TaskKind): Stage {
  switch (kind) {
    case "plan":
      return "Plan";
    case "implement":
      return "Build";
    case "review":
      return "Review";
    case "check":
      return "Check";
  }
  return "Other";
}

/** The supervisor's own answer to a question; it takes the place of Build. */
export function isAnswer(t: Task): boolean {
  return t.kind === "implement" && t.title.startsWith("Answer: ");
}

/** A stage's name for its tasks: a build stage holding only the supervisor's answer reads "Answer". */
export function stageName(stage: Stage, ts: Task[]): string {
  return stage === "Build" && ts.length > 0 && ts.every(isAnswer) ? "Answer" : stage;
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

/** A task's title without a leading "Kind: " the supervisor may have added. */
export function taskTitle(t: Task): string {
  const m = /^(plan|implement|review|general|answer)\s*:\s*/i.exec(t.title);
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
    case "ci_fix":
      return a.action; // "Send the CI failure on PR #7 (test) to developer for a fix"
  }
  return a.action;
}

/** The stage a run is in now, for one-line summaries. */
export function currentStage(s: Snapshot): string {
  if (s.ci && !ciDone(s.ci)) {
    return "CI";
  }
  let last = "";
  for (const [stage, ts] of groupByStage(s.tasks ?? [])) {
    const st = stageState(ts);
    if (st === "active" || st === "needs attention" || st === "waiting") {
      return stageName(stage, ts);
    }
    if (st !== "done") {
      last ||= stageName(stage, ts);
    }
  }
  return last;
}

// ---- tones ------------------------------------------------------------------

/** How an agent's state reads: "waiting_limit" is an agent waiting out a usage limit. */
export function agentStateLabel(state: string): string {
  return state === "waiting_limit" ? "usage limit" : state.replace(/_/g, " ");
}

export function runTone(s: RunStatus): Tone {
  switch (s) {
    case "running":
      return "active";
    case "paused":
    case "blocked":
      return "warn";
    case "completed":
      return "good";
    case "failed":
      return "bad";
    case "cancelled":
    case "cancelling":
      return "dim";
  }
  return "none";
}

export function taskTone(s: TaskState): Tone {
  switch (s) {
    case "running":
    case "reviewing":
      return "active";
    case "waiting":
    case "changes_requested":
    case "blocked":
      return "warn";
    case "completed":
      return "good";
    case "failed":
      return "bad";
    case "cancelled":
      return "dim";
  }
  return "none";
}

/** One-character marks for task states. */
export const TASK_SYM: Record<TaskState, string> = {
  queued: "○",
  running: "●",
  waiting: "◐",
  ready_for_review: "◎",
  reviewing: "◉",
  changes_requested: "↻",
  blocked: "!",
  completed: "✓",
  failed: "✗",
  cancelled: "–",
};

export function stageMark(state: string): Mark {
  switch (state) {
    case "done":
      return { sym: "✓", word: "done", tone: "good", icon: "pass" };
    case "active":
      return { sym: "●", word: "active", tone: "active", icon: "sync~spin" };
    case "needs attention":
      return { sym: "!", word: "needs attention", tone: "warn", icon: "warning" };
    case "waiting":
      return { sym: "◐", word: "waiting", tone: "warn", icon: "watch" };
  }
  return { sym: "○", word: state, tone: "none", icon: "circle-large-outline" };
}

export function severityTone(s: string): Tone {
  switch (s.toLowerCase()) {
    case "critical":
    case "blocker":
    case "major":
      return "bad";
    case "minor":
    case "warning":
      return "warn";
  }
  return "dim";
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
