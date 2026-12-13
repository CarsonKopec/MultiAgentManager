// How a run's state reads in lists: a label, a tone and whether it is live.

import { RunSummary, Tone, isTerminal, runTone } from "../../../editors/vscode/src/model";

export interface RunState {
  label: string;
  tone: Tone;
  /** A runner is serving the run right now. */
  live: boolean;
  /** Approvals and questions waiting for the human. */
  needs: number;
}

export function runState(r: RunSummary): RunState {
  const needs = (r.pending_approvals ?? 0) + (r.open_human_questions ?? 0);
  const active = !isTerminal(r.run.status);
  const live = active && r.runner === "running";
  if (r.interrupted && active && !live) {
    return { label: "interrupted", tone: "warn", live: false, needs };
  }
  if (needs > 0 && active) {
    return { label: "needs you", tone: "warn", live, needs };
  }
  return { label: r.run.status, tone: runTone(r.run.status), live, needs };
}

/** Sorts runs for a list: those needing the human first, then active, then newest. */
export function byAttention(a: RunSummary, b: RunSummary): number {
  const rank = (r: RunSummary) => {
    const s = runState(r);
    return s.needs > 0 && !isTerminal(r.run.status) ? 0 : s.label === "interrupted" ? 1 : !isTerminal(r.run.status) ? 2 : 3;
  };
  return rank(a) - rank(b) || b.run.created_at.localeCompare(a.run.created_at);
}
