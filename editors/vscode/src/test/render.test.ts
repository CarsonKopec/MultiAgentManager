import assert from "node:assert/strict";
import { test } from "node:test";
import { AgentEvent, Snapshot, Task, groupByStage, parseDiffFiles, shortRev, stageState, taskTitle } from "../model";
import { pipeline, renderTimeline } from "../render";

function task(seq: number, kind: Task["kind"], state: Task["state"], extra: Partial<Task> = {}): Task {
  return {
    id: `t${seq}`,
    run_id: "r-1",
    seq,
    kind,
    title: `Task ${seq}`,
    description: "",
    state,
    revision: 1,
    plan_version: 1,
    attempts: 0,
    created_at: "2026-12-01T10:00:00Z",
    updated_at: "2026-12-01T10:00:00Z",
    ...extra,
  };
}

function snap(tasks: Task[]): Snapshot {
  return {
    run: {
      id: "r-1",
      status: "running",
      goal: "Add a greeting",
      repo_path: "/repo",
      base_commit: "0123456789abcdef",
      branch: "crew/r-1",
      worktree_path: "/wt",
      data_policy: "default",
      total_turns: 3,
      created_at: "2026-12-01T10:00:00Z",
      cost_usd: 0,
      cost_known: false,
      input_tokens: 0,
      output_tokens: 0,
    },
    agents: [{ id: "a1", name: "developer", role: "developer", backend: "mock", location: "local", permissions: "develop", state: "running", turn_count: 1, cost_usd: 0, cost_known: false, tokens: 0 }],
    tasks,
    questions: [],
    approvals: [],
    plans: [],
    checks: [],
    reviews: [],
    last_seq: 10,
    data_policy: "default",
    execution_mode: "local",
    now: "2026-12-01T10:05:00Z",
  };
}

test("tasks group by stage in pipeline order", () => {
  const ts = [task(3, "review", "queued"), task(1, "plan", "completed"), task(2, "implement", "running", { revision: 2 }), task(4, "general", "queued")];
  const g = groupByStage(ts);
  assert.deepEqual([...g.keys()], ["Plan", "Build", "Review", "Other"]);
  assert.equal(stageState(g.get("Plan")!), "done");
  assert.equal(stageState(g.get("Build")!), "active");
  assert.equal(pipeline(snap(ts)), "Plan ✓ done › Build ● active rev 2 › Review ○ queued › Other ○ queued › Result running");
});

test("task titles drop a kind prefix", () => {
  assert.equal(taskTitle(task(1, "implement", "queued", { title: "Implement: add a greeting" })), "add a greeting");
  assert.equal(taskTitle(task(1, "implement", "queued", { title: "Add a greeting" })), "Add a greeting");
});

test("diff files and their status", () => {
  const diff = [
    " a.go | 2 +-",
    "diff --git a/a.go b/a.go",
    "index 1..2 100644",
    "diff --git a/new file.txt b/new file.txt",
    "new file mode 100644",
    "diff --git a/old.txt b/old.txt",
    "deleted file mode 100644",
    "diff --git a/x.md b/y.md",
    "similarity index 90%",
    "rename from x.md",
    "rename to y.md",
  ].join("\n");
  assert.deepEqual(parseDiffFiles(diff), [
    { oldPath: "a.go", path: "a.go", status: "modified" },
    { oldPath: "new file.txt", path: "new file.txt", status: "added" },
    { oldPath: "old.txt", path: "old.txt", status: "deleted" },
    { oldPath: "x.md", path: "y.md", status: "renamed" },
  ]);
  assert.equal(shortRev("0123456789abcdef+wip-3"), "0123456789+wip-3");
});

test("consecutive tool calls collapse into one line", () => {
  const t = task(2, "implement", "running", { owner_agent_id: "a1" });
  const ev = (seq: number, type: string, actor: string, payload: unknown, summary = ""): AgentEvent => ({ seq, type, actor, payload, summary, task_id: "t2", created_at: "2026-12-01T10:00:00Z" });
  const md = renderTimeline(snap([t]), t, [
    ev(1, "turn.text", "developer", { text: "Reading the code." }),
    ev(2, "turn.tool", "developer", { name: "read_file", call_id: "c1", status: "started", input: '{"path":"a.go"}' }),
    ev(3, "turn.tool", "developer", { name: "read_file", call_id: "c1", status: "completed", output: "package a" }),
    ev(4, "usage.updated", "developer", {}),
    ev(5, "turn.tool", "developer", { name: "read_file", call_id: "c2", status: "completed" }),
    ev(6, "turn.tool", "developer", { name: "run_check", call_id: "c3", status: "failed" }),
    ev(7, "message.created", "developer", { sender: "developer", recipient: "reviewer", body: "Ready." }),
  ]);
  const lines = md.split("\n").filter((l) => l.includes("tool call"));
  assert.equal(lines.length, 1, md);
  assert.match(lines[0], /developer made 3 tool calls: `read_file` ×2, `run_check` \(1 failed\)/);
  assert.match(md, /Reading the code\./);
  assert.match(md, /\*\*developer → reviewer\*\*/);
  assert.match(md, /package a/);
});
