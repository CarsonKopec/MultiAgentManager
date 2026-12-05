// Shows a unified diff: a list of changed files, then each file's hunks with
// added and removed lines marked. Built from text nodes, never markup.

import { parseDiffFiles } from "../../../editors/vscode/src/model";
import { h } from "./ui";

export interface FileDiff {
  path: string;
  header: string[];
  lines: string[];
  added: number;
  removed: number;
  binary: boolean;
}

/** Splits a unified diff into files. */
export function splitDiff(diff: string): FileDiff[] {
  const out: FileDiff[] = [];
  let cur: FileDiff | undefined;
  let inHunk = false;
  for (const line of diff.split("\n")) {
    if (line.startsWith("diff --git ")) {
      const m = / b\/(.*)$/.exec(line);
      cur = { path: m?.[1] ?? line.slice(11), header: [line], lines: [], added: 0, removed: 0, binary: false };
      out.push(cur);
      inHunk = false;
      continue;
    }
    if (!cur) {
      continue;
    }
    if (line.startsWith("@@")) {
      inHunk = true;
      cur.lines.push(line);
      continue;
    }
    if (!inHunk) {
      cur.header.push(line);
      if (line.startsWith("Binary files ")) {
        cur.binary = true;
      }
      const plus = /^\+\+\+ b\/(.*)$/.exec(line);
      if (plus) {
        cur.path = plus[1];
      }
      continue;
    }
    cur.lines.push(line);
    if (line.startsWith("+")) {
      cur.added++;
    } else if (line.startsWith("-")) {
      cur.removed++;
    }
  }
  return out;
}

/** Renders the diff; open(path) is called to open a file. */
export function renderDiff(diff: string, open: (path: string) => void): HTMLElement {
  const files = splitDiff(diff);
  if (files.length === 0) {
    return h("p", { class: "muted" }, "No changes.");
  }
  const status = new Map(parseDiffFiles(diff).map((f) => [f.path, f.status]));
  const anchor = (i: number) => `file-${i}`;
  const list = h(
    "ul",
    { class: "diff-files" },
    files.map((f, i) =>
      h(
        "li",
        {},
        h("a", { href: `#${anchor(i)}` }, f.path),
        h("span", { class: "muted small" }, ` ${status.get(f.path) ?? "modified"}`),
        h("span", { class: "add" }, ` +${f.added}`),
        h("span", { class: "del" }, ` −${f.removed}`),
      ),
    ),
  );
  const blocks = files.map((f, i) =>
    h(
      "section",
      { class: "diff-file", id: anchor(i) },
      h(
        "div",
        { class: "diff-head" },
        h("span", { class: "mono" }, f.path),
        h("span", { class: "grow" }),
        h("span", { class: "add" }, `+${f.added}`),
        h("span", { class: "del" }, `−${f.removed}`),
        status.get(f.path) !== "deleted" ? h("button", { class: "btn ghost small", onclick: () => open(f.path) }, "Open") : null,
      ),
      f.binary
        ? h("p", { class: "muted small pad" }, "Binary file")
        : h(
            "pre",
            { class: "diff-body" },
            f.lines.map((l) => h("span", { class: l.startsWith("@@") ? "hunk" : l.startsWith("+") ? "add" : l.startsWith("-") ? "del" : l.startsWith("\\") ? "muted" : "" }, l + "\n")),
          ),
    ),
  );
  return h("div", { class: "diff" }, list, blocks);
}
