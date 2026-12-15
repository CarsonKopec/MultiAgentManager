// Where crew runs: this computer, or a server reached over SSH, such as a
// container on a Proxmox node. The app shows one place at a time; switching
// reloads the page, and each place keeps its own projects and page state.
// The app can also keep this computer linked to a server while it is open,
// so the server reaches its sessions and runs the work it queued for it.

import { app, asError } from "./bridge";
import type { Ctx } from "./context";
import { pathKey } from "./paths";
import { type Choice, choose, confirm, guard, h, icon, prompt, toast } from "./ui";

type Pick = { kind: "use"; host: string } | { kind: "add" } | { kind: "remove" } | { kind: "link" };

const SSH_ADDRESS = /^[A-Za-z0-9_.@:%[\]-]{1,200}$/;
const GIT_URL = /^(https?:\/\/|ssh:\/\/|file:\/\/|git@[^:]+:)/;

/** The sidebar's button for choosing where crew runs. */
export function placeButton(ctx: Ctx): HTMLElement {
  const where = ctx.info.server ?? "";
  const title = where ? `Showing crew on ${where}. Switch places or manage servers` : "Showing crew on this computer. Add a server or switch";
  return h("button", { class: "icon-btn small", title, "aria-label": title, onclick: () => void guard(() => openPlaces(ctx)) }, icon("terminal", "icon small"));
}

/** Where the status line says crew is, when it is not this computer. */
export function placeLabel(ctx: Ctx): string {
  return ctx.info.server ? ` on ${ctx.info.server}` : "";
}

async function openPlaces(ctx: Ctx): Promise<void> {
  const st = await app().Servers();
  const here = ctx.info.server ?? "";
  const items: Choice<Pick>[] = [
    { label: here === "" ? "This computer ✓" : "This computer", description: "crew and the projects on this computer", value: { kind: "use", host: "" } },
    ...st.servers.map((s): Choice<Pick> => ({
      label: here === s ? `${s} ✓` : s,
      description: st.link === s ? "crew on this server, over SSH; this computer is linked to it" : "crew on this server, over SSH",
      value: { kind: "use", host: s },
    })),
    { label: "Add a server…", description: "crew running on an always-on machine, such as a Proxmox container", value: { kind: "add" } },
  ];
  if (st.servers.length > 0) {
    items.push({
      label: st.link ? `Linked to ${st.link}…` : "Link this computer to a server…",
      description: "While the app is open, the server reaches this computer's sessions (for Discord) and runs the work it queued for this computer.",
      value: { kind: "link" },
    });
    items.push({ label: "Remove a server…", value: { kind: "remove" } });
  }
  const pick = await choose("Where crew runs", items, "The app shows one place at a time, and each keeps its own projects.");
  switch (pick?.kind) {
    case "use":
      if (pick.host !== here) {
        await app().UseServer(pick.host);
        location.reload();
      }
      return;
    case "add":
      return addServer();
    case "link":
      return chooseLink(st.servers, st.link);
    case "remove":
      return removeServer(st.servers, here);
  }
}

/** Shows crew on a server, or on this computer (""); the page reloads. */
export async function useServer(host: string): Promise<void> {
  await app().UseServer(host);
  location.reload();
}

export async function addServer(): Promise<void> {
  const raw = await prompt({
    title: "Add a server",
    prompt: "The SSH address of the machine crew runs on, as you would type it after ssh. The app logs in with your SSH key, without a password prompt. Set the server up with: sudo crew server install",
    placeholder: "root@crew.lan",
    validate: (v) => (SSH_ADDRESS.test(v.trim()) && !v.trim().startsWith("-") ? "" : "Write it as you would after ssh, such as root@crew.lan"),
  });
  const host = raw?.trim();
  if (!host) {
    return;
  }
  toast(`Connecting to ${host}…`);
  try {
    toast(`${host}: ${await app().CheckServer(host)}`, "good");
  } catch (err) {
    const ok = await confirm({ title: `crew did not answer on ${host}`, detail: asError(err).message, ok: "Add it anyway" });
    if (ok !== "ok") {
      return;
    }
  }
  await app().AddServer(host);
  const go = await confirm({ title: `Show ${host} now?`, detail: "The app switches to the server's projects and runs. The same button switches back.", ok: "Show it" });
  if (go === "ok") {
    await app().UseServer(host);
    location.reload();
  }
}

export async function chooseLink(servers: string[], linked: string): Promise<void> {
  const items: Choice<string>[] = servers.map((s) => ({ label: linked === s ? `${s} ✓` : s, value: s }));
  if (linked) {
    items.push({ label: "Stop linking", description: "Work the server queues for this computer waits until it links again.", value: "" });
  }
  const host = await choose(
    "Link this computer to…",
    items,
    "While the crew app is open, this computer stays linked: the server reaches its sessions and runs the work it queued for it. It also runs this computer's scheduled jobs. To stay linked without the app, run crew link at login.",
  );
  if (host === undefined || host === linked) {
    return;
  }
  await app().SetLink(host);
  toast(host ? `This computer links to ${host} while the app is open.` : "This computer no longer links to a server.", "good");
}

async function removeServer(servers: string[], here: string): Promise<void> {
  const host = await choose("Remove which server?", servers.map((s) => ({ label: s, value: s })), "Only the app forgets it; crew on the server keeps running.");
  if (host) {
    await forgetServer(host, here);
  }
}

/** Forgets a server, after asking; crew on it keeps running. */
export async function forgetServer(host: string, here: string): Promise<void> {
  if ((await confirm({ title: `Remove ${host}?`, detail: "Only the app forgets it; crew on the server keeps running.", ok: "Remove", danger: true })) !== "ok") {
    return;
  }
  await app().RemoveServer(host);
  if (host === here) {
    location.reload();
  } else {
    toast(`Removed ${host}.`);
  }
}

/** Asks for a repository to add: a folder here, or on a server a folder or a git URL to clone there. */
export async function pickRepo(ctx: Ctx): Promise<string> {
  const host = ctx.info.server;
  if (!host) {
    return app().PickFolder("Choose a git repository for crew");
  }
  const raw = await prompt({
    title: `Add a repository on ${host}`,
    prompt: "A folder on the server with a git repository in it, or a git URL to clone there (into ~/projects).",
    placeholder: "https://github.com/you/app.git or /root/projects/app",
  });
  const target = raw?.trim();
  if (!target) {
    return "";
  }
  const url = GIT_URL.test(target);
  if (url) {
    toast(`Cloning on ${host}…`);
  }
  const res = await ctx.client.request<{ repo: string; has_team: boolean }>("add_project", url ? { url: target } : { repo: target }, 10 * 60_000);
  if (!res.has_team) {
    toast(`${res.repo} has no team.yaml yet; make one from the project's page.`, "info", 8000);
  }
  return res.repo;
}

/** On a server, adds the projects crew knows there to the sidebar. */
export async function syncServerProjects(ctx: Ctx): Promise<void> {
  if (!ctx.info.server) {
    return;
  }
  try {
    const list = await ctx.client.request<{ name: string; repo: string }[] | null>("projects");
    const known = new Set([...ctx.settings.projects, ...ctx.settings.hidden].map((p) => pathKey(p)));
    let added = false;
    for (const p of list ?? []) {
      if (!known.has(pathKey(p.repo))) {
        ctx.settings.projects.push(p.repo);
        added = true;
      }
    }
    if (added) {
      ctx.saveSettings();
    }
  } catch (err) {
    console.warn(asError(err).message);
  }
}
