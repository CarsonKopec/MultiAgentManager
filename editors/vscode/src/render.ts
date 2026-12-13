// Markdown rendering for the read-only documents the extension opens:
// plans, task conversations and run summaries. No vscode dependency.

import {
  AgentEvent,
  Snapshot,
  Task,
  agentName,
  checkLabel,
  checkMark,
  ciMark,
  duration,
  firstLine,
  groupByStage,
  stageName,
  prLabel,
  shortRev,
  stageState,
  taskTitle,
} from "./model";

/** Escapes text for inline Markdown. */
export function md(s: string): string {
  return (s ?? "").replace(/([\\`*_{}\[\]<>#|])/g, "\\$1");
}

function fence(text: string, lang = ""): string {
  let ticks = "```";
  while (text.includes(ticks)) {
    ticks += "`";
  }
  return `${ticks}${lang}\n${text.replace(/\s+$/, "")}\n${ticks}`;
}

function quote(text: string): string {
  return text
    .replace(/\s+$/, "")
    .split(/\r?\n/)
    .map((l) => "> " + l)
    .join("\n");
}

function time(iso: string): string {
  const d = new Date(iso);
  if (isNaN(d.getTime())) {
    return "";
  }
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

/** The pipeline line the TUI shows: Plan ✓ done › Build ● active › … */
export function pipeline(s: Snapshot): string {
  const marks: Record<string, string> = { done: "✓", active: "●", waiting: "◐", "needs attention": "!", queued: "○" };
  const parts: string[] = [];
  for (const [stage, ts] of groupByStage(s.tasks ?? [])) {
    const st = stageState(ts);
    let p = `${stageName(stage, ts)} ${marks[st] ?? "○"} ${st}`;
    if (stage === "Build") {
      const rev = Math.max(0, ...ts.map((t) => t.revision));
      if (rev > 1) {
        p += ` rev ${rev}`;
      }
    }
    if (stage === "Review" && ts.length > 1) {
      p += ` ×${ts.length}`;
    }
    parts.push(p);
  }
  if (s.ci) {
    const m = ciMark(s.ci);
    parts.push(`CI ${m.sym} ${m.word}${s.ci.attempt > 1 ? ` try ${s.ci.attempt}` : ""}`);
  }
  parts.push(`Result ${s.run.status}`);
  return parts.join(" › ");
}

/** The CI section of a run overview. */
function renderCI(s: Snapshot, out: string[]): void {
  const ci = s.ci;
  if (!ci) {
    return;
  }
  const m = ciMark(ci);
  out.push(`## CI — ${md(prLabel(ci))}${ci.attempt > 1 ? ` · try ${ci.attempt}` : ""}`, "");
  out.push(`**${m.sym} ${md(m.word)}**${ci.summary ? " — " + md(ci.summary) : ""} · commit \`${shortRev(ci.commit)}\` · ${ci.pr_url}`, "");
  if (ci.error) {
    out.push(`> ${md(ci.error)}`, "");
  }
  const checks = ci.checks ?? [];
  if (checks.length > 0) {
    out.push("| | Check | Result | Time |", "|---|---|---|---|");
    for (const c of checks) {
      const cm = checkMark(c);
      const name = c.link ? `[${md(checkLabel(c))}](${c.link})` : md(checkLabel(c));
      out.push(`| ${cm.sym} | ${name}${c.required ? "" : " *(optional)*"} | ${md(cm.word)} | ${duration(c.started_at, c.completed_at)} |`);
    }
    out.push("");
  }
  if (ci.coderabbit) {
    const comments = ci.comments ?? [];
    out.push(`**CodeRabbit:** ${ci.coderabbit}${comments.length ? ` · ${comments.length} comment${comments.length === 1 ? "" : "s"}` : ""}`, "");
    for (const f of comments) {
      const loc = f.file ? ` \`${f.file}${f.line ? ":" + f.line : ""}\`` : "";
      out.push(`- **${md(f.severity)}**${loc}: ${md(firstLine(f.text, 300))}`);
    }
    if (comments.length) {
      out.push("");
    }
  }
}

/** A run overview: goal, pipeline, tasks, pending decisions. */
export function renderRun(s: Snapshot): string {
  const r = s.run;
  const out: string[] = [];
  out.push(`# ${md(firstLine(r.goal, 120))}`);
  out.push("");
  out.push(`\`${r.id}\` · **${r.status}**${r.status_reason ? " — " + md(r.status_reason) : ""}`);
  out.push("");
  out.push(`- Branch \`${r.branch}\` from \`${shortRev(r.base_commit)}\``);
  out.push(`- ${r.total_turns} turns${r.cost_known ? ` · $${r.cost_usd.toFixed(2)}` : ""} · ${r.input_tokens + r.output_tokens} tokens`);
  if (r.pr_url) {
    out.push(`- Pull request: ${r.pr_url}`);
  }
  out.push("");
  out.push(`**${md(pipeline(s))}**`);
  out.push("");
  if (r.goal.includes("\n")) {
    out.push("## Request", "", r.goal, "");
  }
  const pend = [...(s.approvals ?? []).filter((a) => a.status === "pending"), ...(s.questions ?? []).filter((q) => q.status === "open" && q.addressee === "human")];
  if (pend.length > 0) {
    out.push("## Waiting for you", "");
    for (const a of s.approvals ?? []) {
      if (a.status === "pending") {
        out.push(`- Approval (${a.kind}): ${md(a.action)} — requested by ${md(a.requester)}`);
      }
    }
    for (const q of s.questions ?? []) {
      if (q.status === "open" && q.addressee === "human") {
        out.push(`- ${md(q.asker)} asks: ${md(firstLine(q.text, 200))}`);
      }
    }
    out.push("");
  }
  out.push("## Tasks", "");
  for (const [stage, ts] of groupByStage(s.tasks ?? [])) {
    out.push(`**${stageName(stage, ts)}**`, "");
    for (const t of ts) {
      const owner = agentName(s.agents, t.owner_agent_id);
      out.push(`- #${t.seq} ${md(taskTitle(t))} — ${t.state}${owner ? " · " + md(owner) : ""}${t.state_reason ? " (" + md(t.state_reason) + ")" : ""}`);
    }
    out.push("");
  }
  renderCI(s, out);
  return out.join("\n");
}

/** The latest plan, with earlier versions listed by summary. */
export function renderPlan(s: Snapshot): string {
  const plans = [...(s.plans ?? [])].sort((a, b) => b.version - a.version);
  if (plans.length === 0) {
    return `# Plan\n\nNo plan has been proposed yet for \`${s.run.id}\`.\n`;
  }
  const p = plans[0];
  const out: string[] = [];
  out.push(`# Plan v${p.version} — ${p.status}`);
  out.push("");
  out.push(`By ${md(p.author)}${p.edited_by ? `, edited by ${md(p.edited_by)}` : ""}`);
  out.push("");
  if (p.summary) {
    out.push(`> ${md(p.summary)}`, "");
  }
  out.push(p.body.trim(), "");
  const crit = p.acceptance_criteria ?? [];
  if (crit.length > 0) {
    out.push("## Acceptance criteria", "");
    for (const c of crit) {
      out.push(`- ${md(c)}`);
    }
    out.push("");
  }
  if (plans.length > 1) {
    out.push("## Earlier versions", "");
    for (const q of plans.slice(1)) {
      out.push(`- v${q.version} (${q.status}): ${md(firstLine(q.summary || q.body, 120))}`);
    }
    out.push("");
  }
  return out.join("\n");
}

/** Short summary of a tool call list: read_file ×2, run_check (1 failed). */
function toolSummary(calls: { name: string; status?: string }[]): string {
  const order: string[] = [];
  const count = new Map<string, { n: number; failed: number; running: number }>();
  for (const c of calls) {
    let e = count.get(c.name);
    if (!e) {
      e = { n: 0, failed: 0, running: 0 };
      count.set(c.name, e);
      order.push(c.name);
    }
    e.n++;
    if (c.status === "failed" || c.status === "error") {
      e.failed++;
    }
    if (c.status === "running" || c.status === "started") {
      e.running++;
    }
  }
  return order
    .map((n) => {
      const e = count.get(n)!;
      let s = `\`${n}\`` + (e.n > 1 ? ` ×${e.n}` : "");
      const notes: string[] = [];
      if (e.failed) {
        notes.push(`${e.failed} failed`);
      }
      if (e.running) {
        notes.push("running");
      }
      return notes.length ? `${s} (${notes.join(", ")})` : s;
    })
    .join(", ");
}

/**
 * A task's conversation: agent text, messages, reports and coordinator
 * events. Consecutive tool calls by one agent collapse into one line, with
 * each call's input and output in a collapsible block.
 */
export function renderTimeline(s: Snapshot, task: Task, events: AgentEvent[]): string {
  const out: string[] = [];
  const owner = agentName(s.agents, task.owner_agent_id);
  out.push(`# #${task.seq} ${md(taskTitle(task))}`);
  out.push("");
  out.push(`**${task.state}**${task.state_reason ? " — " + md(task.state_reason) : ""}${owner ? ` · owner ${md(owner)}` : ""}${task.revision ? ` · revision ${task.revision}` : ""}`);
  out.push("");
  if (task.description && task.description.trim() !== task.title.trim()) {
    out.push(quote(task.description), "");
  }
  out.push("---", "");

  type Call = { name: string; status?: string; input?: string; output?: string; callId?: string };
  let run: { actor: string; at: string; calls: Call[] } | undefined;
  const flush = () => {
    if (!run) {
      return;
    }
    const n = run.calls.length;
    out.push(`<details><summary>▸ ${md(run.actor)} made ${n} tool call${n === 1 ? "" : "s"}: ${toolSummary(run.calls)}</summary>`, "");
    for (const c of run.calls) {
      out.push(`**${md(c.name)}**${c.status ? ` — ${c.status}` : ""}`, "");
      if (c.input) {
        out.push(fence(clip(c.input, 4000), "json"), "");
      }
      if (c.output) {
        out.push(fence(clip(c.output, 4000)), "");
      }
    }
    out.push("</details>", "");
    run = undefined;
  };

  for (const e of events) {
    const actor = e.actor || "crew";
    if (e.type === "turn.tool") {
      const p = (e.payload ?? {}) as { name?: string; input?: string; output?: string; status?: string; call_id?: string };
      if (run && run.actor !== actor) {
        flush();
      }
      if (!run) {
        run = { actor, at: e.created_at, calls: [] };
      }
      // A later event for the same call updates it (started → completed).
      const prev = p.call_id ? run.calls.find((c) => c.callId === p.call_id) : undefined;
      if (prev) {
        prev.status = p.status ?? prev.status;
        prev.output = p.output ?? prev.output;
        prev.input = prev.input || p.input;
      } else {
        run.calls.push({ name: p.name ?? "tool", status: p.status, input: p.input, output: p.output, callId: p.call_id });
      }
      continue;
    }
    // Usage and agent-state updates are noise in a conversation.
    if (e.type === "usage.updated" || e.type === "agent.state") {
      continue;
    }
    flush();
    const at = time(e.created_at);
    switch (e.type) {
      case "turn.text": {
        const text = (e.payload?.text as string) ?? e.summary ?? "";
        out.push(`**${md(actor)}** · ${at}`, "", text.trim(), "");
        break;
      }
      case "message.created": {
        const m = e.payload ?? {};
        out.push(`**${md(m.sender ?? actor)} → ${md(m.recipient ?? "")}** · ${at}`, "", quote(String(m.body ?? e.summary ?? "")), "");
        break;
      }
      case "report.submitted": {
        const p = e.payload ?? {};
        const what = p.notes ? "Reviewer notes on the answer" : p.answer ? "Answer" : `Report — revision ${p.revision ?? ""}`;
        out.push(`### ${what} · ${md(actor)} · ${at}`, "");
        if (p.text) {
          out.push(String(p.text).trim(), "");
        } else if (p.summary) {
          out.push(String(p.summary), "");
        }
        break;
      }
      case "review.recorded": {
        const p = e.payload ?? {};
        const findings = (p.findings ?? []) as { severity: string; file?: string; line?: number; text: string }[];
        out.push(`### Review by ${md(p.reviewer ?? actor)}: ${md(p.verdict ?? "")} · ${at}`, "");
        if (p.summary) {
          out.push(String(p.summary).trim(), "");
        }
        for (const f of findings) {
          const loc = f.file ? ` \`${f.file}${f.line ? ":" + f.line : ""}\`` : "";
          out.push(`- **${md(f.severity)}**${loc}: ${md(f.text)}`);
        }
        if (findings.length) {
          out.push("");
        }
        break;
      }
      case "question.created":
      case "question.answered":
      case "approval.requested":
      case "approval.decided":
      case "plan.proposed":
      case "plan.approved":
      case "commit.created":
      case "check.completed":
      case "document.attached":
      case "external.action":
      case "policy.denied":
      case "limit.reached":
      case "agent.limited":
      case "run.applied":
      case "run.apply_failed":
        out.push(`- *${at}* **${md(actor)}**: ${md(e.summary ?? e.type)}`, "");
        break;
      default:
        out.push(`- *${at}* ${md(e.summary ?? e.type)}`, "");
    }
  }
  flush();
  return out.join("\n");
}

function clip(s: string, n: number): string {
  return s.length > n ? s.slice(0, n) + `\n… (${s.length - n} more characters)` : s;
}
