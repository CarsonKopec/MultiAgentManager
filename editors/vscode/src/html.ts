// HTML for the webviews: the run dashboard, the team settings editor and the
// Build a team page. Pure functions of crew's JSON, so they can be tested
// with plain Node. The pages' scripts (media/run.js, media/team.js) only
// route clicks and track unsaved edits; every bit of markup is built here,
// except the builder's agent rows, which media/builder.js makes as counts
// change.

import {
  AGENT_KINDS,
  Agent,
  BuilderInfo,
  backendLabel,
  countsText,
  BackendModels,
  ModelCatalog,
  ModelInfo,
  Approval,
  CIStatus,
  MCPServer,
  Mark,
  Message,
  Question,
  Snapshot,
  TASK_SYM,
  Task,
  Team,
  TeamAgent,
  TeamInfo,
  Tone,
  agentName,
  agentStateLabel,
  approvalLabel,
  checkLabel,
  checkMark,
  ciMark,
  duration,
  firstLine,
  groupByStage,
  NO_LIMIT,
  isAnswer,
  isSession,
  limitOf,
  requestTasks,
  sessionBusy,
  sessionLead,
  sessionRequests,
  stageName,
  isTerminal,
  prLabel,
  runTone,
  serverEnvRefs,
  severityTone,
  shortRev,
  stageMark,
  stageState,
  taskTitle,
  taskTone,
} from "./model";
import { type KeyList, type KeyStatus, keyOrder, keyState } from "./envkeys";

/** Escapes text for HTML element content and attribute values. */
export function esc(s: unknown): string {
  return String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]!);
}

function attrs(a: Record<string, string | number | boolean | undefined>): string {
  return Object.entries(a)
    .filter(([, v]) => v !== undefined && v !== false)
    .map(([k, v]) => (v === true ? ` ${k}` : ` ${k}="${esc(v)}"`))
    .join("");
}

function button(label: string, cmd: string, opts: { arg?: string; kind?: "primary" | "secondary" | "ghost" | "danger"; title?: string; small?: boolean } = {}): string {
  return `<button${attrs({ class: `btn ${opts.kind ?? "secondary"}${opts.small ? " small" : ""}`, "data-cmd": cmd, "data-arg": opts.arg, title: opts.title })}>${esc(label)}</button>`;
}

function pill(text: string, tone: Tone, sym = ""): string {
  return `<span class="pill tone-${tone}">${sym ? `<span class="sym">${esc(sym)}</span>` : ""}${esc(text)}</span>`;
}

export function ago(iso: string | undefined, now = Date.now()): string {
  if (!iso) {
    return "";
  }
  const ms = now - new Date(iso).getTime();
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
  return h < 48 ? `${h}h ago` : `${Math.round(h / 24)}d ago`;
}

function compact(n: number): string {
  if (n >= 1_000_000) {
    return `${(n / 1_000_000).toFixed(1)}M`;
  }
  if (n >= 1000) {
    return `${(n / 1000).toFixed(1)}k`;
  }
  return String(n);
}

// ---- run dashboard -----------------------------------------------------------

export interface RunPageOptions {
  /** Whether a runner serves the run (its events stream). */
  live: boolean;
  /** The run should be making progress but its runner stopped. */
  interrupted?: boolean;
  now?: number;
}

/** The run dashboard's content (the part inside <main>). */
export function runPage(s: Snapshot, opts: RunPageOptions): string {
  if (isSession(s.run)) {
    return sessionPage(s, opts);
  }
  const now = opts.now ?? Date.now();
  return [hero(s, opts, now), pipelineSteps(s), decisions(s, now), applyCard(s, now), `<div class="grid">`, tasksCard(s), ciCard(s, now), usageCard(s, now), agentsCard(s), `</div>`].join("\n");
}

// ---- sessions ------------------------------------------------------------------

/**
 * A session's page: the conversation with its supervisor, what the team is
 * working on, and what waits for the human (plan approvals, questions, the
 * finished work to apply).
 */
export function sessionPage(s: Snapshot, opts: RunPageOptions): string {
  const now = opts.now ?? Date.now();
  return [sessionHero(s, opts, now), sessionWork(s, now), chat(s, now), decisions(s, now), applyCard(s, now)].join("\n");
}

function sessionHero(s: Snapshot, opts: RunPageOptions, now: number): string {
  const r = s.run;
  const lead = sessionLead(r);
  const active = !isTerminal(r.status);
  const live = opts.live && active;
  const stuck = !!opts.interrupted && active && !live;
  const busy = sessionBusy(s);
  const built = (s.tasks ?? []).some((t) => t.kind === "implement" && t.state === "completed");
  const actions: string[] = [];
  if (r.pr_url) {
    actions.push(button("Pull request", "openUrl", { arg: r.pr_url, kind: "ghost", title: r.pr_url }));
  }
  if (built) {
    actions.push(button("Changes", "diff", { kind: "ghost", title: "Show the session's changes" }));
  }
  actions.push(button("Terminal UI", "terminal", { kind: "ghost", title: "Open crew attach in a terminal" }));
  if (active) {
    actions.push(`<span class="sep"></span>`);
    if (built && !busy) {
      actions.push(
        button(r.pr_url ? "Update pull request" : "Open draft pull request", "publish", {
          kind: "ghost",
          title: "Push the reviewed work and open or update a draft pull request (with approval if the team asks for it)",
        }),
      );
    }
    if (stuck || r.status === "paused" || r.status === "blocked") {
      actions.push(button("Resume", "resume", { kind: "primary", title: "Start a runner and continue the work" }));
    } else if (busy) {
      actions.push(button("Pause", "pause", { kind: "ghost" }));
    }
    if (busy) {
      actions.push(button("Extend…", "extend", { kind: "ghost", title: "Give this request more turns, review rounds or budget" }));
      actions.push(button("Cancel…", "cancel", { kind: "danger", title: "Stop the work and end the session" }));
    } else {
      actions.push(button("End session…", "endSession", { kind: "ghost", title: "Close the session; its branch and work stay" }));
    }
  }
  const usage = [`${r.total_turns} turn${r.total_turns === 1 ? "" : "s"}`];
  if (r.cost_known) {
    usage.push(`$${r.cost_usd.toFixed(2)}`);
  }
  if (r.input_tokens + r.output_tokens > 0) {
    usage.push(`${compact(r.input_tokens + r.output_tokens)} tokens`);
  }
  const started = r.started_at ?? r.created_at;
  let state: string;
  if (stuck) {
    state = `${pill("interrupted", "warn", "!")}<span class="muted">its runner stopped while the team was working; resume or cancel it</span>`;
  } else if (!active) {
    state = pill(r.status === "completed" ? "ended" : r.status, runTone(r.status));
  } else if (busy) {
    state = `${pill("working", "active", "●")}${live ? `<span class="live" title="A runner is serving this session; it updates live">live</span>` : ""}`;
  } else {
    state = `${pill("your turn", "good", "○")}<span class="muted">${live ? "" : `idle; your next message wakes ${esc(lead)}`}</span>`;
  }
  return `<header class="hero session-hero">
  <div class="hero-top">
    ${state}
    <span class="grow"></span>
    <button class="btn ghost small" data-cmd="settings" title="Edit the team settings for this repository">Team settings</button>
  </div>
  <h1 title="${esc(r.goal)}"><span class="avatar role-supervisor" aria-hidden="true">${esc(agentSym({ name: lead, role: "supervisor" }))}</span>${esc(firstLine(r.goal, 160) || `Session with ${lead}`)}</h1>
  <div class="meta">
    <span>Session with <b>${esc(lead)}</b></span>
    <span class="chip" data-cmd="copy" data-arg="${esc(r.id)}" title="Copy the session ID">${esc(r.id)}</span>
    <span title="The session's branch: every request's reviewed work builds on it">⎇ <code>${esc(r.branch)}</code> from <code>${esc(shortRev(r.base_commit))}</code></span>
    <span title="${esc(started)}">started ${esc(ago(started, now))}</span>
    <span>${esc(usage.join(" · "))}</span>
  </div>
  ${r.status_reason && !active ? `<p class="reason tone-${runTone(r.status)}">${esc(r.status_reason)}</p>` : ""}
  <div class="toolbar">${actions.join("")}</div>
</header>`;
}

/** The request the team is on (or did last), its steps and tasks, and the requests before it. */
function sessionWork(s: Snapshot, now: number): string {
  const reqs = sessionRequests(s);
  const cur = reqs[reqs.length - 1];
  if (!cur) {
    return "";
  }
  const busy = sessionBusy(s);
  const sub: Snapshot = { ...s, tasks: requestTasks(s, cur) };
  const m = stageMark(stageState(sub.tasks ?? []));
  const title = (t: Task) => firstLine(t.title.replace(/^Plan: /, ""), 90);
  const earlier = reqs
    .slice(0, -1)
    .reverse()
    .slice(0, 12)
    .map((t) => {
      const st = stageMark(stageState(requestTasks(s, t)));
      return `<div class="row" role="button" tabindex="0" data-cmd="timeline" data-arg="${esc(t.id)}" title="Open the conversation"><span class="mark tone-${st.tone}">${esc(st.sym)}</span><span class="row-main"><span class="row-title">${esc(title(t))}</span><span class="row-sub">${esc(ago(t.created_at, now))}</span></span><span class="pill small tone-${st.tone}">${esc(st.word)}</span></div>`;
    });
  return `<details class="card session-work" id="session-work"${busy ? " open" : ""}>
  <summary><b>${busy ? "Working on" : "Last request"}</b><span class="request-title">${esc(title(cur))}</span><span class="grow"></span><span class="pill small tone-${m.tone}">${esc(m.word)}</span></summary>
  ${pipelineSteps(sub)}
  <div class="grid">${tasksCard(sub)}${agentsCard(s)}${ciCard(s, now)}</div>
  ${earlier.length ? `<h3>Earlier requests</h3>${earlier.join("\n")}` : ""}
</details>`;
}

/** Whether the supervisor owes the human an answer: the human spoke last. */
function awaitingReply(s: Snapshot, now: number): boolean {
  const lead = sessionLead(s.run);
  const msgs = s.conversation ?? [];
  const last = msgs[msgs.length - 1];
  if (isTerminal(s.run.status) || !last || last.sender !== "human" || last.recipient !== lead) {
    return false;
  }
  const a = (s.agents ?? []).find((x) => x.name === lead);
  // A turn that ended without an answer leaves nothing to wait for.
  return a?.state === "running" || now - new Date(last.created_at).getTime() < 120_000;
}

function chat(s: Snapshot, now: number): string {
  const lead = sessionLead(s.run);
  const msgs = s.conversation ?? [];
  const items = msgs.map((m) => chatItem(s, m, now));
  if (awaitingReply(s, now)) {
    const running = (s.agents ?? []).find((x) => x.name === lead)?.state === "running";
    items.push(`<div class="msg them typing" id="typing">
  <div class="who"><span class="avatar mini role-supervisor">${esc(agentSym({ name: lead, role: "supervisor" }))}</span>${esc(lead)} <span class="muted small">${running ? "is answering" : "will answer next"}</span></div>
  <div class="bubble"><span class="dots" aria-label="${esc(lead)} is answering"><i></i><i></i><i></i></span><div class="stream"></div></div>
</div>`);
  }
  if (items.length === 0) {
    items.push(`<div class="chat-intro">
  <p><b>Talk with ${esc(lead)}.</b> Ask a question and ${esc(lead)} answers it. Ask for a change and ${esc(lead)} plans it and sends it to the workers. You approve the plan if the team asks for that, and crew tells you here when the reviewed work is ready.</p>
  <p class="muted small">Type @ to mention another agent, or @path to attach a file. Ask ${esc(lead)} for a pull request when you want one.</p>
</div>`);
  }
  return `<section class="chat" aria-label="Conversation with ${esc(lead)}">${items.join("\n")}</section>`;
}

/**
 * One message of the conversation. The user's and the agents' messages carry
 * their ID, so the page's script (media/run.js) can tell one that just
 * arrived from those it showed before and bring only that one in.
 */
function chatItem(s: Snapshot, m: Message, now: number): string {
  const when = `<span class="when" title="${esc(m.created_at)}">${esc(ago(m.created_at, now))}</span>`;
  if (m.sender === "human") {
    const lead = sessionLead(s.run);
    const to = m.recipient !== lead ? `to ${esc(m.recipient)} · ` : "";
    return `<div class="msg me" data-msg="${esc(m.id)}"><div class="bubble">${chatText(m.body)}</div><div class="meta-line">${to}${when}</div></div>`;
  }
  if (m.sender === "coordinator" || m.type === "system") {
    const tone = /^(Done|Published)\b/.test(m.body) ? "good" : /^Cancelled\b/.test(m.body) ? "dim" : /^Not finished\b/.test(m.body) ? "warn" : "none";
    return `<div class="msg note tone-${tone}"><span class="note-body">${chatText(m.body)}</span>${when}</div>`;
  }
  const a = (s.agents ?? []).find((x) => x.name === m.sender);
  const role = a?.role ?? "";
  const q = m.type === "question" ? (s.questions ?? []).find((x) => x.id === m.question_id) : undefined;
  const asks = m.type === "question" ? ` <span class="muted small">asks</span>` : "";
  const answer = q && q.status === "open" ? `<div class="msg-actions">${button("Reply…", "reply", { arg: q.id, kind: "primary", small: true })}</div>` : "";
  return `<div class="msg them" data-msg="${esc(m.id)}">
  <div class="who"><span class="avatar mini role-${esc(role)}">${esc(a ? agentSym(a) : "?")}</span>${esc(m.sender)}${asks}${when}</div>
  <div class="bubble">${chatText(m.body)}</div>${answer}
</div>`;
}

/**
 * A message's text as HTML: escaped, with ``` blocks and `code`, **bold**
 * and links. Line breaks are kept by the stylesheet.
 */
export function chatText(text: string): string {
  const out: string[] = [];
  const parts = (text ?? "").replace(/\s+$/, "").split(/^```[^\n]*\n?/m);
  parts.forEach((part, i) => {
    if (i % 2 === 1) {
      out.push(`<pre><code>${esc(part.replace(/\n$/, ""))}</code></pre>`);
      return;
    }
    // The line break before a code block would show as an empty line.
    const text = i + 1 < parts.length ? part.replace(/\n$/, "") : part;
    out.push(
      text
        .split(/(`[^`\n]+`)/)
        .map((seg) => (seg.length > 2 && seg.startsWith("`") && seg.endsWith("`") ? `<code>${esc(seg.slice(1, -1))}</code>` : inline(seg)))
        .join(""),
    );
  });
  return out.join("");
}

function inline(seg: string): string {
  return esc(seg)
    .replace(/\*\*([^*\n]+)\*\*/g, "<b>$1</b>")
    .replace(/https?:\/\/[^\s<]+/g, (url) => {
      const tail = /((?:[.,;:!?)\]]|&quot;|&#39;|&gt;)+)$/.exec(url)?.[1] ?? "";
      const href = tail ? url.slice(0, -tail.length) : url;
      return `<a href="#" data-cmd="openUrl" data-arg="${href}" title="${href}">${href}</a>${tail}`;
    });
}

function hero(s: Snapshot, opts: RunPageOptions, now: number): string {
  const r = s.run;
  const active = !isTerminal(r.status);
  const live = opts.live && active;
  const stuck = !!opts.interrupted && active && !live;
  const actions: string[] = [button("Plan", "plan", { kind: "ghost", title: "Show the plan" }), button("Changes", "diff", { kind: "ghost", title: "Show the run's changes" }), button("Report", "report", { kind: "ghost", title: "Show a report" }), button("Terminal UI", "terminal", { kind: "ghost", title: "Open crew attach in a terminal" })];
  if (r.pr_url) {
    actions.unshift(button("Pull request", "openUrl", { arg: r.pr_url, kind: "ghost", title: r.pr_url }));
  }
  if (active) {
    actions.push(`<span class="sep"></span>`);
    actions.push(button("Message…", "message", { kind: "ghost", title: "Message an agent" }));
    if (stuck) {
      actions.push(button("Resume", "resume", { kind: "primary", title: "Start a runner and continue the run" }));
    } else if (r.status === "running") {
      actions.push(button("Pause", "pause", { kind: "ghost" }));
    } else if (r.status === "paused" || r.status === "blocked") {
      actions.push(button("Resume", "resume", { kind: "primary" }));
    }
    actions.push(button("Extend…", "extend", { kind: "ghost", title: "Give the run more turns, time or review rounds, or switch a limit off" }));
    actions.push(button("Cancel…", "cancel", { kind: "danger" }));
  }
  const usage = [`${r.total_turns} turn${r.total_turns === 1 ? "" : "s"}`];
  if (r.cost_known) {
    usage.push(`$${r.cost_usd.toFixed(2)}`);
  }
  if (r.input_tokens + r.output_tokens > 0) {
    usage.push(`${compact(r.input_tokens + r.output_tokens)} tokens`);
  }
  const started = r.started_at ?? r.created_at;
  const elapsed = s.elapsed_ms !== undefined ? duration(new Date(0).toISOString(), new Date(s.elapsed_ms).toISOString()) : duration(started, r.finished_at, now);
  return `<header class="hero">
  <div class="hero-top">
    ${stuck ? pill("interrupted", "warn", "!") : pill(r.status, runTone(r.status), live ? "●" : "")}
    ${live ? `<span class="live" title="A runner is serving this run; it updates live">live</span>` : stuck ? `<span class="muted">its runner stopped while the run was ${esc(r.status)}; resume or cancel it</span>` : active ? `<span class="muted" title="No runner is serving this run. Acting on it starts one.">runner stopped</span>` : ""}
    <span class="grow"></span>
    <button class="btn ghost small" data-cmd="settings" title="Edit the team settings for this repository">Team settings</button>
  </div>
  <h1 title="${esc(r.goal)}">${esc(firstLine(r.goal, 160) || r.id)}</h1>
  <div class="meta">
    <span class="chip" data-cmd="copy" data-arg="${esc(r.id)}" title="Copy the run ID">${esc(r.id)}</span>
    <span title="Branch and base commit">⎇ <code>${esc(r.branch)}</code> from <code>${esc(shortRev(r.base_commit))}</code></span>
    <span title="${esc(started)}">started ${esc(ago(started, now))}${elapsed ? ` · ${esc(elapsed)}` : ""}</span>
    <span>${esc(usage.join(" · "))}</span>
  </div>
  ${r.status_reason ? `<p class="reason tone-${runTone(r.status)}">${esc(r.status_reason)}</p>` : ""}
  <div class="toolbar">${actions.join("")}</div>
</header>`;
}

function pipelineSteps(s: Snapshot): string {
  const steps: string[] = [];
  for (const [stage, ts] of groupByStage(s.tasks ?? [])) {
    const m = stageMark(stageState(ts));
    let sub = m.word;
    if (stage === "Build") {
      const rev = Math.max(0, ...ts.map((t) => t.revision));
      if (rev > 1) {
        sub += ` · rev ${rev}`;
      }
    } else if (ts.length > 1) {
      sub += ` · ${ts.length}`;
    }
    steps.push(step(stageName(stage, ts), sub, m));
  }
  if (s.ci) {
    const m = ciMark(s.ci);
    steps.push(step("CI", m.word + (s.ci.attempt > 1 ? ` · try ${s.ci.attempt}` : ""), m));
  }
  const r = s.run.status;
  steps.push(step("Result", r, { sym: r === "completed" ? "✓" : r === "failed" ? "✗" : isTerminal(r) ? "–" : "○", word: r, tone: isTerminal(r) ? runTone(r) : "none", icon: "" }));
  return `<nav class="pipeline" aria-label="Progress">${steps.join(`<span class="arrow" aria-hidden="true"></span>`)}</nav>`;
}

function step(name: string, sub: string, m: Mark): string {
  return `<div class="step tone-${m.tone}"><span class="dot">${esc(m.sym)}</span><span class="step-text"><b>${esc(name)}</b><small>${esc(sub)}</small></span></div>`;
}

function decisions(s: Snapshot, now: number): string {
  const approvals = (s.approvals ?? []).filter((a) => a.status === "pending");
  const questions = (s.questions ?? []).filter((q) => q.status === "open" && q.addressee === "human");
  if (approvals.length + questions.length === 0) {
    return "";
  }
  const rows = [...approvals.map((a) => approvalRow(s, a, now)), ...questions.map((q) => questionRow(q, now))];
  return `<section class="card attention">
  <h2><span class="bell">●</span> Waiting for you <span class="count">${rows.length}</span></h2>
  ${rows.join("\n")}
</section>`;
}

function approvalRow(s: Snapshot, a: Approval, now: number): string {
  const kind = a.kind === "plan" ? "Plan approval" : a.kind === "publish" ? "Publish" : a.kind === "ci_fix" ? "CI failed" : "Tool approval";
  const more = a.kind === "plan" ? button("Show plan", "plan", { kind: "ghost" }) : a.kind === "ci_fix" && s.ci ? button("Checks", "openUrl", { arg: s.ci.pr_url, kind: "ghost" }) : button("Details", "approval", { arg: a.id, kind: "ghost" });
  const yes = a.kind === "ci_fix" ? "Send to a worker" : "Approve";
  const no = a.kind === "ci_fix" ? "Leave it" : "Reject…";
  return `<div class="decision">
    <span class="decision-kind tone-warn">${esc(kind)}</span>
    <div class="decision-body"><b>${esc(approvalLabel(a))}</b><small>requested by ${esc(a.requester)} · ${esc(ago(a.created_at, now))}${a.target ? ` · ${esc(a.target)}` : ""}</small></div>
    <div class="decision-actions">${more}${button(yes, "approve", { arg: a.id, kind: "primary" })}${button(no, "reject", { arg: a.id })}</div>
  </div>`;
}

function questionRow(q: Question, now: number): string {
  return `<div class="decision">
    <span class="decision-kind tone-active">Question</span>
    <div class="decision-body"><b>${esc(q.asker)} asks</b><p class="question">${esc(q.text)}</p><small>${esc(ago(q.created_at, now))}</small></div>
    <div class="decision-actions">${q.task_id ? button("Conversation", "timeline", { arg: q.task_id, kind: "ghost" }) : ""}${button("Reply…", "reply", { arg: q.id, kind: "primary" })}</div>
  </div>`;
}

function tasksCard(s: Snapshot): string {
  const groups = groupByStage(s.tasks ?? []);
  if (groups.size === 0) {
    return `<section class="card"><h2>Tasks</h2><p class="muted">No tasks yet.</p></section>`;
  }
  const parts: string[] = [];
  for (const [stage, ts] of groups) {
    const m = stageMark(stageState(ts));
    parts.push(`<h3>${esc(stageName(stage, ts))} <span class="pill small tone-${m.tone}">${esc(m.word)}</span></h3>`);
    parts.push(ts.map((t) => taskRow(s, t)).join("\n"));
  }
  return `<section class="card wide"><h2>Tasks <span class="count">${(s.tasks ?? []).length}</span></h2>${parts.join("\n")}</section>`;
}

function taskRow(s: Snapshot, t: Task): string {
  const tone = taskTone(t.state);
  const owner = agentName(s.agents, t.owner_agent_id);
  const sub = [owner, t.revision > 1 ? `rev ${t.revision}` : "", t.state_reason ?? ""].filter(Boolean).join(" · ");
  const diff = t.kind === "implement" || t.candidate_commit ? `<button class="icon-btn" data-cmd="diff" data-arg="${esc(t.id)}" title="Show this task's changes">±</button>` : "";
  return `<div class="row" role="button" tabindex="0" data-cmd="timeline" data-arg="${esc(t.id)}" title="Open the conversation">
    <span class="mark tone-${tone}">${esc(TASK_SYM[t.state] ?? "○")}</span>
    <span class="row-main"><span class="row-title"><span class="seq">#${t.seq}</span> ${esc(taskTitle(t))}</span>${sub ? `<span class="row-sub">${esc(sub)}</span>` : ""}</span>
    ${diff}
    <span class="pill small tone-${tone}">${esc(t.state.replace(/_/g, " "))}</span>
  </div>`;
}

const APPLY_HINT: Record<string, string> = {
  detached: "Check out the branch the work should go into, then apply.",
  busy: "Finish or abort the merge or rebase in progress, then apply.",
  local_changes: "Commit, stash or move these files, then apply:",
  conflict: "These files changed on your branch too. Merge the run's branch by hand, or apply after resolving:",
};

/**
 * Where a finished run's approved work is: in the operator's folder, or
 * waiting for Apply (with the reason when the last try changed nothing).
 */
export function applyCard(s: Snapshot, now = Date.now()): string {
  const a = s.apply;
  if (!a) {
    return "";
  }
  const commit = `<code>${esc(shortRev(a.commit))}</code>`;
  const repo = `<code title="${esc(a.repo)}">${esc(a.repo)}</code>`;
  const into = a.branch ? `<code>${esc(a.branch)}</code> in ${repo}` : repo;
  const unit = isSession(s.run) ? "session" : "run";
  if (a.state === "applied") {
    const auto = isSession(s.run) ? "Applied when the request was done" : "Applied when the run completed";
    const who = a.actor === "coordinator" ? auto : a.actor ? `Applied by ${esc(a.actor)}` : "Merged";
    const when = a.at ? ` ${esc(ago(a.at, now))}` : "";
    return `<section class="card apply">
  <h2>Work applied to your folder<span class="grow"></span>${pill("applied", "good", "✓")}</h2>
  <p>${who}${when}: ${commit} is on ${into}${a.fast_forward ? " (fast-forward)" : ""}.</p>
</section>`;
  }
  const failed = a.state === "failed";
  const files = (a.files ?? []).slice(0, 12).map((f) => `<li><code>${esc(f)}</code></li>`).join("");
  const more = (a.files ?? []).length > 12 ? `<li class="muted">and ${(a.files ?? []).length - 12} more</li>` : "";
  const why = failed
    ? `<p class="reason tone-bad">${esc(a.message || "The last attempt to apply the work changed nothing.")}</p>${a.reason && APPLY_HINT[a.reason] ? `<p class="muted small">${esc(APPLY_HINT[a.reason])}</p>` : ""}${files ? `<ul class="files">${files}${more}</ul>` : ""}`
    : "";
  const target = a.branch ? `Apply merges it into ${into}.` : `${repo} has no branch checked out; check one out to apply the work.`;
  return `<section class="card ${failed ? "attention" : "apply"}">
  <h2>${failed ? "The work is not in your folder yet" : "Approved work, ready to apply"}<span class="grow"></span>${failed ? pill("not applied", "bad", "!") : pill("ready", "active", "○")}</h2>
  <p>The reviewed work (${commit}) is on the ${unit}'s branch <code>${esc(s.run.branch)}</code>. ${target}</p>
  ${why}
  <div class="toolbar">${button(failed ? "Try again" : "Apply to my folder", "apply", { kind: "primary", title: "Merge the approved work into the branch checked out in your folder" })}${button("Changes", "diff", { kind: "ghost", title: "Show the run's changes" })}</div>
</section>`;
}

/** The CI card: the pull request's checks and CodeRabbit's comments. */
export function ciCard(s: Snapshot, now = Date.now()): string {
  const ci = s.ci;
  if (!ci) {
    return "";
  }
  const m = ciMark(ci);
  const buttons = [button("Open pull request", "openUrl", { arg: ci.pr_url, kind: "ghost", title: ci.pr_url })];
  if (ci.log_artifact) {
    buttons.push(button("Failure log", "ciLog", { kind: "ghost", title: "The failed jobs' log" }));
  }
  const checks = ci.checks ?? [];
  const rows = checks.map((c) => {
    const cm = checkMark(c);
    const time = duration(c.started_at, c.completed_at, now);
    const link = c.link ? ` role="button" tabindex="0" data-cmd="openUrl" data-arg="${esc(c.link)}" title="${esc(c.description || c.link)}"` : c.description ? ` title="${esc(c.description)}"` : "";
    return `<div class="row${c.link ? "" : " static"}"${link}>
      <span class="mark tone-${cm.tone}">${esc(cm.sym)}</span>
      <span class="row-main"><span class="row-title">${esc(checkLabel(c))}</span>${c.description ? `<span class="row-sub">${esc(firstLine(c.description, 120))}</span>` : ""}</span>
      ${c.required ? "" : `<span class="tag" title="Does not decide the result">optional</span>`}
      ${time ? `<span class="muted small">${esc(time)}</span>` : ""}
      <span class="pill small tone-${cm.tone}">${esc(cm.word)}</span>
    </div>`;
  });
  if (checks.length === 0) {
    rows.push(`<p class="muted">${ci.state === "waiting" ? "No checks have reported on this commit yet." : "No checks ran on this commit."}</p>`);
  }
  return `<section class="card">
  <h2>CI <span class="muted">${esc(prLabel(ci))}${ci.attempt > 1 ? ` · try ${ci.attempt}` : ""}</span><span class="grow"></span>${pill(m.word, m.tone, m.sym)}</h2>
  <div class="meta"><span>commit <code>${esc(shortRev(ci.commit))}</code></span><span>updated ${esc(ago(ci.updated_at, now))}</span></div>
  ${ci.summary ? `<p class="reason tone-${m.tone}">${esc(ci.summary)}</p>` : ""}
  ${ci.error ? `<p class="reason tone-bad">${esc(ci.error)}</p>` : ""}
  <div class="toolbar">${buttons.join("")}</div>
  ${rows.join("\n")}
  ${coderabbit(ci)}
</section>`;
}

function coderabbit(ci: CIStatus): string {
  if (!ci.coderabbit) {
    return "";
  }
  const comments = ci.comments ?? [];
  const state = ci.coderabbit === "reviewed" ? (comments.length ? `${comments.length} comment${comments.length === 1 ? "" : "s"}` : "no comments") : ci.coderabbit === "requested" ? "review requested" : "waiting for its review";
  const tone: Tone = ci.coderabbit !== "reviewed" ? "active" : comments.length ? "warn" : "good";
  const rows = comments.map((f) => {
    const loc = f.file ? `${f.file}${f.line ? ":" + f.line : ""}` : "";
    const open = f.file ? ` role="button" tabindex="0" data-cmd="openFile" data-arg="${esc(loc)}" title="Open ${esc(loc)}"` : "";
    return `<div class="row comment${f.file ? "" : " static"}"${open}>
      <span class="pill small tone-${severityTone(f.severity)}">${esc(f.severity)}</span>
      <span class="row-main">${loc ? `<span class="row-title"><code>${esc(loc)}</code></span>` : ""}<span class="row-sub">${esc(firstLine(f.text, 240))}</span></span>
    </div>`;
  });
  return `<h3>CodeRabbit <span class="pill small tone-${tone}">${esc(state)}</span></h3>${rows.join("\n")}`;
}

function usageCard(s: Snapshot, now: number): string {
  const r = s.run;
  const lim = s.limits ?? {};
  // A limit that is off (unlimited, -1) shows as "no limit".
  const num = (k: string) => limitOf(lim, k);
  const meters: string[] = [];
  meters.push(meter("Turns", r.total_turns, num("max_total_turns"), String(r.total_turns)));
  const start = r.started_at ?? r.created_at;
  const end = r.finished_at ? new Date(r.finished_at).getTime() : now;
  // The limit counts only time the agents could work (crew's elapsed_ms).
  const minutes = Math.max(0, Math.round((s.elapsed_ms ?? end - new Date(start).getTime()) / 60000));
  meters.push(meter("Minutes", minutes, num("max_run_minutes"), `${minutes}m`));
  const rev = Math.max(0, ...(s.tasks ?? []).filter((t) => t.kind === "implement" && !isAnswer(t)).map((t) => t.revision));
  if (rev > 0) {
    meters.push(meter("Review rounds", rev, num("max_review_revisions"), String(rev)));
  }
  if (r.cost_known) {
    meters.push(meter("Cost", r.cost_usd, num("max_cost_usd"), `$${r.cost_usd.toFixed(2)}`));
  }
  const active = !isTerminal(r.status);
  return `<section class="card">
  <h2>Usage &amp; limits${active ? `<span class="grow"></span>${button("Extend…", "extend", { kind: "ghost" })}` : ""}</h2>
  ${meters.join("\n")}
  <p class="muted small">Limits come from the team file when the run started. Edit them for new runs in Team settings.</p>
</section>`;
}

function meter(label: string, value: number, max: number, shown: string): string {
  if (!max) {
    return `<div class="meter"><span class="meter-label">${esc(label)}</span><span class="meter-value">${esc(shown)} <span class="muted">· no limit</span></span></div>`;
  }
  const pct = Math.min(100, Math.round((value / max) * 100));
  const tone: Tone = pct >= 100 ? "bad" : pct >= 80 ? "warn" : "active";
  const maxShown = label === "Cost" ? `$${max.toFixed(2)}` : label === "Minutes" ? `${max}m` : String(max);
  return `<div class="meter"><span class="meter-label">${esc(label)}</span><span class="meter-value">${esc(shown)} <span class="muted">/ ${esc(maxShown)}</span></span><span class="bar"><span class="fill tone-${tone}" style="width:${pct}%"></span></span></div>`;
}

const ROLE_SYM: Record<string, string> = { supervisor: "◇", worker: "⌘", planner: "◇", developer: "⌘", reviewer: "◎", researcher: "⌕" };

/** The symbol on an agent's avatar. */
export function agentSym(a: Pick<Agent, "name" | "role">): string {
  return ROLE_SYM[a.role] ?? a.name.slice(0, 1).toUpperCase();
}

function agentsCard(s: Snapshot): string {
  const agents = s.agents ?? [];
  if (agents.length === 0) {
    return "";
  }
  return `<section class="card">
  <h2>Agents <span class="count">${agents.length}</span></h2>
  ${agents.map((a) => agentRow(s, a)).join("\n")}
</section>`;
}

function agentRow(s: Snapshot, a: Agent): string {
  const task = s.tasks?.find((t) => t.id === a.current_task);
  const tone: Tone = a.state === "running" ? "active" : a.state === "blocked" ? "warn" : a.state.startsWith("waiting") ? "warn" : "none";
  const sub = [a.backend + (a.model ? ` · ${a.model}` : ""), `${a.turn_count} turn${a.turn_count === 1 ? "" : "s"}`, a.cost_known ? `$${a.cost_usd.toFixed(2)}` : "", task ? `on #${task.seq}` : ""].filter(Boolean).join(" · ");
  return `<div class="row" role="button" tabindex="0" data-cmd="messageAgent" data-arg="${esc(a.id)}" title="${esc(a.state_reason || `Message ${a.name}`)}">
    <span class="avatar role-${esc(a.role)}">${esc(agentSym(a))}</span>
    <span class="row-main"><span class="row-title">${esc(a.name)} <span class="muted small">${esc(a.role)}</span></span><span class="row-sub">${esc(sub)}</span></span>
    <span class="pill small tone-${tone}">${esc(agentStateLabel(a.state))}</span>
  </div>`;
}

// ---- team settings -----------------------------------------------------------

type FieldKind = "bool" | "int" | "number" | "enum" | "text" | "list" | "textarea" | "map" | "model";

interface Field {
  path: string[];
  label: string;
  kind: FieldKind;
  help?: string;
  choices?: string[];
  /** Whether an empty choice ("default") is offered. */
  blank?: boolean;
  /** What the empty choice reads, when not "default". */
  blankLabel?: string;
  min?: number;
  placeholder?: string;
  /** Agent fields shown only for some backends. */
  only?: string[];
  not?: string[];
  /** Effort: choices depend on the backend. */
  effort?: boolean;
  /** Required keys cannot be removed from the file. */
  required?: boolean;
  /** Map fields: the separator between a key and its value on a line. */
  sep?: string;
  /** The value must reference an environment variable as ${NAME}. */
  ref?: boolean;
  /**
   * A limit: a No limit box switches it off (unlimited in the file; for a
   * cost, no value).
   */
  unlimited?: boolean;
}

interface Section {
  id: string;
  title: string;
  note?: string;
  fields: Field[];
}

function teamSections(info: TeamInfo): Section[] {
  const c = info.choices;
  return [
    {
      id: "workflow",
      title: "Workflow",
      fields: [
        { path: ["workflow", "approve_plan"], label: "Approve plans", kind: "bool", help: "Ask you to approve the plan before building starts." },
        { path: ["workflow", "supervisor_check"], label: "Supervisor checks the result", kind: "bool", help: "Once every part is built, reviewed and merged, the supervisor checks the combined work: it accepts it, or sends follow-up parts to the workers." },
        { path: ["workflow", "answer_questions"], label: "Answer questions directly", kind: "bool", help: "The supervisor answers questions itself; a reviewer checks the answer once and adds notes instead of asking for revisions." },
        { path: ["workflow", "human_question_agent"], label: "Agent that answers questions", kind: "text", placeholder: "none: questions go to you", help: "Name of a supervisor that answers the questions agents would ask you. It can send one back to you when it cannot decide." },
        { path: ["workflow", "checks"], label: "Checks", kind: "list", help: "Commands every candidate must pass, one per line (for example go test ./...)." },
        { path: ["workflow", "require_checks"], label: "Require passing checks", kind: "bool", help: "Reviewers can approve only after the checks pass." },
        { path: ["workflow", "review_quorum"], label: "Review quorum", kind: "enum", choices: c.review_quorum, help: "With several reviewers: how many must approve." },
        { path: ["workflow", "apply"], label: "Apply approved work", kind: "enum", choices: c.apply ?? ["auto", "off"], help: "auto: when a run completes, merge its work into the branch checked out in this folder · off: leave it on the run's branch until you press Apply. Default: auto, or off with a draft pull request." },
        { path: ["workflow", "draft_pull_request"], label: "Open a draft pull request", kind: "bool", help: "Push the branch and open a draft pull request once the work is approved." },
        { path: ["workflow", "approve_publication"], label: "Approve publishing", kind: "bool", help: "Ask before pushing or opening the pull request." },
      ],
    },
    {
      id: "ci",
      title: "CI after publishing",
      note: "Used when crew opens a draft pull request.",
      fields: [
        { path: ["workflow", "ci", "watch"], label: "Watch CI", kind: "bool", help: "Keep the run open and follow the pull request's checks until they finish." },
        { path: ["workflow", "ci", "on_failure"], label: "When CI fails", kind: "enum", choices: c.on_failure, help: "ask: you approve before the failure goes to a worker · auto: send it right away · off: finish the run." },
        { path: ["workflow", "ci", "max_fix_attempts"], label: "Fix attempts", kind: "int", min: 1, unlimited: true, help: "CI fixes per run before crew stops trying." },
        { path: ["workflow", "ci", "required"], label: "Required checks", kind: "list", help: "Check names that decide the result, one per line. Empty means every check except skipped ones." },
        { path: ["workflow", "ci", "coderabbit"], label: "CodeRabbit on the pull request", kind: "enum", choices: c.coderabbit, help: "wait: treat the CodeRabbit app's review comments as findings · request: also ask for the review with @coderabbitai review." },
        { path: ["workflow", "ci", "timeout_minutes"], label: "Timeout (minutes)", kind: "int", min: 1, unlimited: true, help: "Stop watching when the checks take longer." },
        { path: ["workflow", "ci", "poll_seconds"], label: "Poll interval (seconds)", kind: "int", min: 1 },
      ],
    },
    {
      id: "limits",
      title: "Limits",
      note: "A run that reaches a limit stops and asks you; Extend Limits continues it. No limit switches a limit off.",
      fields: [
        { path: ["limits", "max_review_revisions"], label: "Review revisions", kind: "int", min: 1, unlimited: true, help: "Review rounds a code change may take before the run stops." },
        { path: ["limits", "max_report_revisions"], label: "Report review revisions", kind: "int", min: 1, unlimited: true, placeholder: "8", help: "Review rounds a written report may take. Answers to questions are reviewed once." },
        { path: ["limits", "max_total_turns"], label: "Total turns", kind: "int", min: 1, unlimited: true, help: "Agent turns across the whole run." },
        { path: ["limits", "max_run_minutes"], label: "Run minutes", kind: "int", min: 1, unlimited: true, help: "Time the agents could work; paused and waiting time do not count." },
        { path: ["limits", "max_cost_usd"], label: "Cost (USD)", kind: "number", min: 0, unlimited: true, placeholder: "no limit", help: "Stop when the run's known cost passes this. Empty means no limit." },
        { path: ["limits", "max_turn_minutes"], label: "Turn minutes", kind: "int", min: 1, unlimited: true, help: "Time one agent turn may take." },
        { path: ["limits", "max_steps_per_turn"], label: "Steps per turn", kind: "int", min: 1, unlimited: true, help: "Tool calls a local or API model may make in one turn." },
        { path: ["limits", "max_idle_turns"], label: "Idle turns", kind: "int", min: 1, unlimited: true, help: "Turns without progress before an agent is stopped (a small worker's part moves to a large worker instead)." },
        { path: ["limits", "max_followup_rounds"], label: "Follow-up rounds", kind: "int", min: 1, unlimited: true, placeholder: "2", help: "How many times the supervisor's check can send work back to the workers." },
        { path: ["limits", "question_timeout_minutes"], label: "Question timeout (minutes)", kind: "int", min: 1, unlimited: true, help: "How long agents wait for your answer." },
      ],
    },
    {
      id: "execution",
      title: "Execution",
      fields: [
        { path: ["data_policy"], label: "Data policy", kind: "enum", choices: c.data_policy, help: "local_only keeps code on local models; mixed also allows cloud agents." },
        { path: ["execution", "mode"], label: "Mode", kind: "enum", choices: c.mode, help: "container runs commands in a container; local runs them on this machine." },
        { path: ["execution", "network"], label: "Container network", kind: "enum", choices: c.network },
        { path: ["execution", "image"], label: "Container image", kind: "text", placeholder: "debian:bookworm-slim" },
        { path: ["execution", "cpus"], label: "Container CPUs", kind: "text", placeholder: "no limit" },
        { path: ["execution", "memory"], label: "Container memory", kind: "text", placeholder: "no limit" },
        { path: ["execution", "max_concurrent_turns"], label: "Concurrent turns", kind: "int", min: 1 },
        { path: ["execution", "max_writers_per_run"], label: "Writers per run", kind: "int", min: 1 },
        { path: ["execution", "command_timeout_seconds"], label: "Command timeout (seconds)", kind: "int", min: 1 },
        { path: ["execution", "max_output_kb"], label: "Command output (KB)", kind: "int", min: 1 },
      ],
    },
    {
      id: "publish",
      title: "Publishing",
      fields: [
        { path: ["publish", "remote"], label: "Remote", kind: "text", placeholder: "origin" },
        { path: ["publish", "base"], label: "Base branch", kind: "text", placeholder: "the remote's default branch" },
        { path: ["publish", "token_env"], label: "Token variable", kind: "text", placeholder: "GH_TOKEN", help: "The name of the environment variable that holds the token, never the token itself." },
      ],
    },
    {
      id: "inference",
      title: "Local inference",
      fields: [
        { path: ["inference", "max_concurrent_requests_per_ollama_endpoint"], label: "Requests per Ollama endpoint", kind: "int", min: 1 },
        { path: ["inference", "approved_local_endpoints"], label: "Approved local endpoints", kind: "list", help: "Endpoints local_only runs may use, one per line." },
      ],
    },
  ];
}

function agentFields(name: string, role: string, info: TeamInfo): Field[] {
  const c = info.choices;
  const p = (...k: string[]) => ["agents", name, ...k];
  const effortBackends = Object.keys(c.effort ?? {});
  // CodeRabbit only reviews.
  const backends = role === "reviewer" ? c.backends : c.backends.filter((b) => b !== "coderabbit");
  const worker: Field[] =
    role === "worker"
      ? [
          { path: p("size"), label: "Size", kind: "enum", choices: c.sizes ?? ["large", "small"], help: "Large workers take the core of the work. Small workers take contained parts (tests, docs, small fixes); a part a small worker gets stuck on moves to a large worker." },
          { path: p("supervisor"), label: "Supervisor", kind: "enum", blank: true, blankLabel: "shared", choices: supervisorsOf(info), help: "The supervisor whose group this worker is in. Shared workers work for every supervisor." },
        ]
      : [];
  return [
    ...worker,
    { path: p("backend"), label: "Backend", kind: "enum", choices: backends, required: true },
    {
      path: p("model"),
      label: "Model",
      kind: "model",
      not: ["coderabbit", "mock"],
      help: "The models this backend offers here, with what each suits. Other… takes any name the backend accepts.",
    },
    { path: p("effort"), label: "Reasoning effort", kind: "enum", blank: true, effort: true, only: effortBackends },
    { path: p("options", "gate"), label: "Request changes at", kind: "enum", choices: c.gate, blank: true, only: ["coderabbit"], help: "Findings at or above this severity request changes (default major)." },
    { path: p("max_turn_minutes"), label: "Turn minutes", kind: "int", min: 1, unlimited: true, placeholder: "the team's limit", help: "Overrides the team's turn limit for this agent." },
    { path: p("endpoint"), label: "Endpoint", kind: "text", placeholder: "the backend's default", only: ["ollama", "grok"] },
    { path: p("api_key_env"), label: "API key variable", kind: "text", placeholder: "XAI_API_KEY", help: "The name of the environment variable that holds the key, never the key itself.", only: ["grok"] },
    { path: p("instructions"), label: "Instructions", kind: "textarea", placeholder: "Extra instructions for this agent" },
  ];
}

/** The team's supervisors, in team order. */
function supervisorsOf(info: TeamInfo): string[] {
  const team = info.team;
  const order = team?.agent_order?.length ? team.agent_order : Object.keys(team?.agents ?? {});
  return order.filter((n) => team?.agents?.[n]?.role === "supervisor");
}

function get(obj: unknown, path: string[]): unknown {
  let v: unknown = obj;
  for (const k of path) {
    if (v === null || typeof v !== "object") {
      return undefined;
    }
    v = (v as Record<string, unknown>)[k];
  }
  return v;
}

function sourceBadge(src: string | undefined): string {
  if (!src || src === "default") {
    return `<span class="badge" title="Not set in the team file; crew's default applies">default</span>`;
  }
  if (src.startsWith("env:")) {
    return `<span class="badge env" title="The environment variable ${esc(src.slice(4))} overrides the team file">${esc(src.slice(4))}</span>`;
  }
  if (src.startsWith("file:")) {
    return `<span class="badge set" title="Set in the team file">set</span>`;
  }
  return `<span class="badge">${esc(src)}</span>`;
}

function fieldHtml(f: Field, team: Team, info: TeamInfo, backend?: string): string {
  const key = f.path.join(".");
  const value = get(team, f.path);
  const src = team.sources?.[key];
  const id = "f-" + key.replace(/[^A-Za-z0-9_-]/g, "_");
  let input = "";
  switch (f.kind) {
    case "bool":
      input = `<label class="switch"><input type="checkbox" id="${esc(id)}"${value === true ? " checked" : ""}><span class="slider"></span><span class="switch-text">${value === true ? "on" : "off"}</span></label>`;
      break;
    case "int":
    case "number": {
      const off = !!f.unlimited && limitIsOff(f, value);
      const v = !off && typeof value === "number" && (value !== 0 || f.kind === "int") ? String(value) : "";
      input = `<input type="number" id="${esc(id)}"${attrs({ min: f.min, step: f.kind === "int" ? 1 : "any", placeholder: f.placeholder, value: v, disabled: off })}>`;
      if (f.unlimited) {
        const box = `<label class="nolimit" title="Switch this limit off"><input type="checkbox" data-nolimit aria-label="${esc(f.label)}: no limit"${off ? " checked" : ""}>No limit</label>`;
        input = `<div class="limit-input">${input}${box}</div>`;
      }
      break;
    }
    case "enum": {
      let choices = f.choices ?? [];
      if (f.effort) {
        choices = info.choices.effort?.[backend ?? ""] ?? [];
      }
      const cur = typeof value === "string" ? value : "";
      const opts = [...(f.blank || !cur ? [`<option value="">${f.blank ? esc(f.blankLabel ?? "default") : ""}</option>`] : []), ...choices.map((ch) => `<option${attrs({ value: ch, selected: ch === cur })}>${esc(ch)}</option>`)];
      if (cur && !choices.includes(cur)) {
        opts.push(`<option value="${esc(cur)}" selected>${esc(cur)}</option>`);
      }
      input = `<select id="${esc(id)}">${opts.join("")}</select>`;
      break;
    }
    case "text":
      input = `<input type="text" id="${esc(id)}"${attrs({ placeholder: f.placeholder, value: typeof value === "string" ? value : value === undefined || value === null ? "" : String(value), spellcheck: "false" })}>`;
      break;
    case "model":
      input = modelInput(id, typeof value === "string" ? value : "", info.choices.models?.[backend ?? ""]);
      break;
    case "list": {
      const lines = Array.isArray(value) ? value.map(String) : [];
      input = `<textarea id="${esc(id)}" rows="${Math.max(2, Math.min(8, lines.length + 1))}" spellcheck="false"${attrs({ placeholder: f.placeholder ?? "one per line" })}>${esc(lines.join("\n"))}</textarea>`;
      break;
    }
    case "textarea":
      input = `<textarea id="${esc(id)}" rows="3"${attrs({ placeholder: f.placeholder })}>${esc(typeof value === "string" ? value : "")}</textarea>`;
      break;
    case "map": {
      const m = mapOf(value);
      const lines = Object.keys(m).map((k) => `${k}${f.sep ?? "="}${m[k]}`);
      input = `<textarea id="${esc(id)}" rows="${Math.max(2, Math.min(6, lines.length + 1))}" spellcheck="false"${attrs({ placeholder: f.placeholder })}>${esc(lines.join("\n"))}</textarea>`;
      break;
    }
  }
  const orig = origValue(f, value);
  // A map's entries are recorded one by one ("…env.NAME").
  const fromFile = (k: string) => team.sources?.[k]?.startsWith("file:") || Object.entries(team.sources ?? {}).some(([sk, sv]) => sk.startsWith(k + ".") && sv.startsWith("file:"));
  const canReset = !f.required && fromFile(key);
  const hidden = backend !== undefined && ((f.only && !f.only.includes(backend)) || (f.not && f.not.includes(backend)));
  return `<div${attrs({
    class: `field${hidden ? " hidden" : ""}`,
    "data-path": JSON.stringify(f.path),
    "data-kind": f.kind,
    "data-sep": f.sep,
    "data-ref": f.ref,
    "data-orig": JSON.stringify(orig),
    "data-min": f.min,
    "data-only": f.only?.join(","),
    "data-not": f.not?.join(","),
    "data-effort": f.effort,
    "data-suggest": f.ref ? refName(f.placeholder) : undefined,
    "data-search": `${f.label} ${key} ${f.help ?? ""}`.toLowerCase(),
  })}>
    <div class="field-head"><label for="${esc(id)}">${esc(f.label)}</label>${sourceBadge(src ?? (fromFile(key) ? "file:" : undefined))}${canReset ? `<button class="icon-btn reset" data-reset title="Remove it from the team file so the default applies">↺</button>` : ""}<code class="key">${esc(key)}</code></div>
    <div class="field-input">${input}</div>
    ${f.help ? `<p class="help">${esc(f.help)}</p>` : ""}
    <p class="error-text"></p>
    ${f.ref ? `<button type="button" class="btn secondary small ref-fix hidden" data-ref-fix title="Keep the value in crew's keychain and put a \${NAME} reference here">Save it as a variable…</button>` : ""}
  </div>`;
}

// ---- models -------------------------------------------------------------------

/** The select's value for a model name that is not in the list. */
const OTHER_MODEL = "__other";

const FIT_WORDS: Record<string, string> = { supervisor: "supervisors", worker: "large workers", small: "small workers", reviewer: "reviewers", researcher: "researchers" };

/** A token count the way providers write it: 1M, 128K, 64K. */
export function tokenCount(n: number): string {
  if (n >= 1 << 20 && n % (1 << 20) === 0) {
    return `${n / (1 << 20)}M`;
  }
  if (n >= 1_000_000) {
    return `${+(n / 1_000_000).toFixed(1)}M`;
  }
  if (n >= 1000 && n % 1000 === 0) {
    return `${n / 1000}K`;
  }
  if (n >= 1024 && n % 1024 === 0) {
    return `${n / 1024}K`;
  }
  return n >= 1000 ? `${Math.round(n / 1000)}K` : String(n);
}

function dollars(p: number): string {
  return Number.isInteger(p) ? `$${p}` : `$${p.toFixed(2)}`;
}

/** What a model is: its numbers, what it is for and the team parts it suits. */
export function modelSpec(m: ModelInfo, prefix = ""): string {
  const chips: string[] = [];
  if (m.context) {
    chips.push(`${tokenCount(m.context)} context`);
  }
  if (m.output) {
    chips.push(`${tokenCount(m.output)} output`);
  }
  if (m.price_in || m.price_out) {
    chips.push(`${dollars(m.price_in ?? 0)} / ${dollars(m.price_out ?? 0)} per M tokens`);
  }
  if (m.params) {
    chips.push([m.params, m.quant].filter(Boolean).join(" · "));
  }
  if (m.disk) {
    chips.push(`${m.disk} on disk`);
  }
  if (m.efforts?.length) {
    chips.push(`effort ${m.efforts[0]}–${m.efforts[m.efforts.length - 1]}`);
  }
  if (m.tools === false) {
    chips.push("no tool calling");
  }
  const name = m.name && m.name !== m.id ? m.name : m.id;
  const fit = (m.fit ?? []).filter((f) => FIT_WORDS[f]);
  return [
    `<p class="spec-name">${prefix ? `${esc(prefix)} ` : ""}<b>${esc(name)}</b>${m.default && !prefix ? ` <span class="muted">· the backend's default</span>` : ""}</p>`,
    chips.length ? `<div class="spec-chips">${chips.map((c) => `<span class="spec-chip${c === "no tool calling" ? " bad" : ""}">${esc(c)}</span>`).join("")}</div>` : "",
    m.about ? `<p class="spec-about">${esc(m.about)}</p>` : "",
    fit.length ? `<p class="spec-fit">Suits ${fit.map((f) => `<span class="fit" data-fit="${esc(f)}">${esc(FIT_WORDS[f])}</span>`).join("")}</p>` : "",
    m.note ? `<p class="spec-note">${esc(m.note)}</p>` : "",
  ].join("");
}

function modelLabel(m: ModelInfo): string {
  return m.name && m.name !== m.id ? `${m.name} (${m.id})` : m.id;
}

/** A backend's models as options, each carrying its spec. */
function modelOptions(bm: BackendModels | undefined, cur: string): string {
  const models = bm?.models ?? [];
  const def = models.find((m) => m.default);
  const known = models.some((m) => m.id === cur);
  const opts = [
    `<option value=""${attrs({ selected: cur === "", "data-spec": def ? modelSpec(def, "Default:") : `<p class="spec-name">The backend's own default model.</p>` })}>default${def ? ` (${esc(modelLabel(def))})` : ""}</option>`,
    ...models.map((m) => `<option${attrs({ value: m.id, selected: m.id === cur, "data-spec": modelSpec(m) })}>${esc(modelLabel(m))}</option>`),
    `<option value="${OTHER_MODEL}"${attrs({ selected: cur !== "" && !known, "data-spec": `<p class="spec-name">A model name this backend accepts.</p><p class="spec-about">crew doctor checks that the backend can use it.</p>` })}>Other…</option>`,
  ];
  return opts.join("");
}

function modelInput(id: string, cur: string, bm: BackendModels | undefined): string {
  const other = cur !== "" && !(bm?.models ?? []).some((m) => m.id === cur);
  return `<div class="model-pick"><select id="${esc(id)}" data-model-select>${modelOptions(bm, cur)}</select>
    <button type="button" class="icon-btn" data-cmd="refreshModels" title="List this machine's models again">↻</button></div>
    <input type="text" class="model-other${other ? "" : " hidden"}" aria-label="Model name"${attrs({ value: other ? cur : "", placeholder: "model name", spellcheck: "false" })}>
    <div class="model-spec" data-model-spec></div>
    <p class="model-source muted small" data-model-source>${modelSourceText(bm)}</p>`;
}

function modelSourceText(bm: BackendModels | undefined): string {
  if (!bm) {
    return "Listing this backend's models…";
  }
  if (bm.problem) {
    return `${esc(bm.problem)}${bm.models?.length ? ` · showing the list from ${esc(bm.source ?? "before")}` : ""}`;
  }
  return bm.source ? `From ${esc(bm.source)}` : "";
}

/**
 * Every backend's model options, for the page's script to switch a card's
 * list when its backend changes. Hosts replace it on its own (a "models"
 * message) once fresh lists arrive.
 */
export function modelCatalogHtml(cat: ModelCatalog | undefined, backends: string[]): string {
  return `<div id="model-catalog" hidden>${backends
    .map((b) => `<template${attrs({ "data-backend": b, "data-source": modelSourceText(cat?.[b]), "data-problem": cat?.[b]?.problem ? "true" : undefined })}>${modelOptions(cat?.[b], "")}</template>`)
    .join("")}</div>`;
}

/** The variable a placeholder such as ${JENKINS_API_TOKEN} names. */
function refName(placeholder?: string): string | undefined {
  return /\$\{([A-Za-z_][A-Za-z0-9_]*)\}/.exec(placeholder ?? "")?.[1];
}

/** Whether a limit field's value is switched off: unlimited, or no cost. */
function limitIsOff(f: Field, value: unknown): boolean {
  return f.kind === "int" ? value === NO_LIMIT : !(typeof value === "number" && value > 0);
}

/** The value as the page's script reads it back from an untouched input. */
function origValue(f: Field, value: unknown): unknown {
  switch (f.kind) {
    case "bool":
      return value === true;
    case "int":
      if (f.unlimited && value === NO_LIMIT) {
        return "unlimited";
      }
      return typeof value === "number" ? value : null;
    case "number":
      return typeof value === "number" && value !== 0 ? value : null;
    case "list":
      return Array.isArray(value) && value.length ? value.map(String) : null;
    case "enum":
    case "text":
    case "textarea":
    case "model":
      return typeof value === "string" && value !== "" ? value : null;
    case "map": {
      const m = mapOf(value);
      return Object.keys(m).length ? m : null;
    }
  }
}

/** A map of strings with its keys in order, as the page's script builds it. */
function mapOf(value: unknown): Record<string, string> {
  const out: Record<string, string> = {};
  if (value && typeof value === "object" && !Array.isArray(value)) {
    for (const k of Object.keys(value).sort()) {
      out[k] = String((value as Record<string, unknown>)[k] ?? "");
    }
  }
  return out;
}

// ---- MCP servers -------------------------------------------------------------------

function serverFields(name: string, s: MCPServer, global = false): Field[] {
  const p = (...k: string[]) => ["mcp_servers", name, ...k];
  const http: Field[] = [
    { path: p("url"), label: "URL", kind: "text", required: true, placeholder: "https://jenkins.example.com/mcp-server/mcp", help: "The server's streamable HTTP endpoint. No credentials in the URL." },
    { path: p("basic_auth", "user"), label: "Basic auth user", kind: "text", placeholder: "${JENKINS_USER}", help: "For Jenkins: the user name, or a ${NAME} reference." },
    { path: p("basic_auth", "password"), label: "Basic auth password", kind: "text", ref: true, placeholder: "${JENKINS_API_TOKEN}", help: "A ${NAME} reference to the API token, never the token itself." },
    { path: p("headers"), label: "Headers", kind: "map", sep: ": ", placeholder: "Authorization: Bearer ${GITHUB_TOKEN}", help: "One per line as Name: value. Credentials only as ${NAME} references." },
  ];
  const stdio: Field[] = [
    { path: p("command"), label: "Command", kind: "text", required: true, placeholder: "github-mcp-server", help: "The program that serves MCP on stdin and stdout." },
    { path: p("args"), label: "Arguments", kind: "list", help: "One per line." },
    { path: p("env"), label: "Environment", kind: "map", sep: "=", placeholder: "GITHUB_PERSONAL_ACCESS_TOKEN=${GITHUB_PERSONAL_ACCESS_TOKEN}", help: "One per line as NAME=value. The server inherits no secret-looking variables; pass the ones it needs here as ${NAME}." },
  ];
  return [
    ...(s.url ? http : stdio),
    {
      path: p("agents"),
      label: "Agents",
      kind: "list",
      placeholder: "every agent",
      help: global
        ? "Agent names or roles, in any project's team, that may use the server, one per line. Empty means every agent. Every tool costs context in each turn of the agents that may use it, so give large servers only to the agents that need them, such as supervisor."
        : "Agent names or roles that may use the server, one per line. Empty means every agent.",
    },
    { path: p("allow"), label: "Allow", kind: "list", placeholder: "get*", help: "Tool-name globs that run without asking." },
    { path: p("approve"), label: "Approve", kind: "list", placeholder: "merge_*", help: "Tools that always wait for your approval." },
    { path: p("deny"), label: "Deny", kind: "list", help: "Tools hidden from agents." },
    { path: p("read_only"), label: "Read-only", kind: "bool", help: "Hide every tool that would need your approval." },
    { path: p("local"), label: "Local", kind: "bool", help: "The server and everything it talks to stay on this machine (required under local_only)." },
    { path: p("timeout_seconds"), label: "Call timeout (seconds)", kind: "int", min: 1, help: "Time limit for each tool call (at most 600)." },
  ];
}

/** A server's variables with whether each has a value: "NAME ✓" or "NAME (not set)". */
function refStates(refs: string[], env: KeyList | null | undefined): string {
  const known = new Map((env?.keys ?? []).map((k) => [k.name.toUpperCase(), k]));
  return refs
    .map((r) => {
      const k = known.get(r.toUpperCase());
      const set = !!k && (k.saved || k.env);
      return `<code>${esc(r)}</code> <span class="set-mark tone-${set ? "good" : "warn"}" data-env-ref="${esc(r)}">${set ? "✓" : "(not set)"}</span>`;
    })
    .join(", ");
}

function serverTarget(s: MCPServer): string {
  return s.url || [s.command, ...(s.args ?? [])].filter(Boolean).join(" ");
}

function serverCard(name: string, s: MCPServer, team: Team, info: TeamInfo, global = false): string {
  const kind = s.url ? "http" : "stdio";
  const target = serverTarget(s);
  const refs = serverEnvRefs(s);
  const file = global ? "crew's servers for every project" : "the team file";
  return `<div class="agent-card server-card removable" data-server="${esc(name)}" data-path="${esc(JSON.stringify(["mcp_servers", name]))}">
    <div class="agent-head"><span class="avatar server">⚙</span><b>${esc(name)}</b><span class="pill small tone-none">${kind}</span><span class="grow"></span>
      <button class="btn ghost small" data-cmd="listTools" data-arg="${esc(name)}" title="Connect and list the server's tools with their policy (crew mcp)">List tools</button>
      <button class="btn danger small" data-remove title="Remove this server from ${esc(file)}">Remove</button></div>
    <p class="muted small target" title="${esc(target)}">${esc(target)}</p>
    ${refs.length ? `<p class="muted small">Reads ${refStates(refs, info.env)}. Set their values under <button type="button" class="linkbtn" data-jump="env">Environment</button>.</p>` : ""}
    <p class="removed-note">Removed from ${esc(file)} when you save.</p>
    <div class="server-fields">${serverFields(name, s, global)
      .map((f) => fieldHtml(f, team, info))
      .join("\n")}</div>
  </div>`;
}

/** On a team's page: the servers for every project, and whether this team uses each. */
function globalServersHtml(team: Team, info: TeamInfo): string {
  const g = info.global;
  if (!g) {
    return "";
  }
  const names = Object.keys(g.servers ?? {}).sort();
  const edit = button(names.length ? "Edit servers for every project…" : "Add servers for every project…", "globalTools", { kind: "ghost", small: true });
  const intro = `<p class="muted small">Servers kept once in crew's settings, which every project's team gets, unless it has its own server of the same name or skips them here. ${edit}</p>`;
  if (g.problem) {
    return `<h3 id="global-tools">From every project</h3>${intro}<p class="small tone-warn">${esc(g.problem)}</p>`;
  }
  if (!names.length) {
    return `<h3 id="global-tools">From every project <span class="count">0</span></h3>${intro}`;
  }
  const skipped = team.skip_global_mcp_servers ?? [];
  const rows = names.map((n) => {
    const s = g.servers[n] ?? {};
    const why = g.unused?.[n] ?? "";
    const isSkipped = skipped.includes(n) || skipped.includes("*");
    const state = why ? why : s.agents?.length ? `Used here, by ${s.agents.join(", ")}` : "Used here";
    const act = why ? (isSkipped ? button("Use here", "useGlobal", { arg: n, kind: "ghost", small: true }) : "") : button("Skip here", "skipGlobal", { arg: n, kind: "ghost", small: true });
    return `<div class="env-row tone-${why ? "none" : "good"}" data-global-server="${esc(n)}">
    <span class="env-sym" aria-hidden="true">${why ? "–" : "✓"}</span>
    <div class="env-name"><code>${esc(n)}</code><span class="muted small" title="${esc(serverTarget(s))}">${esc(serverTarget(s))}</span></div>
    <span class="env-state">${esc(state)}</span>
    <div class="env-actions">${act}</div>
  </div>`;
  });
  return `<h3 id="global-tools">From every project <span class="count">${names.length}</span></h3>${intro}<div class="env-list">${rows.join("\n")}</div>`;
}

function toolsSection(team: Team, info: TeamInfo, global = false): string {
  const servers = team.mcp_servers ?? {};
  const names = Object.keys(servers).sort();
  const cards = names.map((n) => serverCard(n, servers[n] ?? {}, team, info, global));
  const add = button("Add server…", "addServer", { kind: "primary", small: true, title: "Add Jenkins, GitHub, Proxmox VE or another MCP server" });
  const intro = global
    ? `Every project's team gets these servers, unless it has its own server of the same name or skips them on its Tools. Agents use their tools as <code>server__tool</code>, through crew's policy: allowed and read-only tools run, others wait for your approval. Credentials are only ever <code>\${NAME}</code> references, whose values you set under <button type="button" class="linkbtn" data-jump="env">Environment</button>.`
    : `Agents use these servers' tools as <code>server__tool</code>, through crew's policy: allowed and read-only tools run, others wait for your approval. Credentials are only ever <code>\${NAME}</code> references to environment variables, whose values you set under <button type="button" class="linkbtn" data-jump="env">Environment</button>; they never go in the file.`;
  return `<section class="card settings" id="tools"><div class="section-head"><h2>${global ? "Servers for every project" : "Tools (MCP servers)"} <span class="count">${names.length}</span></h2>${add}</div>
  <p class="muted small">${intro}</p>
  ${names.length ? `<div class="agents">${cards.join("\n")}</div>` : `<p class="muted">No servers yet. Add Jenkins to let agents read builds and logs, GitHub for issues, pull requests and Actions, or Proxmox VE for your VMs and containers.</p>`}
  ${global ? "" : globalServersHtml(team, info)}
</section>`;
}

/** The page of the MCP servers for every project (crew's global.yaml). */
export function globalToolsPage(info: TeamInfo): string {
  const head = `<header class="hero">
  <div class="hero-top"><span class="pill tone-${info.valid ? "good" : "bad"}">${info.valid ? "valid" : "has problems"}</span><span class="grow"></span>
    ${info.exists ? button("Open global.yaml", "open", { kind: "ghost" }) : ""}${button("Reload", "reload", { kind: "ghost" })}</div>
  <h1>Servers for every project</h1>
  <div class="meta"><span><code>${esc(info.path)}</code></span></div>
  <p class="muted">MCP servers set up once for this computer. Runs you start after saving get them, in every project. A project leaves one out from its own Team settings, Tools.</p>
</header>`;
  const problems = info.problems?.length
    ? `<section class="card problems"><h2>Problems in global.yaml</h2><ul>${info.problems.map((p) => `<li>${esc(p)}</li>`).join("")}</ul><p class="muted small">Fix them here or in the file. Saving is refused while the result is invalid, and runs do not start until they are fixed.</p></section>`
    : "";
  const team = info.team ?? ({ mcp_servers: {} } as unknown as Team);
  return `${head}\n${problems}\n${toolsSection(team, info, true)}\n${envSection(info.env, true)}`;
}

/**
 * The team page's Environment section: the variables the team reads keys and
 * tokens from, and the keys saved in crew, with where each value comes from.
 * Names and states only; values are typed into the host's own password box.
 * Hosts replace it on its own (a "env" message) after a key changes, so
 * unsaved edits elsewhere on the page stay.
 */
export function envSection(env: KeyList | null | undefined, global = false): string {
  const keychain = env?.keychain || "the system keychain";
  const rows = keyOrder((env?.keys ?? []).filter((k) => k.team || k.saved));
  const list = rows.length
    ? `<div class="env-list">${rows.map((k) => envRow(k, keychain)).join("\n")}</div>`
    : `<p class="muted">${global ? "These servers read" : "The team reads"} no keys or tokens yet. Add a variable here, then reference it as <code>\${NAME}</code> in a server's settings.</p>`;
  const about = global
    ? `The keys and tokens these servers read: the <code>\${NAME}</code> references in their settings. Values are kept in ${esc(keychain)}, never in a file, and every project's runs use the same saved values.`
    : `The keys and tokens the team reads: each agent's <code>api_key_env</code>, the <code>\${NAME}</code> references in its tools' settings and <code>publish.token_env</code>. Values are kept in ${esc(keychain)}, never in the team file, and only the agents and servers that use a variable receive it.`;
  return `<section class="card settings" id="env"><div class="section-head"><h2>Environment variables <span class="count">${rows.length}</span></h2>${button("New variable…", "newEnv", { kind: "secondary", small: true })}</div>
  <p class="muted small">${about} Runs started after you set a value get it.</p>
  ${env?.problem ? `<p class="small tone-warn env-problem">${esc(env.problem)}</p>` : ""}
  ${list}
</section>`;
}

function envRow(k: KeyStatus, keychain: string): string {
  const st = keyState(k, keychain);
  const why = k.team || k.used_by || "";
  const actions = k.env_only
    ? `<span class="muted small">crew does not store this variable; set it in the environment</span>`
    : k.saved
      ? `${button("Replace…", "setEnv", { arg: k.name, kind: "ghost", small: true })}${button("Remove", "removeEnv", { arg: k.name, kind: "ghost", small: true })}`
      : button(k.env ? "Save in crew…" : "Set value…", "setEnv", { arg: k.name, kind: k.env ? "ghost" : "secondary", small: true });
  return `<div class="env-row tone-${st.tone === "muted" ? "none" : st.tone}" data-env="${esc(k.name)}">
    <span class="env-sym" aria-hidden="true">${esc(st.sym)}</span>
    <div class="env-name"><code>${esc(k.name)}</code>${why ? `<span class="muted small">${esc(why)}</span>` : ""}</div>
    <span class="env-state">${esc(st.text)}</span>
    <div class="env-actions">${actions}</div>
  </div>`;
}

/** The team settings page's content. */
export function teamPage(info: TeamInfo): string {
  const head = `<header class="hero">
  <div class="hero-top"><span class="pill tone-${info.valid ? "good" : info.exists ? "bad" : "dim"}">${info.valid ? "valid" : info.exists ? "has problems" : "missing"}</span><span class="grow"></span>
    ${info.exists ? button("Open team.yaml", "open", { kind: "ghost" }) : ""}${button("Reload", "reload", { kind: "ghost" })}</div>
  <h1>Team settings</h1>
  <div class="meta"><span><code>${esc(info.path)}</code></span></div>
  <p class="muted">Changes apply to runs you start after saving; comments and formatting in the file stay as they are. A running run keeps its settings: use <button type="button" class="linkbtn" data-cmd="extendHelp">Extend Limits</button> to give it more turns, time or review rounds, or no limit.</p>
</header>`;
  if (!info.exists) {
    return `${head}<section class="card attention"><h2>No team file</h2><p>This folder has no team.yaml yet.</p><div class="toolbar">${button("Create team.yaml…", "init", { kind: "primary" })}</div></section>`;
  }
  const problems = info.problems?.length
    ? `<section class="card problems"><h2>Problems in the team file</h2><ul>${info.problems.map((p) => `<li>${esc(p)}</li>`).join("")}</ul><p class="muted small">Fix them here or in the file. Saving is refused while the result is invalid.</p></section>`
    : "";
  const team = info.team;
  if (!team) {
    return `${head}${problems}`;
  }
  const sections = teamSections(info);
  // Buttons, not <a href="#">: VS Code's webview host scrolls to the top on those.
  const tab = (id: string, title: string, n?: number) =>
    `<button type="button" class="navlink" data-jump="${esc(id)}">${esc(title)}${n === undefined ? "" : `<span class="nav-count">${n}</span>`}</button>`;
  const order = (team.agent_order?.length ? team.agent_order : Object.keys(team.agents ?? {})).filter((n) => team.agents?.[n]);
  const servers = Object.keys(team.mcp_servers ?? {}).length;
  const nav = `<nav class="settings-nav" aria-label="Team settings sections">
  <input type="search" id="filter" placeholder="Filter settings" aria-label="Filter settings">
  <div class="nav-group" role="group" aria-label="Team"><span class="nav-title">Team</span>${tab("agents", "Agents", order.length)}${tab("tools", "Tools", servers)}${tab("env", "Environment")}</div>
  <div class="nav-group" role="group" aria-label="Runs"><span class="nav-title">Runs</span>${sections.map((s) => tab(s.id, s.title)).join("")}</div>
</nav>`;
  const body: string[] = [];
  const cards = order.map((n) => agentCard(n, team.agents[n], team, info));
  body.push(`<section class="card settings" id="agents"><div class="section-head"><h2>Agents <span class="count">${cards.length}</span></h2>${button("Add agent…", "addAgent", { kind: "primary", small: true, title: "Add a supervisor, worker, reviewer or researcher" })}</div>
  <p class="muted small">Supervisors plan each request, split it into parts for their workers and check the combined result. Workers build: large ones the core of the work, small ones contained parts, which move to a large worker when a small one gets stuck. A worker in a supervisor's group works for that supervisor; shared workers work for all of them. Open an agent to change its backend, model and instructions. Model prices are API prices per million input / output tokens; with a subscription, use counts against your plan instead.</p>
  ${cards.length ? `<div class="agent-list">${cards.join("\n")}</div>` : `<p class="muted">No agents yet. Add a supervisor and a worker to start.</p>`}${modelCatalogHtml(info.choices.models, info.choices.backends)}</section>`);
  body.push(toolsSection(team, info));
  body.push(envSection(info.env));
  for (const s of sections) {
    body.push(`<section class="card settings" id="${esc(s.id)}"><h2>${esc(s.title)}</h2>${s.note ? `<p class="muted small">${esc(s.note)}</p>` : ""}<div class="fields">${s.fields.map((f) => fieldHtml(f, team, info)).join("\n")}</div></section>`);
  }
  return `${head}
${problems}
<div class="settings-layout">
${nav}
<div class="settings-body">
${body.join("\n")}
<p class="muted small none-match hidden">No setting matches the filter.</p>
</div>
</div>`;
}

/** What an agent is, as its card's head says it: "large worker", "reviewer". */
export function agentKindLabel(a: Pick<TeamAgent, "role" | "size">): string {
  return a.role === "worker" ? `${a.size === "small" ? "small" : "large"} worker` : a.role;
}

/** The line under a closed agent's name: its backend, model and effort. */
export function agentSummary(a: Pick<TeamAgent, "backend" | "model" | "effort">): string {
  return [a.backend, a.model || "default model", a.effort ? `${a.effort} effort` : ""].filter(Boolean).join(" · ");
}

/**
 * An agent's card: a head that opens and closes it, with what the agent is
 * and runs on, and its settings. The page's script opens cards (the ones
 * open before a save, a new agent, a field the filter or an error points at).
 */
function agentCard(n: string, a: TeamAgent, team: Team, info: TeamInfo): string {
  const lead = a.role === "worker" ? (a.supervisor ? `in ${a.supervisor}'s group` : "shared") : "";
  const fitRole = a.role === "worker" ? (a.size === "small" ? "small" : "worker") : a.role;
  const fieldsId = `agent-${n.replace(/[^A-Za-z0-9_-]/g, "_")}-fields`;
  return `<div class="agent-card removable collapsible" data-fit-role="${esc(fitRole)}" data-agent="${esc(n)}" data-path="${esc(JSON.stringify(["agents", n]))}">
      <div class="agent-head"><button type="button" class="agent-toggle" data-toggle aria-expanded="false" aria-controls="${esc(fieldsId)}" title="Show or hide ${esc(n)}'s settings"><span class="avatar role-${esc(a.role)}">${esc(ROLE_SYM[a.role] ?? n.slice(0, 1).toUpperCase())}</span><span class="agent-title"><span class="agent-name"><b>${esc(n)}</b><span class="muted agent-kind">${esc(agentKindLabel(a))}</span>${lead ? `<span class="pill small tone-none">${esc(lead)}</span>` : ""}</span><span class="agent-summary">${esc(agentSummary(a))}</span></span><span class="chev" aria-hidden="true"></span></button>
      <button class="btn danger small" data-remove title="Remove this agent from the team file">Remove</button></div>
      <p class="removed-note">Removed from the team file when you save.</p>
      <div class="card-fields" id="${esc(fieldsId)}">${agentFields(n, a.role, info)
        .map((f) => fieldHtml(f, team, info, a.backend))
        .join("\n")}</div>
    </div>`;
}

// ---- message composer --------------------------------------------------------

/** What the dashboard's message composer needs from a snapshot. */
export interface ComposerData {
  /** Whether the run still takes messages. */
  active: boolean;
  agents: { id: string; name: string; role: string; backend: string; state: string; sym: string }[];
  /** Who an unaddressed message goes to: the agent at work, if any (a session's supervisor). */
  preferred: string;
  /** A session: the page is a conversation with its supervisor. */
  session?: boolean;
  /** The message box's placeholder, when not the default. */
  placeholder?: string;
}

export function composerData(s: Snapshot): ComposerData {
  const agents = s.agents ?? [];
  const lead = sessionLead(s.run);
  if (lead) {
    return {
      active: !isTerminal(s.run.status) && agents.length > 0,
      agents: agents.map((a) => ({ id: a.id, name: a.name, role: a.role, backend: a.backend, state: a.state, sym: agentSym(a) })),
      preferred: lead,
      session: true,
      placeholder: `Message ${lead}… type @ to mention another agent, or @path to attach a file`,
    };
  }
  const preferred = agents.find((a) => a.state === "running") ?? agents.find((a) => a.current_task) ?? agents[0];
  return {
    active: !isTerminal(s.run.status) && agents.length > 0,
    agents: agents.map((a) => ({ id: a.id, name: a.name, role: a.role, backend: a.backend, state: a.state, sym: agentSym(a) })),
    preferred: preferred?.name ?? "",
  };
}

/** The composer bar under the run dashboard (outside <main>, so redraws keep the draft). */
export const COMPOSER = `<div id="composer" class="composer hidden" role="region" aria-label="Message the agents">
  <div class="composer-inner">
    <div id="suggest" class="suggest hidden" role="listbox" aria-label="Mention an agent or attach a file"></div>
    <div class="composer-head">
      <span class="muted small">To</span>
      <select id="to-pick" aria-label="Recipient" title="Who the message goes to; @mention agents in the message to choose several"></select>
      <span id="to-chips" class="chips"></span>
      <span id="about" class="about hidden"></span>
    </div>
    <div class="composer-row">
      <textarea id="msg" rows="1" placeholder="Message the agents… type @ to mention one, or @path to attach a file" aria-label="Message" aria-autocomplete="list" aria-controls="suggest"></textarea>
      <button id="send" class="btn primary" disabled title="Send (Enter)">Send</button>
    </div>
    <div class="composer-foot"><span id="composer-note" class="note"></span><span class="grow"></span><span class="muted small">Enter sends · Shift+Enter new line · Esc closes suggestions</span></div>
  </div>
</div>
<div id="toast" class="toast" role="status"></div>`;

/** The team page's save bar (outside <main>, so redraws keep it). */
/**
 * The Build a team page: 1, a preset; 2, how many agents of each kind; 3,
 * each agent's AI and model. media/builder.js makes the agent rows from the
 * page's data and asks the host to build. preset, when given, is chosen
 * already; otherwise steps 2 and 3 wait for one.
 */
export function builderPage(info: BuilderInfo, preset = ""): string {
  const kindIds = info.kinds.map((k) => k.id);
  const kindInfo = (id: string) => AGENT_KINDS.find((k) => k.value === id);
  const cards = info.presets
    .map((p) => {
      const efforts = Object.values(p.efforts ?? {});
      const facts = [p.backends?.length ? `${p.backends.map(backendLabel).join(", ")} only` : "", efforts.length ? `${efforts[0]} effort` : ""].filter(Boolean);
      return `<button type="button" class="preset-card"${attrs({ "data-preset": p.id, "aria-pressed": p.id === preset ? "true" : "false" })}>
  <span class="preset-title">${esc(p.title)}</span>
  <span class="preset-about">${esc(p.about)}</span>
  <span class="preset-counts">${esc(countsText(p.counts, kindIds))}</span>
  ${facts.length ? `<span class="preset-facts">${facts.map((f) => `<span>${esc(f)}</span>`).join("")}</span>` : ""}
</button>`;
    })
    .join("\n");
  const kinds = info.kinds
    .map((k) => {
      const ki = kindInfo(k.id);
      return `<div class="kind-row"${attrs({ "data-kind": k.id })}>
  <div class="kind-text"><span class="kind-label">${esc(ki?.label ?? k.id)}</span><span class="muted small">${esc(ki?.description ?? "")}</span></div>
  <div class="stepper" role="group"${attrs({ "aria-label": `${ki?.label ?? k.id} agents` })}>
    <button type="button" class="icon-btn" data-step="-1"${attrs({ "aria-label": `One ${ki?.label.toLowerCase() ?? k.id} fewer` })}>−</button>
    <output class="count-value">0</output>
    <button type="button" class="icon-btn" data-step="1"${attrs({ "aria-label": `One more ${ki?.label.toLowerCase() ?? k.id}` })}>+</button>
  </div>
</div>`;
    })
    .join("\n");
  const data = {
    preset,
    exists: info.exists,
    presets: info.presets,
    kinds: info.kinds.map((k) => ({ ...k, label: kindInfo(k.id)?.label ?? k.id })),
    backends: info.backends.map((b) => ({ id: b, label: backendLabel(b) })),
  };
  // In a JSON script element, "<" is the only character that could end it early.
  const json = JSON.stringify(data).replace(/</g, "\\u003c");
  return `<header class="hero">
  <h1>Build a team</h1>
  <div class="meta"><span><code>${esc(info.path)}</code></span></div>
  <p class="muted">Choose a preset, how many agents of each kind, and each agent's AI and model. crew writes the team file; you can change any of it later on the team settings page.</p>
</header>
${info.exists ? `<section class="card attention"><p>This folder has a team file already. Building replaces it.</p></section>` : ""}
<section class="card builder-step" id="step-preset">
  <h2><span class="step-num">1</span>Preset</h2>
  <p class="muted small">A preset sets how the team spends tokens: which model each agent starts on, its reasoning effort, the review rounds and the run's limits.</p>
  <div class="preset-grid">${cards}</div>
</section>
<section class="card builder-step" id="step-counts">
  <h2><span class="step-num">2</span>How many agents</h2>
  <div class="kind-rows">${kinds}</div>
</section>
<section class="card builder-step" id="step-agents">
  <div class="section-head"><h2><span class="step-num">3</span>Each agent's AI and model</h2>${button("↻ List models again", "refreshModels", { kind: "ghost", small: true, title: "Ask each AI for its models again" })}</div>
  <p class="muted small">The preset picks each model; change any of them. Prices are API prices per million input / output tokens; with a subscription, use counts against your plan instead.</p>
  <div id="agent-rows" class="agent-rows"></div>
</section>
<div class="builder-bar">
  <span id="build-summary" class="muted"></span>
  <span class="grow"></span>
  <button type="button" id="build" class="btn primary">${info.exists ? "Replace team file" : "Create team"}</button>
</div>
${modelCatalogHtml(info.models, info.backends)}
<script type="application/json" id="builder-data">${json}</script>`;
}

export const SAVE_BAR = `<div id="savebar" class="savebar" role="region" aria-label="Unsaved changes">
  <span id="dirty-count"></span><span class="grow"></span>
  <span class="muted small">Ctrl+S saves</span>
  <button id="discard" class="btn ghost">Discard</button>
  <button id="save" class="btn primary">Save</button>
</div>
<div id="toast" class="toast" role="status"></div>`;
