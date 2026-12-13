// What the operator can do to a run, shared by the run view, the sidebar and
// the "needs you" list. Ported from the VS Code extension's commands.

import { Artifact, Snapshot, approvalLabel, extendChoices, firstLine, isTerminal, shortRev, taskTitle } from "../../../editors/vscode/src/model";
import { app } from "./bridge";
import type { Ctx } from "./context";
import { joinPath, parseLocation } from "./paths";
import { choose, confirm, h, prompt, toast } from "./ui";

/** Approves a pending approval after showing what it allows. */
export async function approve(ctx: Ctx, run: string, approvalId: string): Promise<void> {
  const s = await ctx.store.snapshot(run);
  const a = s.approvals?.find((x) => x.id === approvalId);
  if (!a || a.status !== "pending") {
    toast("This approval is no longer pending.");
    return;
  }
  const rows: (Node | null)[] = [
    a.target ? h("div", {}, h("span", { class: "muted" }, "Target: "), a.target) : null,
    a.revision ? h("div", {}, h("span", { class: "muted" }, "Revision: "), h("code", {}, shortRev(a.revision))) : null,
    a.args !== undefined && a.args !== null ? h("pre", { class: "output small" }, JSON.stringify(a.args, null, 2).slice(0, 4000)) : null,
    h("div", { class: "muted" }, `Requested by ${a.requester}.`),
  ];
  const pick = await confirm({
    title: `Approve: ${approvalLabel(a)}?`,
    detail: h("div", { class: "detail" }, rows),
    ok: "Approve",
    extra: a.kind === "plan" ? "Show plan" : undefined,
  });
  if (pick === "extra") {
    ctx.nav({ view: "doc", run, kind: "plan" });
    return;
  }
  if (pick !== "ok") {
    return;
  }
  await ctx.client.decide(run, a.id, true);
  toast("Approved", "good");
  await ctx.store.afterAction(run);
}

/** Rejects a pending approval with a note for the agent. */
export async function reject(ctx: Ctx, run: string, approvalId: string): Promise<void> {
  const s = await ctx.store.snapshot(run);
  const a = s.approvals?.find((x) => x.id === approvalId);
  if (!a || a.status !== "pending") {
    toast("This approval is no longer pending.");
    return;
  }
  const note = await prompt({
    title: a.kind === "ci_fix" ? "Leave the CI failure unfixed" : `Reject: ${approvalLabel(a)}`,
    prompt:
      a.kind === "plan"
        ? "What should the supervisor change? The agent sees this note."
        : a.kind === "ci_fix"
          ? "The run finishes with CI failing. Add a note for the record (optional)."
          : "Why? The agent sees this note.",
    multiline: true,
    ok: a.kind === "ci_fix" ? "Leave it" : "Reject",
  });
  if (note === undefined) {
    return;
  }
  await ctx.client.decide(run, a.id, false, note);
  toast("Rejected");
  await ctx.store.afterAction(run);
}

/** Answers a question an agent asked the human. */
export async function reply(ctx: Ctx, run: string, questionId: string): Promise<void> {
  const s = await ctx.store.snapshot(run);
  const q = s.questions?.find((x) => x.id === questionId);
  if (!q || q.status !== "open") {
    toast("This question has already been answered.");
    return;
  }
  const text = await prompt({
    title: `Reply to ${q.asker}`,
    prompt: q.text,
    multiline: true,
    ok: "Send reply",
    validate: (v) => (v.trim() ? "" : "Write an answer"),
  });
  if (!text) {
    return;
  }
  await ctx.client.reply(run, q.id, text);
  toast("Reply sent", "good");
  await ctx.store.afterAction(run);
}

export async function control(ctx: Ctx, run: string, action: "pause" | "resume" | "cancel"): Promise<void> {
  if (action === "cancel") {
    const ok = await confirm({
      title: `Cancel run ${run}?`,
      detail: "Agents stop and the run ends as cancelled. Its branch and commits stay.",
      ok: "Cancel run",
      danger: true,
    });
    if (ok !== "ok") {
      return;
    }
  }
  await ctx.client.control(run, action);
  toast(action === "pause" ? "Paused" : action === "resume" ? "Resumed" : "Cancelling…");
  await ctx.store.afterAction(run);
}

export async function extend(ctx: Ctx, run: string): Promise<void> {
  const s = await ctx.store.snapshot(run);
  const choices = extendChoices(s.limits);
  if (!choices.length) {
    toast("This run has no limits left to extend.");
    return;
  }
  const items = choices.map((c) => ({ label: c.label, description: c.description, value: c }));
  const pick = await choose("Extend the run's limits", items, "Add more, or switch a limit off. A run stopped by a limit resumes.");
  if (!pick) {
    return;
  }
  await ctx.client.extend(run, pick.t, pick.m, pick.r, pick.c);
  toast(pick.label.startsWith("No ") ? `${pick.label} for this run` : "Limits extended", "good");
  await ctx.store.afterAction(run);
}

/** Deletes a finished run after confirming; its reports are kept. */
export async function deleteRun(ctx: Ctx, run: string): Promise<boolean> {
  const sum = ctx.store.summary(run);
  if (sum && !isTerminal(sum.run.status)) {
    toast("Only finished runs can be deleted. Cancel the run first.", "bad");
    return false;
  }
  const ok = await confirm({
    title: `Delete run ${run}?`,
    detail: "Its worktree, checkouts, logs and records are deleted. Reviewed reports and answers are kept in .crew/reports. Its branch is kept if it has commits that are not merged or pushed.",
    ok: "Delete run",
    danger: true,
  });
  if (ok !== "ok") {
    return false;
  }
  const res = await ctx.client.deleteRun(run);
  await ctx.store.forget(run);
  const notes = [...(res.reports ?? []).map((p) => `kept ${p}`), ...(res.kept_branch ? [`kept branch ${res.kept_branch}`] : [])];
  toast(`Deleted ${run}${notes.length ? ` (${notes.join("; ")})` : ""}`, "good", 6000);
  return true;
}

/** Merges a finished run's approved work into the branch checked out in its repository. */
export async function apply(ctx: Ctx, run: string): Promise<void> {
  try {
    const st = await ctx.client.apply(run);
    toast(`Applied ${shortRev(st.commit)} to ${st.branch || "your folder"}`, "good");
  } finally {
    await ctx.store.afterAction(run);
  }
}

export async function retry(ctx: Ctx, run: string, task: string): Promise<void> {
  await ctx.client.retry(run, task);
  await ctx.store.afterAction(run);
}

export async function reassign(ctx: Ctx, run: string, task: string): Promise<void> {
  const s = await ctx.store.snapshot(run);
  const t = s.tasks?.find((x) => x.id === task);
  const to = await choose(
    `Reassign #${t?.seq ?? ""} to…`,
    (s.agents ?? []).map((a) => ({ label: a.name, description: `${a.role} · ${a.backend}${a.model ? ` · ${a.model}` : ""}`, value: a.name })),
  );
  if (!to) {
    return;
  }
  await ctx.client.reassign(run, task, to);
  await ctx.store.afterAction(run);
}

export async function addTask(ctx: Ctx, run: string): Promise<void> {
  const text = await prompt({
    title: "Add a task",
    prompt: "Describe the task. Attach files with @path (relative to the repository).",
    multiline: true,
    ok: "Add task",
    validate: (v) => (v.trim() ? "" : "Describe the task"),
  });
  if (!text) {
    return;
  }
  await ctx.client.createTask(run, text);
  await ctx.store.afterAction(run);
}

/** Opens a run's report, asking which when there are several. */
export async function showReport(ctx: Ctx, run: string, taskId = ""): Promise<void> {
  const s = await ctx.store.snapshot(run);
  let reports = (await ctx.client.artifacts(run)).filter((a) => a.kind === "report" && (!taskId || a.task_id === taskId));
  reports.sort((a, b) => b.created_at.localeCompare(a.created_at));
  // An answer with reviewer notes is saved again at the same revision: show the newest copy.
  reports = reports.filter((a, i) => !a.revision || reports.findIndex((b) => b.revision === a.revision) === i);
  if (reports.length === 0) {
    toast(`No report has been submitted${taskId ? " for this task" : ""} yet.`);
    return;
  }
  const reviewed = new Set((s.tasks ?? []).map((t) => t.reviewed_commit).filter(Boolean));
  const label = (a: Artifact) => {
    const t = s.tasks?.find((x) => x.id === a.task_id);
    return `${t ? `#${t.seq} ` : ""}${a.name || "report"}${a.revision ? ` @ ${shortRev(a.revision)}` : ""}`;
  };
  let chosen: Artifact | undefined = reports[0];
  if (reports.length > 1) {
    reports = [...reports.filter((a) => reviewed.has(a.revision)), ...reports.filter((a) => !reviewed.has(a.revision))];
    chosen = await choose(
      "Choose a report",
      reports.map((a) => ({ label: label(a), description: reviewed.has(a.revision) ? "approved by review" : "earlier revision", value: a })),
    );
  }
  if (chosen) {
    ctx.nav({ view: "doc", run, kind: "artifact", id: chosen.id });
  }
}

/** Opens a task's conversation, asking which task when none is given. */
export async function showTimeline(ctx: Ctx, run: string, taskId = ""): Promise<void> {
  let id = taskId;
  if (!id) {
    const s = await ctx.store.snapshot(run);
    id =
      (await choose(
        "Choose a task",
        (s.tasks ?? []).map((t) => ({ label: `#${t.seq} ${firstLine(taskTitle(t), 70)}`, description: t.state, value: t.id })),
      )) ?? "";
  }
  if (id) {
    ctx.nav({ view: "doc", run, kind: "timeline", id });
  }
}

export async function showCILog(ctx: Ctx, run: string): Promise<void> {
  const s = await ctx.store.snapshot(run);
  const id = s.ci?.log_artifact;
  if (!id) {
    toast("This run has no CI failure log.");
    return;
  }
  ctx.nav({ view: "doc", run, kind: "log", id });
}

/** Opens "path:line" from a review finding in the run's worktree or repository. */
export async function openRunFile(s: Snapshot, loc: string): Promise<void> {
  const { rel, line } = parseLocation(loc);
  for (const root of [s.run.worktree_path, s.run.repo_path].filter(Boolean)) {
    try {
      await app().OpenFile(joinPath(root, rel), line);
      return;
    } catch {
      // Not in this root; try the next.
    }
  }
  throw new Error(`${rel} is not in the run's worktree or repository`);
}

export async function openTerminal(ctx: Ctx, run: string): Promise<void> {
  const s = ctx.store.summary(run)?.run ?? (await ctx.store.snapshot(run)).run;
  await app().OpenTerminal(run, s.repo_path);
}

export async function copy(text: string, what = text): Promise<void> {
  await app().CopyText(text);
  toast(`Copied ${what}`);
}
