// Drives `crew api` through CrewClient with a scripted (mock) team: start a
// run with an @file reference, watch it, approve the plan, answer the
// developer's question, follow it to completion, then read it back without a
// runner.
//
// Needs a crew binary: CREW_BIN=/path/to/crew npm test
// CREW_KEEP=1 keeps the run (and its runner) for inspection.

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { test } from "node:test";
import { CrewClient } from "../api";
import { AGENT_KINDS, BUILDER_PRESETS, serverChanges, serverTemplate } from "../model";
import { AgentEvent, Approval, parseDiffFiles } from "../model";
import { renderPlan, renderRun, renderTimeline } from "../render";

const bin = process.env.CREW_BIN;

function git(dir: string, ...args: string[]): void {
  execFileSync("git", ["-C", dir, ...args], { stdio: "ignore" });
}

test("crew api: start, watch, approve, reply, complete, read back", { skip: !bin && "set CREW_BIN to a crew binary", timeout: 180_000 }, async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "crew-vscode-"));
  const home = path.join(tmp, "home");
  const repo = path.join(tmp, "repo");
  fs.mkdirSync(repo);
  git(repo, "init", "-q", "-b", "main");
  git(repo, "config", "user.email", "test@example.com");
  git(repo, "config", "user.name", "test");
  fs.writeFileSync(path.join(repo, "README.md"), "# sample\n");
  fs.writeFileSync(path.join(repo, "spec.md"), "# Spec\n\nSay hello.\n");
  git(repo, "add", ".");
  git(repo, "commit", "-q", "-m", "initial");
  execFileSync(bin!, ["init", "--preset", "mock", "--file", path.join(repo, "team.yaml")], { cwd: repo, env: { ...process.env, CREW_HOME: home }, stdio: "ignore" });

  const client = new CrewClient({ path: bin!, home, cwd: repo });
  const events: AgentEvent[] = [];
  let lost = false;
  client.on("event", (_run: string, e: AgentEvent) => events.push(e));
  client.on("lost", () => (lost = true));
  let run = "";
  try {
    const v = await client.version();
    assert.equal(v.api, 1);

    const started = await client.start(repo, "Add a greeting as described in @spec.md");
    assert.match(started.run_id, /^r-/);
    assert.deepEqual(started.documents, ["spec.md"]);
    run = started.run_id;

    const runs = await client.runs(repo);
    assert.ok(runs.some((r) => r.run.id === run), "the run is listed for its repository");
    assert.equal((await client.runs(os.tmpdir())).some((r) => r.run.id === run), false, "and not for another directory");

    const w = await client.watch(run);
    assert.equal(w.live, true);

    // The plan approval may already be pending, or arrive as an event.
    const pendingPlan = async (): Promise<Approval> => {
      for (let i = 0; i < 300; i++) {
        const s = await client.snapshot(run);
        const a = (s.approvals ?? []).find((x) => x.status === "pending" && x.kind === "plan");
        if (a) {
          return a;
        }
        await new Promise((r) => setTimeout(r, 200));
      }
      throw new Error("no plan approval was requested");
    };
    const plan = await pendingPlan();
    const s1 = await client.snapshot(run);
    assert.match(renderPlan(s1), /^# Plan v1/);

    await client.decide(run, plan.id, true);

    // Answer the agents' questions until the run ends.
    let replies = 0;
    for (let i = 0; i < 240 && !lost; i++) {
      await new Promise((r) => setTimeout(r, 500));
      if (lost) {
        break;
      }
      const s = await client.snapshot(run).catch(() => undefined);
      for (const q of (s?.questions ?? []).filter((x) => x.status === "open" && x.addressee === "human")) {
        await client.reply(run, q.id, "Use a plain greeting.");
        replies++;
      }
    }
    assert.ok(replies > 0, "the scripted developer asks the human a question");
    if (!lost) {
      const s = await client.snapshot(run);
      const evs = await client.events(run, Math.max(0, s.last_seq - 25));
      const lines = [
        `the run did not end: ${s.run.status} ${s.run.status_reason ?? ""}`,
        ...(s.tasks ?? []).map((t) => `  #${t.seq} ${t.kind} ${t.state} ${t.state_reason ?? ""}`),
        ...(s.agents ?? []).map((a) => `  ${a.name} ${a.state} ${a.state_reason ?? ""}`),
        ...evs.map((e) => `  ${e.seq} ${e.type} ${e.actor ?? ""}: ${e.summary ?? ""}${e.payload?.status === "error" ? ` => ${e.payload.output}` : ""}`),
      ];
      assert.fail(lines.join("\n"));
    }
    assert.ok(events.some((e) => e.type === "approval.decided"), "events stream while watching");
    assert.ok(events.some((e) => e.type === "turn.tool" || e.type === "turn.text"), "agent activity streams");

    // Reads work without a runner.
    const done = await client.snapshot(run);
    assert.equal(done.run.status, "completed", done.run.status_reason);
    assert.match(renderRun(done), /Result completed/);
    const impl = (done.tasks ?? []).find((t) => t.kind === "implement");
    assert.ok(impl, "an implement task exists");
    const diff = await client.diff(run, impl.id);
    assert.ok(parseDiffFiles(diff.diff).length > 0, `the candidate changes files:\n${diff.diff}`);
    const timeline = await client.timeline(run, impl.id);
    assert.ok(timeline.length > 0);
    assert.ok(renderTimeline(done, impl, timeline).includes(`#${impl.seq}`));
    // The scripted developer submits code, not a report; artifacts still list
    // whatever was recorded (check output) and each one reads back.
    const arts = await client.artifacts(run);
    assert.ok(Array.isArray(arts));
    if (arts.length > 0) {
      const a = await client.artifact(run, arts[0].id);
      assert.equal(typeof a.text, "string");
      assert.equal(a.size, arts[0].size);
    }

    // Writes need a runner, and a finished run gets none.
    await assert.rejects(client.createTask(run, "more work"), /completed/);
    await assert.rejects(client.request("tools/call", { run }), /not available/);
  } finally {
    // A failed run must not leave its runner behind.
    if (run && !lost && !process.env.CREW_KEEP) {
      await client.control(run, "cancel").catch(() => undefined);
      for (let i = 0; i < 40 && !lost; i++) {
        await new Promise((r) => setTimeout(r, 250));
      }
    }
    client.dispose();
    await new Promise((r) => setTimeout(r, 1000));
    if (process.env.CREW_KEEP) {
      console.log(`kept ${tmp}`);
    } else {
      try {
        fs.rmSync(tmp, { recursive: true, force: true, maxRetries: 10, retryDelay: 300 });
      } catch (err) {
        // Windows can hold the directory while exiting processes release it.
        console.log(`left ${tmp}: ${(err as Error).message}`);
      }
    }
  }
});

test("crew api: read and edit the team file", { skip: !bin && "set CREW_BIN to a crew binary", timeout: 60_000 }, async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "crew-vscode-team-"));
  const repo = path.join(tmp, "repo");
  fs.mkdirSync(repo);
  git(repo, "init", "-q", "-b", "main");
  const file = path.join(repo, "team.yaml");
  const text = [
    "# The team for this repository.",
    "schema_version: 1",
    "",
    "agents:",
    "  planner:",
    "    backend: mock",
    "  developer:",
    "    backend: mock",
    "  reviewer:",
    "    backend: mock",
    "",
    "limits:",
    "  max_review_revisions: 3 # keep it short",
    "",
  ].join("\r\n");
  fs.writeFileSync(file, text);
  const client = new CrewClient({ path: bin!, home: path.join(tmp, "home"), cwd: repo });
  try {
    const info = await client.team(repo);
    assert.equal(info.exists, true);
    assert.equal(info.valid, true, (info.problems ?? []).join("; "));
    assert.equal(path.resolve(info.path), path.resolve(file));
    assert.equal(info.team?.limits.max_review_revisions, 3);
    assert.match(info.team?.sources?.["limits.max_review_revisions"] ?? "", /^file:/);
    assert.equal(info.team?.sources?.["limits.max_total_turns"], "default");
    assert.deepEqual(info.team?.agent_order, ["planner", "developer", "reviewer"]);
    assert.ok(info.choices.backends.includes("coderabbit"));

    const saved = await client.setTeam(
      repo,
      [
        { path: ["limits", "max_review_revisions"], value: 5 },
        { path: ["workflow", "ci", "on_failure"], value: "auto" },
        { path: ["workflow", "checks"], value: ["npm test"] },
      ],
      info.hash,
    );
    assert.equal(saved.team?.limits.max_review_revisions, 5);
    assert.equal((saved.team?.workflow.ci as Record<string, unknown>).on_failure, "auto");
    const after = fs.readFileSync(file, "utf8");
    assert.match(after, /^# The team for this repository\.\r\n/, "comments stay");
    assert.match(after, /max_review_revisions: 5 # keep it short\r\n/, "values change in place");
    assert.match(after, /workflow:\r\n {2}ci:\r\n {4}on_failure: auto\r\n {2}checks: \[npm test\]\r\n/);
    assert.equal(after.split("\n").length, after.split("\r\n").length, "line endings stay CRLF");

    // A stale hash, an invalid value and a removal.
    await assert.rejects(client.setTeam(repo, [{ path: ["limits", "max_total_turns"], value: 9 }], info.hash), /changed on disk/);
    await assert.rejects(client.setTeam(repo, [{ path: ["workflow", "review_quorum"], value: "most" }], saved.hash), /review_quorum/);
    assert.equal(fs.readFileSync(file, "utf8"), after, "a refused change writes nothing");
    const reset = await client.setTeam(repo, [{ path: ["limits", "max_review_revisions"], value: null }], saved.hash);
    assert.equal(reset.team?.sources?.["limits.max_review_revisions"], "default");
    assert.doesNotMatch(fs.readFileSync(file, "utf8"), /max_review_revisions/);

    // MCP servers from the templates, written as blocks.
    const servers = await client.setTeam(
      repo,
      [...serverChanges("jenkins", serverTemplate("jenkins", "https://ci.example.org/mcp-server/mcp")), ...serverChanges("github", serverTemplate("github-hosted"))],
      reset.hash,
    );
    assert.equal(servers.valid, true, (servers.problems ?? []).join("; "));
    assert.equal(servers.team?.mcp_servers?.jenkins?.basic_auth?.password, "${JENKINS_API_TOKEN}");
    assert.equal(servers.team?.mcp_servers?.github?.headers?.Authorization, "Bearer ${GITHUB_PERSONAL_ACCESS_TOKEN}");
    const withServers = fs.readFileSync(file, "utf8");
    assert.match(withServers, /mcp_servers:\r\n {2}jenkins:\r\n {4}url: https:\/\/ci\.example\.org\/mcp-server\/mcp\r\n {4}basic_auth:\r\n {6}password: \$\{JENKINS_API_TOKEN\}\r\n {6}user: \$\{JENKINS_USER\}\r\n/);
    await assert.rejects(
      client.setTeam(repo, [{ path: ["mcp_servers", "jenkins", "basic_auth", "password"], value: "hunter2" }], servers.hash),
      /password/,
      "a literal password is refused",
    );
    const env = await client.setTeam(repo, [{ path: ["mcp_servers", "jenkins"], value: null }, { path: ["mcp_servers", "github", "headers"], value: null }], servers.hash);
    assert.equal(env.team?.mcp_servers?.jenkins, undefined);
    assert.doesNotMatch(fs.readFileSync(file, "utf8"), /jenkins|headers/);

    const none = await client.team(tmp);
    assert.equal(none.exists, false);
    assert.equal(path.basename(none.path), "team.yaml");
  } finally {
    client.dispose();
    await new Promise((r) => setTimeout(r, 500));
    fs.rmSync(tmp, { recursive: true, force: true, maxRetries: 10, retryDelay: 300 });
  }
});

test("crew api: build a team from a preset", { skip: !bin && "set CREW_BIN to a crew binary", timeout: 60_000 }, async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "crew-vscode-builder-"));
  const home = path.join(tmp, "home");
  const repo = path.join(tmp, "repo");
  fs.mkdirSync(repo);
  git(repo, "init", "-q", "-b", "main");
  const client = new CrewClient({ path: bin!, home, cwd: repo });
  try {
    const info = await client.teamBuilder(repo, { cached: true });
    assert.equal(info.exists, false);
    assert.equal(path.basename(info.path), "team.yaml");
    // The pickers' words are crew's.
    assert.deepEqual(
      info.presets.map((p) => ({ id: p.id, title: p.title, about: p.about })),
      BUILDER_PRESETS,
    );
    assert.deepEqual(
      info.kinds.map((k) => k.id),
      AGENT_KINDS.map((k) => k.value),
    );
    const balanced = info.presets.find((p) => p.id === "balanced")!;
    assert.equal(balanced.defaults["claude-code"]?.worker, "sonnet");
    assert.equal(info.presets.find((p) => p.id === "local-only")!.backends?.join(), "ollama");

    const team = await client.buildTeam(repo, {
      preset: "balanced",
      exact: true,
      agents: [
        { kind: "supervisor", backend: "claude-code", model: "opus" },
        { kind: "worker", backend: "claude-code", model: "sonnet" },
        { kind: "worker", backend: "claude-code", model: "" },
        { kind: "reviewer", backend: "claude-code", model: "opus" },
      ],
    });
    assert.equal(team.valid, true, (team.problems ?? []).join("; "));
    assert.deepEqual(team.team?.agent_order, ["supervisor", "worker-1", "worker-2", "reviewer"]);
    assert.equal(team.team?.agents["worker-2"].model ?? "", "");
    await assert.rejects(client.buildTeam(repo, { preset: "balanced", agents: [] }), /already exists/);
    assert.equal((await client.teamBuilder(repo, { cached: true })).exists, true);
    const again = await client.buildTeam(repo, { preset: "lowest-tokens", agents: [] }, true);
    assert.equal(again.team?.agents.worker.model, "haiku");
  } finally {
    client.dispose();
    await new Promise((r) => setTimeout(r, 300));
    fs.rmSync(tmp, { recursive: true, force: true, maxRetries: 10, retryDelay: 300 });
  }
});
