// Starting a session: a conversation with one of the team's supervisors
// instead of a run with a fixed goal (crew session). The project page's
// Start session button and the sidebar's New session use this.

import { type TeamAgent, teamSupervisors } from "../../../editors/vscode/src/model";
import type { Ctx } from "./context";
import { choose, fill, h, icon, toast } from "./ui";

function describe(a: TeamAgent | undefined): string {
  if (!a) {
    return "";
  }
  return [a.backend, a.model].filter(Boolean).join(" · ");
}

/**
 * The supervisor to talk with: asked when the team has several. "" lets
 * crew pick the team's default; undefined means the user cancelled.
 */
async function pickSupervisor(ctx: Ctx, repo: string): Promise<string | undefined> {
  let names: string[] = [];
  let agents: Record<string, TeamAgent> = {};
  try {
    const info = await ctx.client.team(repo);
    names = teamSupervisors(info.team);
    agents = info.team?.agents ?? {};
  } catch {
    // crew says what is wrong with the team file when the session starts.
    return "";
  }
  if (names.length <= 1) {
    return names[0] ?? "";
  }
  return choose(
    "Talk with which supervisor?",
    names.map((n) => ({ label: n, description: describe(agents[n]), value: n })),
    "The supervisor answers you, plans the work you ask for and sends it to its workers.",
  );
}

/**
 * Starts a session in repo and opens it. message, if any, is the first
 * thing said to the supervisor. Reports whether a session started.
 */
export async function startSession(ctx: Ctx, repo: string, message = ""): Promise<boolean> {
  const supervisor = await pickSupervisor(ctx, repo);
  if (supervisor === undefined) {
    return false;
  }
  const res = await ctx.client.startSession(repo, { supervisor, message });
  toast(`Session with ${res.supervisor} started on ${res.branch}.`, "good", 5000);
  for (const w of res.warnings ?? []) {
    toast(`Warning: ${w}`, "bad");
  }
  if (res.message_error) {
    toast(`The session started, but your message was not sent: ${res.message_error}`, "bad", 9000);
  }
  await ctx.store.refreshRuns();
  void ctx.store.load(res.run_id);
  ctx.nav({ view: "run", run: res.run_id });
  return true;
}

/**
 * A Start session button for a page with a message box: what is written
 * there becomes the first message, and the box is cleared once it is sent.
 */
export function sessionButton(ctx: Ctx, repo: string, text: () => string, clear: () => void): HTMLButtonElement {
  let busy = false;
  const label = () => [icon("users"), "Start session"];
  const btn = h(
    "button",
    {
      class: "btn ghost",
      title: "Talk with the team's supervisor: it answers your questions and plans work when you ask for it. What you wrote above is your first message.",
      onclick: () => void go(),
    },
    ...label(),
  );
  const go = async () => {
    if (busy) {
      return;
    }
    busy = true;
    btn.disabled = true;
    btn.textContent = "Starting…";
    try {
      if (await startSession(ctx, repo, text().trim())) {
        clear();
      }
    } catch (err) {
      toast((err as Error).message, "bad");
    } finally {
      busy = false;
      btn.disabled = false;
      fill(btn, ...label());
    }
  };
  return btn;
}
