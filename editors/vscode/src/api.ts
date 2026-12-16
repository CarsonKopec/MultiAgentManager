// Client for `crew api`, the JSON-lines protocol crew serves on stdin and
// stdout for editor integrations. This file has no vscode dependency so it
// can be tested with plain Node.

import { ChildProcessWithoutNullStreams, spawn } from "node:child_process";
import { EventEmitter } from "node:events";
import * as readline from "node:readline";
import type {
  AgentEvent,
  ApplyState,
  Artifact,
  BuildSpec,
  BuilderInfo,
  DiffView,
  ModelCatalog,
  RemovedRun,
  RunSummary,
  Snapshot,
  StartResult,
  StartSessionResult,
  TeamChange,
  TeamInfo,
  VersionInfo,
} from "./model";

/** The protocol version this client speaks; see `crew api`. */
export const API_VERSION = 1;

export interface ClientOptions {
  /** The crew executable. */
  path: string;
  /** CREW_HOME for the api process; empty keeps runs in each repository's .crew folder. */
  home?: string;
  /** Working directory of the api process. */
  cwd?: string;
  /** Receives diagnostic lines (stderr, restarts). */
  log?: (line: string) => void;
}

interface Pending {
  method: string;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
  timer?: NodeJS.Timeout;
}

export interface WatchResult {
  snapshot: Snapshot;
  live: boolean;
}

/**
 * CrewClient owns one `crew api` process and starts it on first use. If the
 * process exits, pending requests fail, "exit" is emitted, and the next
 * request starts a fresh process (watches must then be renewed).
 *
 * Events: "event" (run, AgentEvent), "reset" (run), "lost" (run), "exit" (Error).
 */
export class CrewClient extends EventEmitter {
  private proc?: ChildProcessWithoutNullStreams;
  private nextId = 1;
  private pending = new Map<number, Pending>();
  private stderrTail = "";
  private disposed = false;

  constructor(private readonly opts: ClientOptions) {
    super();
  }

  /** Whether an api process is currently running. */
  get running(): boolean {
    return this.proc !== undefined;
  }

  private ensure(): ChildProcessWithoutNullStreams {
    if (this.disposed) {
      throw new Error("crew client is disposed");
    }
    if (this.proc) {
      return this.proc;
    }
    const env = { ...process.env };
    if (this.opts.home) {
      env.CREW_HOME = this.opts.home;
    }
    const proc = spawn(this.opts.path, ["api"], {
      cwd: this.opts.cwd,
      env,
      windowsHide: true,
      stdio: ["pipe", "pipe", "pipe"],
    });
    this.proc = proc;
    this.stderrTail = "";
    const rl = readline.createInterface({ input: proc.stdout, crlfDelay: Infinity });
    rl.on("line", (line) => this.onLine(line));
    proc.stderr.setEncoding("utf8");
    proc.stderr.on("data", (chunk: string) => {
      this.stderrTail = (this.stderrTail + chunk).slice(-2000);
      for (const l of chunk.split(/\r?\n/)) {
        if (l.trim()) {
          this.opts.log?.(`crew api: ${l}`);
        }
      }
    });
    let ended = false;
    const end = (err: Error) => {
      if (ended) {
        return;
      }
      ended = true;
      if (this.proc === proc) {
        this.proc = undefined;
      }
      for (const [id, p] of this.pending) {
        clearTimeout(p.timer);
        p.reject(err);
        this.pending.delete(id);
      }
      if (!this.disposed) {
        this.emit("exit", err);
      }
    };
    proc.on("error", (err: NodeJS.ErrnoException) => {
      if (err.code === "ENOENT") {
        end(new Error(`crew executable not found: ${this.opts.path}. Install crew or set crew.path.`));
      } else {
        end(err);
      }
    });
    proc.on("exit", (code, signal) => {
      const tail = this.stderrTail.trim();
      const why = signal ? `signal ${signal}` : `code ${code}`;
      end(new Error(`crew api exited (${why})${tail ? ": " + tail : ""}`));
    });
    proc.stdin.on("error", () => {
      /* reported through exit */
    });
    return proc;
  }

  private onLine(line: string): void {
    if (!line.trim()) {
      return;
    }
    let msg: {
      id?: number;
      result?: unknown;
      error?: string;
      run?: string;
      event?: AgentEvent;
      reset?: boolean;
      lost?: boolean;
    };
    try {
      msg = JSON.parse(line);
    } catch {
      this.opts.log?.(`crew api: unreadable line: ${line.slice(0, 200)}`);
      return;
    }
    if (msg.run) {
      if (msg.event) {
        this.emit("event", msg.run, msg.event);
      } else if (msg.reset) {
        this.emit("reset", msg.run);
      } else if (msg.lost) {
        this.emit("lost", msg.run);
      }
      return;
    }
    if (msg.id === undefined) {
      if (msg.error) {
        this.opts.log?.(`crew api: ${msg.error}`);
      }
      return;
    }
    const p = this.pending.get(msg.id);
    if (!p) {
      return;
    }
    this.pending.delete(msg.id);
    clearTimeout(p.timer);
    if (msg.error) {
      p.reject(new Error(msg.error));
    } else {
      p.resolve(msg.result ?? null);
    }
  }

  /** Sends one request and resolves with its result. */
  request<T>(method: string, params: Record<string, unknown> = {}, timeoutMs = 60_000): Promise<T> {
    let proc: ChildProcessWithoutNullStreams;
    try {
      proc = this.ensure();
    } catch (err) {
      return Promise.reject(err);
    }
    const id = this.nextId++;
    return new Promise<T>((resolve, reject) => {
      const p: Pending = { method, resolve: resolve as (v: unknown) => void, reject };
      if (timeoutMs > 0) {
        p.timer = setTimeout(() => {
          this.pending.delete(id);
          reject(new Error(`crew api: ${method} timed out after ${Math.round(timeoutMs / 1000)}s`));
        }, timeoutMs);
      }
      this.pending.set(id, p);
      proc.stdin.write(JSON.stringify({ id, method, params }) + "\n");
    });
  }

  // ---- typed methods ------------------------------------------------------

  version(): Promise<VersionInfo> {
    return this.request("version");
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

  events(run: string, cursor = 0, limit = 500): Promise<AgentEvent[]> {
    return this.request("events", { run, cursor, limit });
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

  /**
   * Changes values in the team file in place. ifHash (from team) makes crew
   * refuse when the file changed on disk since; an invalid result is refused.
   */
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

  dispose(): void {
    this.disposed = true;
    const proc = this.proc;
    this.proc = undefined;
    for (const [id, p] of this.pending) {
      clearTimeout(p.timer);
      p.reject(new Error("crew client is disposed"));
      this.pending.delete(id);
    }
    if (proc) {
      // Closing stdin ends `crew api` cleanly; kill it if it lingers.
      proc.stdin.end();
      const t = setTimeout(() => proc.kill(), 2000);
      proc.once("exit", () => clearTimeout(t));
    }
    this.removeAllListeners();
  }
}

let keySeq = 0;

function idempotencyKey(kind: string): string {
  keySeq++;
  return `vscode-${kind}-${Date.now().toString(36)}-${process.pid}-${keySeq}`;
}
