// Read-only documents: run overviews, plans, task conversations, reports and
// diffs (crew: scheme), and file contents at a commit (crew-git: scheme).

import { execFile } from "node:child_process";
import * as vscode from "vscode";
import { approvalLabel, shortRev } from "./model";
import { md, renderPlan, renderRun, renderTimeline } from "./render";
import { CrewState } from "./state";

export const SCHEME = "crew";
export const GIT_SCHEME = "crew-git";

/** crew:/<run>/<kind>/<id>.<ext> */
export function docUri(run: string, kind: "run" | "plan" | "task" | "artifact" | "diff" | "approval", id = "", ext = "md"): vscode.Uri {
  const name = id ? `${kind}/${encodeURIComponent(id)}.${ext}` : `${kind}.${ext}`;
  return vscode.Uri.from({ scheme: SCHEME, path: `/${run}/${name}` });
}

function parse(uri: vscode.Uri): { run: string; kind: string; id: string } {
  const parts = uri.path.replace(/^\//, "").split("/");
  const run = parts[0] ?? "";
  if (parts.length === 2) {
    return { run, kind: parts[1].replace(/\.[^.]+$/, ""), id: "" };
  }
  return { run, kind: parts[1] ?? "", id: decodeURIComponent((parts[2] ?? "").replace(/\.[^.]+$/, "")) };
}

export class CrewDocuments implements vscode.TextDocumentContentProvider, vscode.Disposable {
  private readonly changed = new vscode.EventEmitter<vscode.Uri>();
  readonly onDidChange = this.changed.event;
  private readonly sub: vscode.Disposable;
  private readonly timers = new Map<string, NodeJS.Timeout>();

  constructor(private readonly state: CrewState) {
    // Open documents of a run follow its events.
    this.sub = state.onDidChange((run) => {
      if (!run) {
        return;
      }
      for (const doc of vscode.workspace.textDocuments) {
        if (doc.uri.scheme !== SCHEME) {
          continue;
        }
        const p = parse(doc.uri);
        if (p.run !== run || p.kind === "artifact" || p.kind === "diff") {
          continue;
        }
        const key = doc.uri.toString();
        if (this.timers.has(key)) {
          continue;
        }
        this.timers.set(
          key,
          setTimeout(() => {
            this.timers.delete(key);
            this.changed.fire(doc.uri);
          }, 500),
        );
      }
    });
  }

  async provideTextDocumentContent(uri: vscode.Uri): Promise<string> {
    const { run, kind, id } = parse(uri);
    const client = this.state.client;
    try {
      const snap = this.state.snapshots.get(run) ?? (await this.state.load(run));
      if (!snap) {
        return `# ${run}\n\nThis run could not be loaded. See the crew output channel for details.\n`;
      }
      switch (kind) {
        case "run":
          return renderRun(snap);
        case "plan":
          return renderPlan(snap);
        case "task": {
          const task = snap.tasks?.find((t) => t.id === id);
          if (!task) {
            return `Task ${id} is not part of run ${run}.`;
          }
          return renderTimeline(snap, task, await client.timeline(run, id));
        }
        case "artifact": {
          const a = await client.artifact(run, id);
          const more = a.size > a.text.length ? `\n\n*(showing ${a.text.length} of ${a.size} bytes)*\n` : "";
          return a.text + more;
        }
        case "diff": {
          const d = await client.diff(run, id === "workspace" ? "" : id);
          return `# ${d.label} ${shortRev(d.revision)}\n${d.diff || "# no changes\n"}`;
        }
        case "approval": {
          const a = snap.approvals?.find((x) => x.id === id);
          if (!a) {
            return `Approval ${id} is not part of run ${run}.`;
          }
          const out = [`# ${md(approvalLabel(a))}`, "", `**${a.status}** · ${a.kind} approval requested by ${md(a.requester)}`, ""];
          if (a.target) {
            out.push(`Target: ${md(a.target)}`, "");
          }
          if (a.revision) {
            out.push(`Revision: \`${shortRev(a.revision)}\``, "");
          }
          if (a.args !== undefined && a.args !== null) {
            out.push("```json", JSON.stringify(a.args, null, 2), "```", "");
          }
          if (a.note) {
            out.push(`Note: ${md(a.note)}`, "");
          }
          return out.join("\n");
        }
      }
      return `Unknown crew document: ${uri.path}`;
    } catch (err) {
      return `# Error\n\n${md((err as Error).message)}\n`;
    }
  }

  dispose(): void {
    this.sub.dispose();
    for (const t of this.timers.values()) {
      clearTimeout(t);
    }
    this.changed.dispose();
  }
}

/** crew-git:/<path>?{"repo","rev"} is the file at a revision; empty if absent. */
export function gitUri(repo: string, rev: string, path: string): vscode.Uri {
  return vscode.Uri.from({ scheme: GIT_SCHEME, path: "/" + path, query: JSON.stringify({ repo, rev }) });
}

export class GitContent implements vscode.TextDocumentContentProvider {
  provideTextDocumentContent(uri: vscode.Uri): Promise<string> {
    let q: { repo?: string; rev?: string };
    try {
      q = JSON.parse(uri.query);
    } catch {
      return Promise.resolve("");
    }
    if (!q.repo || !q.rev) {
      return Promise.resolve("");
    }
    const path = uri.path.replace(/^\//, "");
    return new Promise((resolve) => {
      execFile("git", ["-C", q.repo!, "show", `${q.rev}:${path}`], { maxBuffer: 64 << 20, windowsHide: true }, (err, stdout) => {
        resolve(err ? "" : stdout);
      });
    });
  }
}

/** Opens a Markdown document rendered, falling back to the source. */
export async function openMarkdown(uri: vscode.Uri): Promise<void> {
  try {
    await vscode.commands.executeCommand("markdown.showPreview", uri);
  } catch {
    const doc = await vscode.workspace.openTextDocument(uri);
    await vscode.languages.setTextDocumentLanguage(doc, "markdown");
    await vscode.window.showTextDocument(doc, { preview: true });
  }
}
