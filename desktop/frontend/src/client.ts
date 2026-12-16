// Client for `crew api` through the Go side, with the same methods as the VS
// Code extension's CrewClient (editors/vscode/src/api.ts).

import type { AgentEvent, ApplyState, Artifact, BuildSpec, BuilderInfo, DiffView, ModelCatalog, RemovedRun, RunSummary, Snapshot, StartResult, StartSessionResult, TeamChange, TeamInfo, VersionInfo } from "../../../editors/vscode/src/model";
import { app, asError, on } from "./bridge";

/** The protocol version this client speaks; see `crew api`. */
export const API_VERSION = 1;

export interface WatchResult {
  snapshot: Snapshot;
  live: boolean;
}

type Listener = (...args: any[]) => void;

/**
 * CrewClient sends requests to the `crew api` process the Go side keeps.
 * Events: "event" (run, AgentEvent), "reset" (run), "lost" (run), "exit" (message).
 */
export class CrewClient {
  private listeners = new Map<string, Set<Listener>>();
  private offs: (() => void)[] = [];

  constructor() {
    this.offs.push(
      on("crew:push", (line) => this.onPush(String(line))),
      on("crew:exit", (msg) => this.emit("exit", String(msg))),
    );
  }

  on(name: "event", cb: (run: string, ev: AgentEvent) => void): void;
  on(name: "reset" | "lost", cb: (run: string) => void): void;
  on(name: "exit", cb: (message: string) => void): void;
  on(name: string, cb: Listener): void {
    let set = this.listeners.get(name);
    if (!set) {
      set = new Set();
      this.listeners.set(name, set);
    }
    set.add(cb);
  }

  private emit(name: string, ...args: unknown[]): void {
    for (const cb of this.listeners.get(name) ?? []) {
      try {
        cb(...args);
      } catch (err) {
        console.error(err);
      }
    }
  }

  private onPush(line: string): void {
    let msg: { run?: string; event?: AgentEvent; reset?: boolean; lost?: boolean };
    try {
      msg = JSON.parse(line);
    } catch {
      return;
    }
    if (!msg.run) {
      return;
    }
    if (msg.event) {
      this.emit("event", msg.run, msg.event);
    } else if (msg.reset) {
      this.emit("reset", msg.run);
    } else if (msg.lost) {
      this.emit("lost", msg.run);
    }
  }

  /** Sends one request and resolves with its result. */
  async request<T>(method: string, params: Record<string, unknown> = {}, timeoutMs = 60_000): Promise<T> {
    let out: string;
    try {
      out = await app().Call(method, JSON.stringify(params), timeoutMs);
    } catch (err) {
      throw asError(err);
    }
    return (out ? JSON.parse(out) : null) as T;
  }

  version(): Promise<VersionInfo> {
    return this.request("version", {}, 20_000);
  }

  runs(repo?: string, limit = 50): Promise<RunSummary[]> {
    return this.request("runs", { repo: repo ?? "", limit });
  }

  /** Creates a run in repo and starts its runner. @path in task attaches files. */
  start(repo: string, task: string): Promise<StartResult> {
    return this.request("start", { repo, task }, 180_000);
  }

  /**
   * Starts a session in repo: a conversation with one of the team's
   * supervisors (the team's default when supervisor is empty). message, if
   * any, is the first thing said to it.
   */
  startSession(repo: string, opts: { supervisor?: string; message?: string; title?: string } = {}): Promise<StartSessionResult> {
    return this.request("start_session", { repo, supervisor: opts.supervisor ?? "", message: opts.message ?? "", title: opts.title ?? "" }, 180_000);
  }

  /** Closes a session the human is done with; refused while work is going. */
  endSession(run: string): Promise<void> {
    return this.request("end_session", { run });
  }

  /** Asks to push a session's reviewed work and open or update its draft pull request. */
  publish(run: string): Promise<{ message: string }> {
    return this.request("publish", { run }, 180_000);
  }

  /** Streams a run's events. With start, a stopped unfinished run gets a runner. */
  watch(run: string, start = false): Promise<WatchResult> {
    return this.request("watch", { run, start }, 60_000);
  }

  unwatch(run: string): Promise<void> {
    return this.request("unwatch", { run });
  }

  snapshot(run: string): Promise<Snapshot> {
    return this.request("snapshot", { run });
  }

  timeline(run: string, taskId: string, limit = 600): Promise<AgentEvent[]> {
    return this.request("timeline", { run, task_id: taskId, limit });
  }

  diff(run: string, taskId = ""): Promise<DiffView> {
    return this.request("diff", { run, task_id: taskId });
  }

  artifacts(run: string): Promise<Artifact[]> {
    return this.request("artifacts", { run });
  }

  artifact(run: string, id: string, offset = 0, limit = 4 << 20): Promise<{ text: string; size: number; offset: number }> {
    return this.request("artifact", { run, id, offset, limit });
  }

  createTask(run: string, text: string): Promise<unknown> {
    return this.request("create_task", { run, text });
  }

  message(run: string, to: string, text: string, taskId = ""): Promise<unknown> {
    return this.request("message", { run, to, text, task_id: taskId, key: idempotencyKey("msg") });
  }

  reply(run: string, questionId: string, text: string): Promise<unknown> {
    return this.request("reply", { run, question_id: questionId, text, key: idempotencyKey("reply") });
  }

  decide(run: string, approvalId: string, approve: boolean, note = "", edited = ""): Promise<void> {
    return this.request("decide", { run, approval_id: approvalId, approve, note, edited });
  }

  /** Removes a finished run; its reviewed reports are kept in .crew/reports. */
  deleteRun(run: string, deleteBranch = false): Promise<RemovedRun> {
    return this.request("delete_run", { run, delete_branch: deleteBranch }, 120_000);
  }

  control(run: string, action: "pause" | "resume" | "cancel"): Promise<void> {
    return this.request(action, { run });
  }

  retry(run: string, taskId: string): Promise<void> {
    return this.request("retry", { run, task_id: taskId });
  }

  reassign(run: string, taskId: string, agent: string): Promise<void> {
    return this.request("reassign", { run, task_id: taskId, agent });
  }

  extend(run: string, turns: number, minutes: number, revisions: number, costUSD = 0): Promise<void> {
    return this.request("extend", { run, turns, minutes, revisions, cost_usd: costUSD });
  }

  /** Merges a finished run's approved work into the branch checked out in its repository. */
  apply(run: string): Promise<ApplyState> {
    return this.request("apply", { run });
  }

  /** The repository's team file with its effective values. */
  team(repo: string, path = ""): Promise<TeamInfo> {
    return this.request("team", { repo, path });
  }

  /** Changes values in the team file in place; see `crew api` set_team. */
  setTeam(repo: string, changes: TeamChange[], ifHash = "", path = ""): Promise<TeamInfo> {
    return this.request("set_team", { repo, path, changes, if_hash: ifHash });
  }

  /**
   * The models each backend offers, with their specs. Lists come from a
   * cache of a few hours unless refresh asks every backend again.
   */
  models(repo: string, path = "", refresh = false): Promise<ModelCatalog> {
    return this.request("models", { repo, path, refresh });
  }

  /**
   * What the Build a team page is made from: the presets, the kinds of
   * agent, and each AI's models. cached answers at once from the model lists
   * crew already has; refresh asks every AI again.
   */
  teamBuilder(repo: string, opts: { cached?: boolean; refresh?: boolean } = {}): Promise<BuilderInfo> {
    return this.request("team_builder", { repo, cached: !!opts.cached, refresh: !!opts.refresh }, 120_000);
  }

  /** Writes the team file a builder spec makes; an existing file is replaced only with replace. */
  buildTeam(repo: string, spec: BuildSpec, replace = false): Promise<TeamInfo> {
    return this.request("build_team", { repo, spec, replace });
  }
}

let keySeq = 0;

function idempotencyKey(kind: string): string {
  keySeq++;
  return `desktop-${kind}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}-${keySeq}`;
}
