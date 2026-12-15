// Hosts one of the VS Code extension's dashboard pages (run.js or team.js)
// in a frame. The page talks to its host through acquireVsCodeApi(); the
// frame's shim.js provides that and relays messages here.

import { escapeHtml } from "./markdown";

export type FrameMessage = { cmd?: string; arg?: string; [k: string]: unknown };

export interface FrameOptions {
  /** The page's scripts in vs/, in order (shim.js comes first). */
  scripts: string[];
  /** Markup after <main>, such as the run composer. */
  extra: string;
  /** The page's saved state (its getState()), such as a draft message. */
  state?: unknown;
  title: string;
  onMessage: (m: FrameMessage) => void;
  /** Called with the page's setState() value. */
  onState?: (s: unknown) => void;
}

export class PageFrame {
  readonly el: HTMLIFrameElement;
  private readonly onWindowMessage: (e: MessageEvent) => void;

  constructor(private readonly opts: FrameOptions) {
    this.el = document.createElement("iframe");
    this.el.className = "page-frame";
    this.el.title = opts.title;
    const state = opts.state === undefined ? "" : ` data-state="${escapeHtml(JSON.stringify(opts.state))}"`;
    const scripts = ["shim.js", ...opts.scripts].map((s) => `<script src="vs/${s}"></script>`).join("\n");
    // Relative URLs in a srcdoc frame resolve against this page's address.
    this.el.addEventListener("load", () => {
      // A theme switch may have happened while the frame was loading.
      if (this.el.contentDocument) this.el.contentDocument.documentElement.dataset.theme = document.documentElement.dataset.theme;
      this.el.contentDocument?.addEventListener("keydown", (event) => {
        // The app's own shortcuts: Quick open and Settings.
        if ((event.ctrlKey || event.metaKey) && (event.key.toLowerCase() === "k" || event.key === ",")) {
          event.preventDefault();
          document.dispatchEvent(new KeyboardEvent("keydown", event));
        }
      });
    });
    this.el.srcdoc = `<!DOCTYPE html>
<html lang="en" data-theme="${escapeHtml(document.documentElement.dataset.theme ?? "")}"${state}>
<head>
<meta charset="utf-8">
<base href="${escapeHtml(new URL(".", location.href).href)}">
<link rel="stylesheet" href="theme.css">
<link rel="stylesheet" href="vs/crew.css">
<link rel="stylesheet" href="vs/frame.css">
<title>${escapeHtml(opts.title)}</title>
</head>
<body>
<div id="banner" class="banner hidden"></div>
<main id="main"><p class="muted">Loading…</p></main>
${opts.extra}
${scripts}
</body>
</html>`;
    this.onWindowMessage = (e: MessageEvent) => {
      if (e.source !== this.el.contentWindow) {
        return;
      }
      const d = e.data as { __crew?: string; msg?: FrameMessage; state?: unknown };
      if (d?.__crew === "msg" && d.msg) {
        this.opts.onMessage(d.msg);
      } else if (d?.__crew === "state") {
        this.opts.onState?.(d.state);
      } else if (d?.__crew === "link" && typeof d.msg?.arg === "string") {
        this.opts.onMessage({ cmd: "openUrl", arg: d.msg.arg });
      }
    };
    window.addEventListener("message", this.onWindowMessage);
  }

  /** Sends a message to the page, as VS Code's webview.postMessage does. */
  post(m: unknown): void {
    this.el.contentWindow?.postMessage(m, "*");
  }

  dispose(): void {
    window.removeEventListener("message", this.onWindowMessage);
    this.el.remove();
  }
}
