// Run state shared by the views: the run list, snapshots and live watches.
// A port of the VS Code extension's CrewState without the vscode module.

import { AgentEvent, Approval, HUMAN, Question, RunSummary, Snapshot, isTerminal } from "../../../editors/vscode/src/model";
import { CrewClient } from "./client";
import { pathKey } from "./paths";

export interface PendingItem {
  run: string;
  approval?: Approval;
  question?: Question;
}

type Change = (run: string | undefined) => void;

export class Store {
  runs: RunSummary[] = [];
  readonly snapshots = new Map<string, Snapshot>();
  /** Runs whose events are streaming (a runner is serving them). */
  readonly live = new Set<string>();
  /** The last error loading the run list, or "". */
  error = "";
  /** Whether the run list has loaded once. */
  loaded = false;

  private readonly listeners = new Set<Change>();
  private readonly eventListeners = new Set<(run: string, ev: AgentEvent) => void>();
  private readonly timers = new Map<string, ReturnType<typeof setTimeout>>();
  private readonly loading = new Map<string, Promise<Snapshot | undefined>>();
  private refreshing?: Promise<void>;

  constructor(
    readonly client: CrewClient,
    /** Repositories to list besides those crew already knows. */
    private readonly extraRepos: () => string[],
    private readonly log: (line: string) => void,
  ) {
    client.on("event", (run, event) => {
      for (const l of this.eventListeners) {
        l(run, event);
      }
      this.scheduleSnapshot(run);
      if (event.type === "run.status") {
        void this.refreshRuns();
      }
    });
    client.on("reset", (run) => this.scheduleSnapshot(run, 0));
    client.on("lost", (run) => {
      this.live.delete(run);
      this.scheduleSnapshot(run, 0);
      void this.refreshRuns();
    });
    client.on("exit", (message) => {
      this.log(message);
      this.live.clear();
      this.loading.clear();
      this.fire(undefined);
    });
  }

  /** Calls cb with a run id when that run changed, or undefined for the list. */
  onChange(cb: Change): () => void {
    this.listeners.add(cb);
    return () => this.listeners.delete(cb);
  }

  onEvent(cb: (run: string, ev: AgentEvent) => void): () => void {
    this.eventListeners.add(cb);
    return () => this.eventListeners.delete(cb);
  }

  private fire(run: string | undefined): void {
    for (const l of this.listeners) {
      try {
        l(run);
      } catch (err) {
        console.error(err);
      }
    }
  }

  /** Reloads the run list and starts streaming runs whose runner is serving. */
  refreshRuns(): Promise<void> {
    if (!this.refreshing) {
      this.refreshing = this.doRefresh().finally(() => (this.refreshing = undefined));
    }
    return this.refreshing;
  }

  private async doRefresh(): Promise<void> {
    try {
      const lists = await Promise.all([this.client.runs(undefined, 300), ...this.extraRepos().map((r) => this.client.runs(r, 100).catch(() => [] as RunSummary[]))]);
      const byId = new Map<string, RunSummary>();
      for (const l of lists) {
        for (const r of l ?? []) {
          byId.set(r.run.id, r);
        }
      }
      this.runs = [...byId.values()].sort((a, b) => b.run.created_at.localeCompare(a.run.created_at));
      this.error = "";
      for (const r of this.runs) {
        if (r.runner === "running" && !this.live.has(r.run.id)) {
          void this.load(r.run.id);
        }
      }
    } catch (err) {
      this.error = (err as Error).message;
      this.log(`runs: ${this.error}`);
    }
    this.loaded = true;
    this.fire(undefined);
  }

  summary(run: string): RunSummary | undefined {
    return this.runs.find((r) => r.run.id === run);
  }

  /** The runs of one repository, newest first. */
  runsOf(repo: string): RunSummary[] {
    const k = pathKey(repo);
    return this.runs.filter((r) => pathKey(r.run.repo_path) === k);
  }

  /**
   * Loads a run's snapshot. The first load watches the run, which streams
   * its events when a runner serves it. With start, a stopped unfinished run
   * gets a runner first.
   */
  load(run: string, start = false): Promise<Snapshot | undefined> {
    const busy = this.loading.get(run);
    if (busy && !start) {
      return busy;
    }
    const p = (async () => {
      try {
        let snap: Snapshot;
        if (this.live.has(run) && !start) {
          snap = await this.client.snapshot(run);
        } else {
          const w = await this.client.watch(run, start);
          snap = w.snapshot;
          if (w.live) {
            this.live.add(run);
          }
        }
        this.snapshots.set(run, snap);
        this.patchSummary(snap);
        return snap;
      } catch (err) {
        this.log(`load ${run}: ${(err as Error).message}`);
        return undefined;
      } finally {
        this.loading.delete(run);
        this.fire(run);
      }
    })();
    this.loading.set(run, p);
    return p;
  }

  /** The run's snapshot, loading it if needed; throws when it cannot load. */
  async snapshot(run: string): Promise<Snapshot> {
    const s = this.snapshots.get(run) ?? (await this.load(run));
    if (!s) {
      throw new Error(`could not load run ${run}`);
    }
    return s;
  }

  /** Drops a deleted run and reloads the run list. */
  async forget(run: string): Promise<void> {
    this.live.delete(run);
    this.snapshots.delete(run);
    await this.refreshRuns();
  }

  /** Refreshes a run after an operation that may have started its runner. */
  async afterAction(run: string): Promise<void> {
    this.live.delete(run);
    await this.load(run);
    await this.refreshRuns();
  }

  private scheduleSnapshot(run: string, delay = 300): void {
    if (this.timers.has(run)) {
      return;
    }
    this.timers.set(
      run,
      setTimeout(() => {
        this.timers.delete(run);
        void this.load(run);
      }, delay),
    );
  }

  /** Keeps the run list's status and counters in step with a fresh snapshot. */
  private patchSummary(s: Snapshot): void {
    const r = this.summary(s.run.id);
    if (!r) {
      return;
    }
    r.run = s.run;
    r.pending_approvals = (s.approvals ?? []).filter((a) => a.status === "pending").length;
    r.open_human_questions = (s.questions ?? []).filter((q) => q.status === "open" && q.addressee === HUMAN).length;
    if (!this.live.has(s.run.id)) {
      r.runner = "stopped";
    } else if (!isTerminal(s.run.status)) {
      r.runner = "running";
      r.interrupted = false;
    }
  }

  /** Decisions waiting for the human across runs (loading runs that have some). */
  pending(): PendingItem[] {
    const out: PendingItem[] = [];
    for (const r of this.runs) {
      const s = this.snapshots.get(r.run.id);
      if (!s) {
        if (r.pending_approvals + r.open_human_questions > 0) {
          void this.load(r.run.id);
        }
        continue;
      }
      for (const a of s.approvals ?? []) {
        if (a.status === "pending") {
          out.push({ run: r.run.id, approval: a });
        }
      }
      for (const q of s.questions ?? []) {
        if (q.status === "open" && q.addressee === HUMAN) {
          out.push({ run: r.run.id, question: q });
        }
      }
    }
    return out;
  }
}
