import { test } from "node:test";
import assert from "node:assert/strict";

import { escapeHtml, renderMarkdown, safeHref } from "../src/markdown";
import { baseName, joinPath, parseLocation, pathKey } from "../src/paths";
import { splitDiff } from "../src/diff";
import { byAttention, runState } from "../src/status";
import { newPending, pendingKey } from "../src/notify";

test("markdown shows raw HTML from agents as text", () => {
  const out = renderMarkdown('Hi <script>alert(1)</script>\n\n<img src=x onerror="alert(1)">\n\n<iframe src="https://e.com"></iframe>');
  assert.ok(!/<script|<img|<iframe/i.test(out), out);
  assert.match(out, /&lt;script&gt;/);
  assert.equal(escapeHtml(`<a href="x">&'`), "&lt;a href=&quot;x&quot;&gt;&amp;&#39;");
});

test("markdown keeps only web and anchor links, and loads no images", () => {
  const out = renderMarkdown("[ok](https://github.com/o/r) [bad](javascript:alert(1)) [file](file:///etc/passwd) [up](#top) ![pic](https://e.com/x.png)");
  assert.match(out, /<a href="https:\/\/github.com\/o\/r"/);
  assert.match(out, /<a href="#top"/);
  assert.ok(!/href="javascript|href="file/i.test(out), out);
  assert.ok(!/<img/i.test(out), out);
  assert.match(out, /\[image: pic\]/);
  assert.ok(safeHref("http://localhost:8080/job/1"));
  assert.ok(!safeHref("vscode://file/x"));
  assert.ok(!safeHref("#a b"));
});

test("markdown folds tool calls the way conversations write them", () => {
  const out = renderMarkdown("<details><summary>▸ reviewer made 2 tool calls: `shell` ×2 \\<b\\></summary>\n\n- one\n- two\n\n</details>\n\nafter");
  assert.match(out, /<details><summary>▸ reviewer made 2 tool calls: <code>shell<\/code> ×2 &lt;b&gt;<\/summary>/);
  assert.match(out, /<li>one<\/li>/);
  assert.match(out, /<\/details>/);
  // Attributes or other tags in the opener are not let through.
  const bad = renderMarkdown('<details open ontoggle="alert(1)"><summary>x</summary>\n\n</details>');
  assert.ok(!/<details open/.test(bad), bad);
  const nested = renderMarkdown("<details><summary><img src=x onerror=alert(1)></summary>\n");
  assert.ok(!/<img/.test(nested), nested);
});

test("paths compare and join the way the host writes them", () => {
  assert.equal(pathKey("C:\\Users\\Me\\Repo\\", true), "c:/users/me/repo");
  assert.equal(pathKey("/home/me/Repo/", false), "/home/me/Repo");
  assert.equal(baseName("C:\\Users\\me\\repo\\"), "repo");
  assert.equal(baseName("/srv/app"), "app");
  assert.equal(joinPath("C:\\r\\wt", "src/a.go"), "C:\\r\\wt\\src\\a.go");
  assert.equal(joinPath("/r/wt/", "src/a.go"), "/r/wt/src/a.go");
});

test("finding locations stay inside the repository", () => {
  assert.deepEqual(parseLocation("src/main.go:42"), { rel: "src/main.go", line: 42 });
  assert.deepEqual(parseLocation("docs\\a.md"), { rel: "docs/a.md", line: 1 });
  for (const bad of ["/etc/passwd", "C:\\Windows\\system32\\x.dll", "../secrets", "a/../../b", ""]) {
    assert.throws(() => parseLocation(bad), /not a file/, bad);
  }
});

test("diffs split into files with counts", () => {
  const diff = [
    "diff --git a/a.go b/a.go",
    "index 1..2 100644",
    "--- a/a.go",
    "+++ b/a.go",
    "@@ -1,2 +1,2 @@",
    " package a",
    "-var x = 1",
    "+var x = 2",
    "+var y = 3",
    "diff --git a/logo.png b/logo.png",
    "Binary files a/logo.png and b/logo.png differ",
  ].join("\n");
  const files = splitDiff(diff);
  assert.equal(files.length, 2);
  assert.equal(files[0]?.path, "a.go");
  assert.equal(files[0]?.added, 2);
  assert.equal(files[0]?.removed, 1);
  assert.equal(files[1]?.binary, true);
});

function summary(status: string, extra: Record<string, unknown> = {}, created = "2026-12-01T00:00:00Z"): any {
  return { run: { id: "r", status, created_at: created }, runner: "stopped", ...extra };
}

test("run states put the human's decisions and dead runners first", () => {
  assert.equal(runState(summary("running", { runner: "running" })).label, "running");
  assert.equal(runState(summary("running", { interrupted: true })).label, "interrupted");
  assert.equal(runState(summary("waiting_for_approval", { pending_approvals: 1, runner: "running" })).label, "needs you");
  assert.equal(runState(summary("completed", { pending_approvals: 1 })).label, "completed");
  const list = [summary("completed", {}, "2026-12-04"), summary("running", { runner: "running" }), summary("running", { interrupted: true }), summary("planning", { open_human_questions: 1 })];
  assert.deepEqual(list.sort(byAttention).map((r) => runState(r).label), ["needs you", "interrupted", "running", "completed"]);
});

test("notifications only announce decisions not seen before", () => {
  const items = [
    { run: "r-1", approval: { id: "a1" } as any },
    { run: "r-1", question: { id: "q1" } as any },
  ];
  const seen = new Set([pendingKey(items[0]!)]);
  assert.deepEqual(newPending(items, seen).map(pendingKey), ["r-1:q:q1"]);
});
