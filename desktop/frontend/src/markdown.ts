// Markdown to HTML for plans, reports and conversations. Agents write this
// text, so raw HTML in it is shown as text, links keep only safe targets, and
// images are not loaded.

import { Lexer, Marked, type Tokens } from "marked";

export function escapeHtml(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c] as string);
}

/** Whether a link target may be followed: web links and in-page anchors. */
export function safeHref(href: string): boolean {
  return /^https?:\/\//i.test(href) || /^#[\w-]*$/.test(href);
}

// Conversations fold tool calls into <details><summary>…</summary> … </details>
// (render.ts). Those two tags pass through bare, with the summary rendered as
// inline markdown; any other HTML is shown as text.
const OPEN_DETAILS = /^<details><summary>([^<>]*(?:\\[<>][^<>]*)*)<\/summary>\s*$/;
const CLOSE_DETAILS = /^<\/details>\s*$/;

const marked = new Marked({
  gfm: true,
  breaks: false,
  async: false,
  renderer: {
    html(this: any, { text }: Tokens.HTML | Tokens.Tag): string {
      const open = OPEN_DETAILS.exec(text);
      if (open) {
        return `<details><summary>${this.parser.parseInline(Lexer.lexInline(open[1] ?? ""))}</summary>`;
      }
      if (CLOSE_DETAILS.test(text)) {
        return "</details>";
      }
      return escapeHtml(text);
    },
    link(this: any, { href, title, tokens }: Tokens.Link): string {
      const text = this.parser.parseInline(tokens);
      if (!safeHref(href)) {
        return `<span class="link-off" title="${escapeHtml(href)}">${text}</span>`;
      }
      const t = title ? ` title="${escapeHtml(title)}"` : "";
      return `<a href="${escapeHtml(href)}"${t} data-href="${escapeHtml(href)}">${text}</a>`;
    },
    image({ href, text }: Tokens.Image): string {
      return `<span class="image-off" title="${escapeHtml(href)}">[image: ${escapeHtml(text || href)}]</span>`;
    },
  },
});

/** Renders markdown to HTML that is safe to insert into the page. */
export function renderMarkdown(src: string): string {
  return marked.parse(src) as string;
}
