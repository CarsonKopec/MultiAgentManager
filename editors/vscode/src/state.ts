// Run state shared by the views: the run list, snapshots and live watches.

import * as vscode from "vscode";
import { CrewClient } from "./api";
import { AgentEvent, Approval, HUMAN, Question, RunSummary, Snapshot, isTerminal } from "./model";

export interface PendingItem {
  run: string;
  approval?: Approval;
  question?: Question;
}

export class CrewState implements vscode.Disposable {
  runs: RunSummary[] = [];
  readonly snapshots = new Map<string, Snapshot>();
  /** Runs whose events are streaming (a runner is serving them). */
  readonly live = new Set<string>();
  error = "";

  private readonly changed = new vscode.EventEmitter<string | undefined>();
  /** Fires with a run id when that run changed, or undefined for the run list. */
  readonly onDidChange = this.changed.event;
  private readonly events = new vscode.EventEmitter<{ run: string; event: AgentEvent }>();
  readonly onEvent = this.events.event;

  private readonly timers = new Map<string, NodeJS.Timeout>();
  private readonly loading = new Map<string, Promise<Snapshot | undefined>>();
  private refreshing?: Promise<void>;
  private disposed = false;

  constructor(
    readonly client: CrewClient,
    private readonly log: (line: string) => void,
  ) {
    client.on("event", (run: string, event: AgentEvent) => {
      this.events.fire({ run, event });
      this.scheduleSnapshot(run);
      if (event.type === "run.status") {
        this.refreshRuns();
      }
    });
    client.on("reset", (run: string) => this.scheduleSnapshot(run, 0));
    client.on("lost", (run: string) => {
      this.live.delete(run);
      this.scheduleSnapshot(run, 0);
      this.refreshRuns();
    });
    client.on("exit", (err: Error) => {
      this.log(err.message);
      this.live.clear();
      this.loading.clear();
      this.changed.fire(undefined);
    });
  }

  private repos(): string[] | undefined {
    if (vscode.workspace.getConfiguration("crew").get<boolean>("allRepositories")) {
      return undefined;
    }
    return (vscode.workspace.workspaceFolders ?? []).filter((f) => f.uri.scheme === "file").map((f) => f.uri.fsPath);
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
      const repos = this.repos();
      const lists = repos === undefined ? [await this.client.runs(undefined, 100)] : await Promise.all(repos.map((r) => this.client.runs(r, 50)));
      const byId = new Map<string, RunSummary>();
      for (const l of lists) {
        for (const r of l) {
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
    if (!this.disposed) {
      this.changed.fire(undefined);
    }
  }

  summary(run: string): RunSummary | undefined {
    return this.runs.find((r) => r.run.id === run);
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
        if (!this.disposed) {
          this.changed.fire(run);
        }
      }
    })();
    this.loading.set(run, p);
    return p;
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
    }
  }

  /** Decisions waiting for the human across loaded runs. */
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

  dispose(): void {
    this.disposed = true;
    for (const t of this.timers.values()) {
      clearTimeout(t);
    }
    this.changed.dispose();
    this.events.dispose();
  }
}
