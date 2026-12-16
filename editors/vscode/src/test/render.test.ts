import assert from "node:assert/strict";
import { test } from "node:test";
import { COMPOSER, agentKindLabel, builderPage, agentSummary, applyCard, chatText, ciCard, composerData, envSection, esc, globalToolsPage, modelCatalogHtml, modelSpec, runPage, teamPage, tokenCount } from "../html";
import { AGENT_KINDS, AgentEvent, BuilderInfo, countsText, Message, SERVER_KINDS, Snapshot, Task, TeamInfo, agentChanges, agentKind, isSession, requestTasks, sessionBusy, sessionLead, sessionRequests, teamSupervisors, agentNameProblem, ciCounts, ciMark, currentStage, groupByStage, newAgentName, parseDiffFiles, shortRev, stageState, taskTitle } from "../model";
import { pipeline, renderRun, renderTimeline } from "../render";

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
  const ts = [task(3, "review", "queued"), task(1, "plan", "completed"), task(2, "implement", "running", { revision: 2 }), task(5, "check", "queued"), task(4, "general", "queued")];
  const g = groupByStage(ts);
  assert.deepEqual([...g.keys()], ["Plan", "Build", "Review", "Check", "Other"]);
  assert.equal(stageState(g.get("Plan")!), "done");
  assert.equal(stageState(g.get("Build")!), "active");
  assert.equal(pipeline(snap(ts)), "Plan ✓ done › Build ● active rev 2 › Review ○ queued › Check ○ queued › Other ○ queued › Result running");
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

function ciSnap(): Snapshot {
  const s = snap([task(1, "plan", "completed"), task(2, "implement", "completed", { revision: 2 }), task(3, "review", "completed")]);
  s.run.goal = 'Fix <img src=x onerror="alert(1)"> handling';
  s.run.pr_url = "https://github.com/example/repo/pull/7";
  s.limits = { max_total_turns: 60, max_run_minutes: 90 };
  s.approvals = [{ id: "ap1", kind: "ci_fix", action: "Send the CI failure on PR #7 (CI / test) to developer for a fix", target: "", requester: "ci", status: "pending", created_at: "2026-12-01T10:04:00Z" }];
  s.ci = {
    pr_url: "https://github.com/example/repo/pull/7",
    pr: 7,
    commit: "9f8e7d6c5b4a",
    attempt: 2,
    state: "failed",
    summary: "1 of 3 checks failed",
    checks: [
      { name: "build", workflow: "CI", status: "passed", conclusion: "SUCCESS", required: true },
      { name: "test", workflow: "CI", status: "failed", conclusion: "FAILURE", link: "https://github.com/example/repo/actions/runs/2", required: true },
      { name: "docs", status: "skipped", required: false },
    ],
    coderabbit: "reviewed",
    comments: [{ severity: "major", file: "a.go", line: 3, text: "Check the error." }],
    log_artifact: "art1",
    started_at: "2026-12-01T10:01:00Z",
    updated_at: "2026-12-01T10:04:00Z",
  };
  return s;
}

test("CI shows in the pipeline and the overview", () => {
  const s = ciSnap();
  assert.deepEqual(ciCounts(s.ci!), { passed: 1, failed: 1, pending: 0, total: 2 });
  assert.equal(ciMark(s.ci!).word, "failed");
  assert.equal(pipeline(s), "Plan ✓ done › Build ✓ done rev 2 › Review ✓ done › CI ✗ failed try 2 › Result running");
  s.ci!.state = "running";
  s.ci!.checks![1].status = "running";
  assert.equal(ciMark(s.ci!).word, "1/2");
  assert.match(renderRun(ciSnap()), /## CI — PR \\#7 · try 2[\s\S]*\| ✗ \| \[CI \/ test\]\(https:\/\/github.com\/example\/repo\/actions\/runs\/2\) \| failed \|/);
  assert.equal(currentStage(s), "CI");
});

test("the run dashboard escapes text and offers the decisions", () => {
  const html = runPage(ciSnap(), { live: true, now: Date.parse("2026-12-01T10:05:00Z") });
  assert.ok(!html.includes("<img"), "the goal is escaped");
  assert.ok(html.includes("Fix &lt;img src=x onerror=&quot;alert(1)&quot;&gt; handling"));
  assert.match(html, /data-cmd="approve" data-arg="ap1">Send to a worker</);
  assert.match(html, /data-cmd="reject" data-arg="ap1">Leave it</);
  assert.match(html, /data-cmd="openUrl" data-arg="https:\/\/github.com\/example\/repo\/actions\/runs\/2"/);
  assert.match(html, /data-cmd="openFile" data-arg="a.go:3"/);
  assert.match(html, /data-cmd="ciLog"/);
  assert.match(html, /<span class="meter-label">Turns<\/span><span class="meter-value">3 <span class="muted">\/ 60/);
  assert.match(html, /class="live"/);
  assert.equal(ciCard(snap([])), "", "no CI card before publishing");

  const stuck = runPage(snap([task(1, "plan", "running")]), { live: false, interrupted: true });
  assert.match(stuck, />interrupted</);
  assert.match(stuck, /data-cmd="resume"/);
  assert.match(stuck, /data-cmd="cancel"/);
  assert.ok(!stuck.includes('data-cmd="pause"'), "an interrupted run offers resume, not pause");
});

function teamInfo(): TeamInfo {
  return {
    path: "/repo/team.yaml",
    exists: true,
    hash: "h1",
    valid: true,
    choices: {
      backends: ["claude-code", "codex", "coderabbit", "mock"],
      roles: ["planner", "developer", "reviewer"],
      data_policy: ["mixed", "local_only"],
      review_quorum: ["all", "majority", "any"],
      on_failure: ["ask", "auto", "off"],
      coderabbit: ["off", "wait", "request"],
      gate: ["critical", "major", "minor", "trivial", "info"],
      mode: ["container", "local"],
      network: ["none", "bridge"],
      effort: { "claude-code": ["low", "high"], codex: ["low", "high", "ultra"] },
    },
    team: {
      schema_version: 1,
      data_policy: "mixed",
      agents: {
        planner: { role: "planner", backend: "claude-code", model: "opus", effort: "high" },
        reviewer: { role: "reviewer", backend: "coderabbit", options: { gate: "minor" } },
      },
      workflow: { approve_plan: true, checks: ["go test ./..."], ci: { watch: true, on_failure: "ask", max_fix_attempts: 2 } },
      execution: { mode: "local" },
      limits: { max_review_revisions: 3, max_total_turns: 60 },
      inference: {},
      publish: { remote: "origin" },
      agent_order: ["planner", "reviewer"],
      sources: {
        "agents.planner.backend": "file:/repo/team.yaml",
        "agents.planner.model": "file:/repo/team.yaml",
        "agents.planner.effort": "file:/repo/team.yaml",
        "agents.reviewer.backend": "file:/repo/team.yaml",
        "agents.reviewer.options.gate": "file:/repo/team.yaml",
        "limits.max_review_revisions": "file:/repo/team.yaml",
        "limits.max_total_turns": "default",
        "execution.mode": "env:CREW_EXECUTION_MODE",
      },
    },
  };
}

test("the team settings page shows values, sources and backend-specific fields", () => {
  const html = teamPage(teamInfo());
  const field = (key: string) => {
    const i = html.indexOf(`data-path="${esc(JSON.stringify(key.split(".")))}"`);
    assert.ok(i >= 0, `no field ${key}`);
    return html.slice(html.lastIndexOf("<div", i), html.indexOf('<p class="error-text">', i));
  };
  assert.match(field("limits.max_review_revisions"), /value="3"/);
  assert.match(field("limits.max_review_revisions"), /data-reset/, "values set in the file can be reset");
  assert.doesNotMatch(field("limits.max_total_turns"), /data-reset/, "defaults cannot");
  assert.match(field("limits.max_total_turns"), />default</);
  assert.doesNotMatch(field("agents.planner.backend"), /data-reset/, "the backend is required");
  assert.doesNotMatch(field("agents.planner.backend"), /value="coderabbit"/, "only reviewers get CodeRabbit");
  assert.match(field("agents.reviewer.backend"), /value="coderabbit" selected/);
  assert.match(field("agents.reviewer.model"), /class="field hidden"/, "CodeRabbit takes no model");
  assert.match(field("agents.reviewer.options.gate"), /value="minor" selected/);
  assert.match(field("agents.planner.options.gate"), /class="field hidden"/);
  assert.match(field("agents.planner.effort"), /value="high" selected/);
  assert.match(field("execution.mode"), /CREW_EXECUTION_MODE/);
  assert.match(field("workflow.checks"), />go test \.\/\.\.\.<\/textarea>/);
  assert.match(field("workflow.approve_plan"), / checked/);
  assert.ok(field("workflow.checks").includes(`data-orig="${esc(JSON.stringify(["go test ./..."]))}"`));

  const missing = teamPage({ ...teamInfo(), exists: false, valid: false, team: null });
  assert.match(missing, /data-cmd="init"/);
  const broken = teamPage({ ...teamInfo(), valid: false, problems: ["agents.x.backend: unknown <backend>"] });
  assert.match(broken, /Problems in the team file[\s\S]*unknown &lt;backend&gt;/);
});

test("the Tools section edits MCP servers by kind", () => {
  const info = teamInfo();
  const team = info.team!;
  team.mcp_servers = {
    jenkins: { url: "https://ci.example.org/mcp-server/mcp", basic_auth: { user: "${JENKINS_USER}", password: "${JENKINS_API_TOKEN}" }, allow: ["get*", "search*"] },
    github: { command: "github-mcp-server", args: ["stdio"], env: { GITHUB_PERSONAL_ACCESS_TOKEN: "${GITHUB_PERSONAL_ACCESS_TOKEN}", A: "1" } },
  };
  team.sources = {
    ...team.sources,
    "mcp_servers.jenkins.url": "file:/repo/team.yaml",
    "mcp_servers.jenkins.basic_auth.user": "file:/repo/team.yaml",
    "mcp_servers.github.env.A": "file:/repo/team.yaml",
  };
  const html = teamPage(info);
  const at = (key: string[]) => html.indexOf(`data-path="${esc(JSON.stringify(key))}"`);
  const field = (...key: string[]) => {
    const i = at(key);
    assert.ok(i >= 0, `no field ${key.join(".")}`);
    return html.slice(html.lastIndexOf("<div", i), html.indexOf('<p class="error-text">', i));
  };
  assert.match(html, /data-jump="tools"/);
  assert.match(html, /<section class="card settings" id="tools"><div class="section-head"><h2>Tools \(MCP servers\) <span class="count">2<\/span>/);
  // One Add server button; the host asks which kind.
  assert.equal(html.match(/data-cmd="addServer"/g)?.length, 1, "one Add server button");
  assert.match(html, /data-cmd="addServer"[^>]*>Add server…</);
  assert.doesNotMatch(html, /data-cmd="addServer" data-arg=/);
  assert.match(html, /data-jump="tools">Tools<span class="nav-count">2<\/span>/);
  assert.ok(html.indexOf('data-server="github"') < html.indexOf('data-server="jenkins"'), "servers in name order");
  assert.match(html, /data-cmd="listTools" data-arg="jenkins"/);
  assert.match(html, /data-server="jenkins"[^>]*>[\s\S]*?data-remove[ >]/);

  // An HTTP server gets URL, basic auth and headers; a command server gets command, args and env.
  assert.match(field("mcp_servers", "jenkins", "url"), /value="https:\/\/ci\.example\.org\/mcp-server\/mcp"/);
  assert.doesNotMatch(field("mcp_servers", "jenkins", "url"), /data-reset/, "the URL is required");
  assert.match(field("mcp_servers", "jenkins", "basic_auth", "password"), /data-ref/);
  assert.ok(field("mcp_servers", "jenkins", "basic_auth", "password").includes("value=\"${JENKINS_API_TOKEN}\""));
  assert.match(field("mcp_servers", "jenkins", "headers"), /data-kind="map"/);
  assert.equal(at(["mcp_servers", "jenkins", "command"]), -1);
  assert.equal(at(["mcp_servers", "github", "url"]), -1);
  assert.match(field("mcp_servers", "github", "command"), /value="github-mcp-server"/);
  assert.ok(field("mcp_servers", "github", "env").includes(">A=1\nGITHUB_PERSONAL_ACCESS_TOKEN=${GITHUB_PERSONAL_ACCESS_TOKEN}</textarea>"), "env lines in key order");
  assert.match(field("mcp_servers", "github", "env"), /data-sep="="/);
  assert.match(field("mcp_servers", "github", "env"), /data-reset/, "a map with entries from the file can be reset");
  assert.match(field("mcp_servers", "github", "env"), /class="badge set"/);
  assert.match(field("mcp_servers", "jenkins", "allow"), />get\*\nsearch\*<\/textarea>/);
  // No env from crew: every reference shows as not set, with a way to the Environment section.
  assert.match(html, /Reads <code>JENKINS_USER<\/code> <span class="set-mark tone-warn" data-env-ref="JENKINS_USER">\(not set\)<\/span>, <code>JENKINS_API_TOKEN<\/code>/);
  assert.match(html, /data-jump="env">Environment</);
  // A ${NAME} field offers to keep a pasted secret as a variable, named after its placeholder.
  assert.match(field("mcp_servers", "jenkins", "basic_auth", "password"), /data-suggest="JENKINS_API_TOKEN"/);
  assert.ok(html.includes("data-ref-fix"), "no Save it as a variable button");

  delete team.mcp_servers;
  assert.match(teamPage(info), /No servers yet/);
});

test("the composer knows who can be messaged", () => {
  const s = snap([task(1, "implement", "running", { owner_agent_id: "a2" })]);
  s.agents = [
    { id: "a1", name: "planner", role: "planner", backend: "claude-code", location: "cloud", permissions: "plan", state: "idle", turn_count: 1, cost_usd: 0, cost_known: true, tokens: 0 },
    { id: "a2", name: "dev", role: "developer", backend: "codex", location: "cloud", permissions: "develop", state: "running", current_task: "t1", turn_count: 1, cost_usd: 0, cost_known: true, tokens: 0 },
  ];
  const c = composerData(s);
  assert.equal(c.active, true);
  assert.equal(c.preferred, "dev", "an unaddressed message goes to the agent at work");
  assert.deepEqual(c.agents[1], { id: "a2", name: "dev", role: "developer", backend: "codex", state: "running", sym: "⌘" });
  assert.equal(composerData({ ...s, run: { ...s.run, status: "completed" } }).active, false, "finished runs take no messages");
  assert.equal(composerData({ ...s, agents: [] }).active, false);
  for (const id of ["composer", "msg", "suggest", "to-pick", "to-chips", "send", "toast"]) {
    assert.ok(COMPOSER.includes(`id="${id}"`), id);
  }
});

test("each limit has a No limit box, and a run's limits that are off show no limit", () => {
  const info = teamInfo();
  info.team!.limits = { max_review_revisions: 3, max_total_turns: -1, max_run_minutes: 120 };
  info.team!.sources!["limits.max_total_turns"] = "file:/repo/team.yaml";
  const html = teamPage(info);
  const field = (key: string) => {
    const i = html.indexOf(`data-path="${esc(JSON.stringify(key.split(".")))}"`);
    assert.ok(i >= 0, `no field ${key}`);
    return html.slice(html.lastIndexOf("<div", i), html.indexOf('<p class="error-text">', i));
  };
  const off = field("limits.max_total_turns");
  assert.match(off, /data-nolimit[^>]* checked/, "unlimited ticks No limit");
  assert.match(off, /type="number"[^>]* disabled/, "the number is greyed out");
  assert.doesNotMatch(off, /value="-1"/);
  assert.ok(off.includes(`data-orig="${esc(JSON.stringify("unlimited"))}"`), "untouched, it reads back as unlimited");
  const on = field("limits.max_run_minutes");
  assert.match(on, /value="120"/);
  assert.match(on, /data-nolimit/);
  assert.doesNotMatch(on, /data-nolimit[^>]* checked/);
  assert.match(field("limits.max_cost_usd"), /data-nolimit[^>]* checked/, "no cost limit unless one is set");
  assert.match(field("agents.planner.max_turn_minutes"), /data-nolimit/);
  assert.match(field("workflow.ci.max_fix_attempts"), /data-nolimit/);
  assert.doesNotMatch(field("execution.max_concurrent_turns"), /data-nolimit/, "only limits get the box");

  const s = snap([task(1, "plan", "completed")]);
  s.limits = { max_total_turns: -1, max_run_minutes: 90 };
  const page = runPage(s, { live: true });
  assert.match(page, /Turns<\/span><span class="meter-value">\d+ <span class="muted">· no limit/);
});

test("a finished run says whether its work is in the operator's folder, with Apply when it is not", () => {
  const s = snap([task(1, "plan", "completed"), task(2, "implement", "completed")]);
  s.run.status = "completed";
  assert.equal(applyCard(s), "", "no card without approved work");

  s.apply = { state: "ready", commit: "abcdef1234567890", repo: "/repo", branch: "main" };
  let card = applyCard(s);
  assert.match(card, /ready to apply/);
  assert.match(card, /data-cmd="apply"/);
  assert.match(card, /<code>main<\/code> in <code[^>]*>\/repo<\/code>/);
  assert.match(card, /<code>crew\/r-1<\/code>/, "names the run's branch");
  assert.ok(runPage(s, { live: false }).includes(card), "the run page shows it");

  s.apply = { state: "failed", commit: "abcdef1234567890", repo: "/repo", branch: "main", reason: "local_changes", message: "files in the repository that are not committed would be overwritten; commit, stash or move them, then apply", files: ["src/app.ts"] };
  card = applyCard(s);
  assert.match(card, /not in your folder yet/);
  assert.match(card, /would be overwritten/);
  assert.match(card, /<code>src\/app.ts<\/code>/);
  assert.match(card, /Try again/);

  s.apply = { state: "applied", commit: "abcdef1234567890", repo: "/repo", branch: "main", fast_forward: true, actor: "coordinator" };
  card = applyCard(s);
  assert.match(card, /Applied when the run completed/);
  assert.match(card, /fast-forward/);
  assert.doesNotMatch(card, /data-cmd="apply"/, "nothing left to apply");

  s.apply = { state: "ready", commit: "abcdef1234567890", repo: "/repo" };
  assert.match(applyCard(s), /has no branch checked out/);
});

test("the team page offers workflow.apply", () => {
  const html = teamPage(teamInfo());
  assert.ok(html.includes(`data-path="${esc(JSON.stringify(["workflow", "apply"]))}"`), "no workflow.apply field");
  assert.match(html, /Apply approved work/);
});

test("the Environment section lists the team's variables and saved keys, never values", () => {
  const info = teamInfo();
  info.team!.mcp_servers = { jenkins: { url: "https://ci.example.org/mcp-server/mcp", basic_auth: { user: "${JENKINS_USER}", password: "${JENKINS_API_TOKEN}" } } };
  info.env = {
    keychain: "Windows Credential Manager",
    keys: [
      { name: "ANTHROPIC_API_KEY", label: "Anthropic API key", used_by: "Claude Code agents", saved: false, env: false },
      { name: "OPENAI_API_KEY", saved: false, env: true, team: "this team's reviewer can use it" },
      { name: "JENKINS_USER", saved: true, saved_at: "2026-12-06T10:00:00Z", env: false, team: "needed by the jenkins MCP server" },
      { name: "JENKINS_API_TOKEN", saved: false, env: false, team: "needed by the jenkins MCP server" },
      { name: "CREW_TOKEN", saved: false, env: false, team: "needed for publishing pull requests (publish.token_env)", env_only: true },
      { name: "OLD_TOKEN", saved: true, env: false },
    ],
  };
  const html = teamPage(info);
  assert.match(html, /data-jump="env">Environment</);
  const sec = envSection(info.env);
  assert.ok(html.includes(sec), "the page holds the section the hosts redraw");
  assert.match(sec, /<section class="card settings" id="env"><div class="section-head"><h2>Environment variables <span class="count">5<\/span>/);
  assert.ok(!sec.includes("ANTHROPIC_API_KEY"), "a key the team does not use and nobody saved is left out");
  // The ones the team needs first, in crew's order, then the others it reads, then other saved keys.
  const order = ["JENKINS_USER", "JENKINS_API_TOKEN", "CREW_TOKEN", "OPENAI_API_KEY", "OLD_TOKEN"].map((n) => sec.indexOf(`data-env="${n}"`));
  assert.deepEqual([...order].sort((a, b) => a - b), order, `order ${order}`);
  const row = (n: string) => {
    const i = sec.indexOf(`data-env="${n}"`);
    const next = sec.indexOf('data-env="', i + 1);
    return sec.slice(i, next < 0 ? undefined : next);
  };
  assert.match(row("JENKINS_API_TOKEN"), /aria-hidden="true">!<[\s\S]*Not set; the team needs it[\s\S]*data-cmd="setEnv" data-arg="JENKINS_API_TOKEN">Set value…/);
  assert.match(row("JENKINS_USER"), /Saved in Windows Credential Manager[\s\S]*data-cmd="setEnv" data-arg="JENKINS_USER">Replace…[\s\S]*data-cmd="removeEnv" data-arg="JENKINS_USER">Remove/);
  assert.match(row("OPENAI_API_KEY"), /Set in your environment[\s\S]*>Save in crew…/);
  assert.match(row("CREW_TOKEN"), /set it in the environment/);
  assert.doesNotMatch(row("CREW_TOKEN"), /data-cmd="setEnv"/, "crew cannot store CREW_ variables");
  assert.match(sec, /<div class="env-row tone-warn" data-env="JENKINS_API_TOKEN">/);
  assert.match(sec, /<div class="env-row tone-good" data-env="JENKINS_USER">/);
  assert.match(sec, /data-cmd="newEnv"/);
  assert.match(sec, /kept in Windows Credential Manager, never in the team file/);
  // The server card marks which of its variables have a value.
  assert.match(html, /data-env-ref="JENKINS_USER">✓<\/span>, <code>JENKINS_API_TOKEN<\/code> <span class="set-mark tone-warn" data-env-ref="JENKINS_API_TOKEN">\(not set\)/);

  assert.match(envSection(null), /The team reads no keys or tokens yet/);
  assert.match(envSection({ keychain: "k", keys: [], problem: "the list of saved keys is damaged" }), /env-problem">the list of saved keys is damaged/);
});

test("workers get a size and a supervisor; agents can be added and removed", () => {
  const info = teamInfo();
  info.choices.sizes = ["large", "small"];
  info.team!.agents = {
    lead: { role: "supervisor", backend: "claude-code", model: "opus" },
    "web-lead": { role: "supervisor", backend: "claude-code" },
    worker: { role: "worker", backend: "claude-code", model: "sonnet", size: "large" },
    helper: { role: "worker", backend: "claude-code", model: "haiku", size: "small", supervisor: "web-lead" },
    reviewer: { role: "reviewer", backend: "claude-code" },
  };
  info.team!.agent_order = ["lead", "web-lead", "worker", "helper", "reviewer"];
  const html = teamPage(info);
  const field = (...path: string[]) => {
    const i = html.indexOf(`data-path="${esc(JSON.stringify(path))}"`);
    assert.ok(i >= 0, `no field ${path.join(".")}`);
    return html.slice(html.lastIndexOf("<div", i), html.indexOf('<p class="error-text">', i));
  };
  assert.match(field("agents", "helper", "size"), /value="small" selected/);
  assert.match(field("agents", "helper", "supervisor"), /value="web-lead" selected/);
  assert.match(field("agents", "worker", "supervisor"), /<option value="">shared<\/option>/);
  assert.match(field("agents", "worker", "supervisor"), /value="lead"/);
  assert.doesNotMatch(field("agents", "worker", "supervisor"), /value="reviewer"/, "only supervisors lead a group");
  assert.equal(html.indexOf('data-path="[&quot;agents&quot;,&quot;lead&quot;,&quot;size&quot;]"'), -1, "supervisors have no size");
  assert.match(html, /<b>helper<\/b><span class="muted agent-kind">small worker<\/span><span class="pill small tone-none">in web-lead&#39;s group<\/span>/);
  assert.match(html, /<b>worker<\/b><span class="muted agent-kind">large worker<\/span><span class="pill small tone-none">shared<\/span>/);
  assert.match(html, /data-agent="helper" data-path="[^"]+">[\s\S]*?data-remove[ >]/);
  // Each agent's head says what it runs on, and opens its settings.
  assert.match(html, /data-agent="helper"[\s\S]*?<span class="agent-summary">claude-code · haiku<\/span>/);
  assert.match(html, /data-agent="web-lead"[\s\S]*?<span class="agent-summary">claude-code · default model<\/span>/);
  assert.match(html, /data-agent="helper"[^>]*>\s*<div class="agent-head"><button type="button" class="agent-toggle" data-toggle aria-expanded="false" aria-controls="agent-helper-fields"/);
  assert.match(html, /<div class="card-fields" id="agent-helper-fields">/);
  // One Add agent button; the host asks for the role.
  assert.equal(html.match(/data-cmd="addAgent"/g)?.length, 1, "one Add agent button");
  assert.match(html, /data-cmd="addAgent"[^>]*>Add agent…</);
  assert.doesNotMatch(html, /data-cmd="addAgent" data-arg=/);
  assert.match(html, /data-jump="agents">Agents<span class="nav-count">5<\/span>/);
  assert.ok(html.includes('data-path="[&quot;workflow&quot;,&quot;supervisor_check&quot;]"'));
  assert.ok(html.includes('data-path="[&quot;limits&quot;,&quot;max_followup_rounds&quot;]"'));
});

test("Add agent offers every role, and the page's links are grouped", () => {
  assert.deepEqual(
    AGENT_KINDS.map((k) => k.value),
    ["supervisor", "worker", "worker:small", "reviewer", "researcher"],
  );
  for (const k of AGENT_KINDS) {
    assert.ok(k.description.length > 10, `${k.value} says what it does`);
  }
  assert.deepEqual(agentKind("worker:small"), { role: "worker", size: "small" });
  assert.deepEqual(agentKind("reviewer"), { role: "reviewer", size: undefined });
  assert.deepEqual(agentKind(""), { role: "worker", size: undefined });
  assert.equal(newAgentName(agentKind("worker:small").role, agentKind("worker:small").size, []), "helper");

  assert.equal(agentKindLabel({ role: "worker" }), "large worker");
  assert.equal(agentKindLabel({ role: "worker", size: "small" }), "small worker");
  assert.equal(agentKindLabel({ role: "researcher" }), "researcher");
  assert.equal(agentSummary({ backend: "codex", model: "gpt-5.5", effort: "high" }), "codex · gpt-5.5 · high effort");
  assert.equal(agentSummary({ backend: "claude-code" }), "claude-code · default model");

  const html = teamPage(teamInfo());
  assert.match(html, /<div class="settings-layout">\n<nav class="settings-nav"/);
  assert.match(html, /<span class="nav-title">Team<\/span><button type="button" class="navlink" data-jump="agents">/);
  assert.match(html, /<span class="nav-title">Runs<\/span><button type="button" class="navlink" data-jump="workflow">/);
  assert.ok(html.indexOf('id="filter"') < html.indexOf('data-jump="agents"'), "the filter heads the links");
  assert.ok(html.indexOf('<div class="settings-body">') < html.indexOf('id="agents"'), "the sections stand beside the links");
});

test("each agent picks a model from its backend's list, with what the model suits", () => {
  const info = teamInfo();
  info.choices.models = {
    "claude-code": {
      source: "Claude Code's model aliases",
      models: [
        { id: "opus", name: "Claude Opus 5.5", default: true, context: 1_000_000, output: 128_000, price_in: 4, price_out: 20, fit: ["supervisor", "reviewer", "worker"] },
        { id: "haiku", name: "Claude Haiku 5.5", context: 1_000_000, price_in: 0.1, price_out: 0.5, fit: ["small"], note: "Up to 100K-token prompts." },
      ],
    },
    codex: { models: null, problem: "codex is not installed" },
  };
  info.team!.agents.worker = { role: "worker", backend: "claude-code", model: "my-fine-tune", size: "small" };
  info.team!.agent_order = ["planner", "worker", "reviewer"];
  const html = teamPage(info);
  const field = (...path: string[]) => {
    const i = html.indexOf(`data-path="${esc(JSON.stringify(path))}"`);
    assert.ok(i >= 0, `no field ${path.join(".")}`);
    return html.slice(html.lastIndexOf("<div", i), html.indexOf('<p class="error-text">', i));
  };
  const planner = field("agents", "planner", "model");
  assert.match(planner, /data-kind="model"/);
  assert.match(planner, /<option value="opus"[^>]* selected[^>]*>Claude Opus 5\.5 \(opus\)<\/option>/);
  assert.match(planner, /<option value="haiku"/);
  assert.match(planner, />default \(Claude Opus 5\.5 \(opus\)\)<\/option>/, "default names the backend's default model");
  assert.match(planner, /class="model-other hidden"/, "a listed model needs no name box");
  assert.match(planner, /From Claude Code&#39;s model aliases/);
  assert.match(planner, /data-cmd="refreshModels"/);
  // A name the list does not have stays, under Other….
  const worker = field("agents", "worker", "model");
  assert.match(worker, /<option value="__other"[^>]* selected[^>]*>Other…<\/option>/);
  assert.match(worker, /class="model-other" aria-label="Model name" value="my-fine-tune"/);
  assert.match(html, /data-fit-role="small" data-agent="worker"/);
  assert.match(html, /data-fit-role="planner" data-agent="planner"/);

  const spec = modelSpec(info.choices.models["claude-code"].models![1]);
  assert.match(spec, /<b>Claude Haiku 5\.5<\/b>/);
  assert.match(spec, /1M context/);
  assert.match(spec, /\$0\.10 \/ \$0\.50 per M tokens/);
  assert.match(spec, /Suits <span class="fit" data-fit="small">small workers<\/span>/);
  assert.match(spec, /spec-note">Up to 100K-token prompts\./);
  assert.match(modelSpec({ id: "llama3", params: "8.0B", quant: "Q4_0", disk: "4.7 GB", tools: false }), /spec-chip bad">no tool calling/);
  assert.equal(tokenCount(128_000), "128K");
  assert.equal(tokenCount(65_536), "64K");
  assert.equal(tokenCount(1_048_576), "1M");

  // Every backend's options travel with the page, for switching backends.
  const cat = modelCatalogHtml(info.choices.models, info.choices.backends);
  assert.match(cat, /^<div id="model-catalog" hidden>/);
  assert.match(cat, /<template data-backend="claude-code"[^>]*><option value=""[^>]*>default \(Claude Opus 5\.5 \(opus\)\)<\/option><option value="opus"/);
  assert.match(cat, /<template data-backend="codex" data-source="codex is not installed" data-problem="true">/);
  assert.match(cat, /<template data-backend="mock" data-source="Listing this backend&#39;s models…">/);
  assert.ok(!/<option value="opus"[^>]* selected/.test(cat), "the catalog selects nothing");
  assert.ok(html.includes('<div id="model-catalog" hidden>'), "the page carries the catalog");
});

test("a new agent is named after its role and copies a teammate's backend", () => {
  assert.equal(newAgentName("worker", undefined, ["supervisor", "reviewer"]), "worker");
  assert.equal(newAgentName("worker", undefined, ["worker", "worker-2"]), "worker-3");
  assert.equal(newAgentName("worker", "small", ["worker"]), "helper");
  assert.equal(agentNameProblem("human", []), "human is reserved for you");
  assert.match(agentNameProblem("my agent", []), /letters, digits/);
  assert.match(agentNameProblem("worker", ["worker"]), /already has/);
  assert.equal(agentNameProblem("worker-2", ["worker"]), "");

  const team = teamInfo().team!;
  team.agents = {
    lead: { role: "supervisor", backend: "claude-code", model: "opus", effort: "high" },
    builder: { role: "worker", backend: "ollama", model: "qwen", endpoint: "http://127.0.0.1:11434", size: "large" },
    rabbit: { role: "reviewer", backend: "coderabbit" },
  };
  team.agent_order = ["lead", "builder", "rabbit"];
  const asMap = (cs: { path: string[]; value: unknown }[]) => Object.fromEntries(cs.map((c) => [c.path.join("."), c.value]));
  assert.deepEqual(asMap(agentChanges("worker-2", "worker", undefined, team)), {
    "agents.worker-2.role": "worker",
    "agents.worker-2.backend": "ollama",
    "agents.worker-2.model": "qwen",
    "agents.worker-2.endpoint": "http://127.0.0.1:11434",
    "agents.worker-2.size": "large",
  });
  // No small worker yet: the large worker's backend, which is not Claude, so its model stays.
  assert.equal(asMap(agentChanges("helper", "worker", "small", team))["agents.helper.size"], "small");
  assert.equal(asMap(agentChanges("lead-2", "supervisor", undefined, team))["agents.lead-2.effort"], "high");
  // A small Claude worker with no small teammate gets haiku; CodeRabbit is never copied to a non-reviewer.
  team.agents.builder = { role: "worker", backend: "claude-code", model: "sonnet" };
  assert.equal(asMap(agentChanges("helper", "worker", "small", team))["agents.helper.model"], "haiku");
  team.agents = { rabbit: { role: "reviewer", backend: "coderabbit" } };
  team.agent_order = ["rabbit"];
  assert.equal(asMap(agentChanges("worker", "worker", undefined, team))["agents.worker.backend"], "claude-code");
});


// ---- sessions ------------------------------------------------------------------

function msg(id: string, sender: string, recipient: string, body: string, extra: Partial<Message> = {}): Message {
  return { id, sender, recipient, type: "message", body, created_at: "2026-12-01T10:04:00Z", ...extra };
}

function sessionSnap(tasks: Task[], conversation: Message[]): Snapshot {
  const s = snap(tasks);
  s.run = { ...s.run, source: "session:lead", goal: "Session with lead" };
  s.agents = [
    { id: "a0", name: "lead", role: "supervisor", backend: "mock", location: "local", permissions: "plan", state: "idle", turn_count: 2, cost_usd: 0, cost_known: false, tokens: 0 },
    { id: "a1", name: "builder", role: "worker", backend: "mock", location: "local", permissions: "develop", state: "idle", turn_count: 1, cost_usd: 0, cost_known: false, tokens: 0 },
  ];
  s.conversation = conversation;
  return s;
}

test("a session is a run whose source names its supervisor", () => {
  const s = sessionSnap([], []);
  assert.ok(isSession(s.run));
  assert.equal(sessionLead(s.run), "lead");
  assert.equal(sessionLead(snap([]).run), "");
  assert.ok(!isSession({ source: "automation:nightly" }));
});

test("a session's requests and the tasks of each", () => {
  const ts = [
    task(1, "plan", "completed", { title: "Plan: add a greeting" }),
    task(2, "implement", "completed", { parent_id: "t1" }),
    task(3, "review", "completed"),
    task(4, "plan", "completed", { title: "Plan: add a farewell" }),
    task(5, "implement", "running", { parent_id: "t4" }),
  ];
  const s = sessionSnap(ts, []);
  assert.deepEqual(sessionRequests(s).map((t) => t.seq), [1, 4]);
  assert.deepEqual(requestTasks(s, ts[0]!).map((t) => t.seq), [1, 2, 3]);
  assert.deepEqual(requestTasks(s, ts[3]!).map((t) => t.seq), [4, 5]);
  assert.ok(sessionBusy(s));
  assert.ok(!sessionBusy(sessionSnap(ts.slice(0, 3), [])));
});

test("the session page is a conversation with the supervisor", () => {
  const now = Date.parse("2026-12-01T10:05:00Z");
  const s = sessionSnap(
    [task(1, "plan", "completed", { title: "Plan: add a greeting" }), task(2, "implement", "completed")],
    [
      msg("m1", "human", "lead", "Please add a <b>greeting</b>"),
      msg("m2", "lead", "human", "I've planned it; see `GREETING.md`."),
      msg("m3", "coordinator", "human", "Done: add a greeting. The reviewed work is on crew/r-1.", { type: "system" }),
      msg("m4", "human", "builder", "Thanks!"),
    ],
  );
  const page = runPage(s, { live: true, now });
  assert.ok(page.includes(`class="chat"`), "a chat, not the run dashboard");
  assert.ok(page.indexOf(`class="pipeline`) > page.indexOf(`id="session-work"`), "the request's steps are in the work panel, not at the top");
  assert.ok(page.includes(`<div class="msg me" data-msg="m1"><div class="bubble">Please add a &lt;b&gt;greeting&lt;/b&gt;</div>`), "the human's message, escaped");
  assert.ok(page.includes("<code>GREETING.md</code>"), "the supervisor's reply with code");
  assert.ok(page.includes(`class="msg note tone-good"`), "crew's done note");
  assert.ok(page.includes("to builder · "), "a message to another agent says so");
  assert.ok(page.includes(`data-cmd="publish"`), "the reviewed work can be published");
  assert.ok(page.includes(`data-cmd="endSession"`), "an idle session can be ended");
  assert.ok(!page.includes(`data-cmd="cancel"`), "nothing to cancel while idle");
  assert.ok(page.includes("your turn"));
  assert.ok(page.includes(`id="session-work"`) && !page.includes(`id="session-work" open`), "the finished request is folded away");
  const c = composerData(s);
  assert.equal(c.preferred, "lead");
  assert.ok(c.session);
  assert.match(c.placeholder ?? "", /^Message lead/);
});

test("while the team works, the session shows the request and the supervisor's typing", () => {
  const now = Date.parse("2026-12-01T10:05:00Z");
  const s = sessionSnap([task(1, "plan", "completed", { title: "Plan: add a farewell" }), task(2, "implement", "running")], [msg("m1", "human", "lead", "How is it going?")]);
  s.agents![0]!.state = "running";
  const page = runPage(s, { live: true, now });
  assert.ok(page.includes(`id="session-work" open`), "the request in progress is open");
  assert.ok(page.includes("add a farewell"));
  assert.ok(page.includes(`id="typing"`), "the supervisor owes an answer");
  assert.ok(page.includes(`data-cmd="cancel"`) && !page.includes(`data-cmd="endSession"`), "busy: cancel, not end");
  assert.ok(!page.includes(`data-cmd="publish"`), "nothing to publish mid-request");
  // An answer that never came stops showing as typing after a while.
  s.agents![0]!.state = "idle";
  assert.ok(!runPage(s, { live: true, now: now + 10 * 60_000 }).includes(`id="typing"`));
});

test("the user's and the agents' messages carry their ID, so a redraw can tell new ones from old", () => {
  const now = Date.parse("2026-12-01T10:05:00Z");
  const s = sessionSnap(
    [],
    [
      msg("m1", "human", "lead", "Hi"),
      msg("m2", "lead", "human", "Hello"),
      msg("m3", "coordinator", "human", "Done: hi.", { type: "system" }),
      msg("m<4>", "human", "lead", "And?"),
    ],
  );
  s.agents![0]!.state = "running";
  const page = runPage(s, { live: true, now });
  assert.ok(page.includes(`<div class="msg me" data-msg="m1">`), "the user's message");
  assert.ok(page.includes(`<div class="msg them" data-msg="m2">`), "the supervisor's message");
  assert.ok(page.includes(`data-msg="m&lt;4&gt;"`), "the ID is escaped");
  assert.ok(!/class="msg note[^"]*" data-msg/.test(page), "crew's notes have none");
  assert.ok(page.includes(`<div class="msg them typing" id="typing">`), "nor does the typing indicator");
  // The same conversation renders the same IDs, whatever else changed.
  const again = runPage(s, { live: false, now: now + 60_000 });
  const ids = (html: string) => [...html.matchAll(/data-msg="([^"]*)"/g)].map((m) => m[1]);
  assert.deepEqual(ids(again), ids(page));
  assert.deepEqual(ids(page), ["m1", "m2", "m&lt;4&gt;"]);
});

test("an empty session explains what the supervisor does", () => {
  const page = runPage(sessionSnap([], []), { live: false });
  assert.ok(page.includes("chat-intro") && page.includes("Talk with lead."));
  assert.ok(page.includes("your next message wakes lead"), "an idle session without a runner says the next message wakes it");
});

test("an open question in the conversation can be answered from it", () => {
  const s = sessionSnap([], [msg("m1", "builder", "human", "Which heading?", { type: "question", question_id: "q-1" })]);
  s.questions = [{ id: "q-1", asker: "builder", addressee: "human", text: "Which heading?", status: "open", created_at: "2026-12-01T10:04:00Z" }];
  const page = runPage(s, { live: true });
  assert.ok(page.includes(`data-cmd="reply" data-arg="q-1"`));
  assert.ok(page.includes("asks"));
});

test("message text: code blocks, inline code, bold and links, all escaped", () => {
  assert.equal(chatText("a **b** <c>"), "a <b>b</b> &lt;c&gt;");
  assert.equal(chatText("run `go test` now"), "run <code>go test</code> now");
  assert.equal(chatText("```go\nfmt.Println(\"<x>\")\n```\nafter"), `<pre><code>fmt.Println(&quot;&lt;x&gt;&quot;)</code></pre>after`);
  assert.equal(
    chatText("PR: https://github.com/o/r/pull/7."),
    `PR: <a href="#" data-cmd="openUrl" data-arg="https://github.com/o/r/pull/7" title="https://github.com/o/r/pull/7">https://github.com/o/r/pull/7</a>.`,
  );
  assert.ok(!chatText("`https://x.y`").includes("<a "), "no links inside code");
  assert.equal(chatText("before\n```\nx\n```"), "before<pre><code>x</code></pre>", "no empty line above a code block");
});

test("a team's supervisors, in the file's order", () => {
  const agents = { b: { role: "supervisor", backend: "mock" }, w: { role: "worker", backend: "mock" }, a: { role: "supervisor", backend: "mock", permissions: "plan" }, r: { role: "reviewer", backend: "mock" } };
  assert.deepEqual(teamSupervisors({ agents, agent_order: ["b", "w", "a", "r"] } as unknown as TeamInfo["team"]), ["b", "a"]);
  assert.deepEqual(teamSupervisors(undefined), []);
});

test("a team's Tools list the servers for every project, and which it skips", () => {
  const info = teamInfo();
  info.team!.mcp_servers = { github: { command: "github-mcp-server" } };
  info.team!.skip_global_mcp_servers = ["notes"];
  info.global = {
    path: "/home/me/.config/crew/global.yaml",
    exists: true,
    servers: {
      "proxmox-exec": { command: "crew", args: ["proxmox", "mcp"], agents: ["supervisor"] },
      github: { url: "https://api.githubcopilot.com/mcp/" },
      notes: { command: "notes-mcp" },
    },
    unused: { github: "this team has its own github server", notes: "skipped in this team (skip_global_mcp_servers)" },
  };
  const html = teamPage(info);
  const tools = html.slice(html.indexOf('id="tools"'), html.indexOf('id="env"'));
  assert.match(tools, /From every project <span class="count">3<\/span>/);
  assert.match(tools, /data-cmd="globalTools"[^>]*>Edit servers for every project…/);
  const row = (n: string) => tools.slice(tools.indexOf(`data-global-server="${n}"`), tools.indexOf("</div>\n  </div>", tools.indexOf(`data-global-server="${n}"`)));
  assert.match(row("proxmox-exec"), /Used here, by supervisor/);
  assert.match(row("proxmox-exec"), /data-cmd="skipGlobal" data-arg="proxmox-exec"/);
  assert.match(row("notes"), /skipped in this team/);
  assert.match(row("notes"), /data-cmd="useGlobal" data-arg="notes"/);
  assert.match(row("github"), /its own github server/);
  assert.doesNotMatch(row("github"), /data-cmd=/, "a server the team replaces has nothing to toggle");
  // Only the team's own servers are cards it can edit.
  assert.ok(tools.includes('data-server="github"') && !tools.includes('data-server="notes"'));

  info.global = { path: "/g.yaml", exists: false, servers: {} };
  assert.match(teamPage(info), /data-cmd="globalTools"[^>]*>Add servers for every project…/);
  info.global = { path: "/g.yaml", exists: true, servers: {}, problem: "the MCP servers for every project (/g.yaml) have <problems>" };
  assert.match(teamPage(info), /tone-warn">the MCP servers for every project \(\/g\.yaml\) have &lt;problems&gt;/);
});

test("the page of servers for every project edits global.yaml's servers", () => {
  const html = globalToolsPage({
    path: "/home/me/.config/crew/global.yaml",
    exists: true,
    hash: "h",
    valid: true,
    choices: teamInfo().choices,
    team: { mcp_servers: { "proxmox-exec": { command: "crew", args: ["proxmox", "mcp"], env: { PROXMOX_HOST: "pve01" } } } } as unknown as TeamInfo["team"],
    env: { keychain: "Windows Credential Manager", keys: [{ name: "PROXMOX_API_TOKEN", team: "needed by the proxmox MCP server (every project)" }] } as unknown as TeamInfo["env"],
  });
  assert.match(html, /<h1>Servers for every project<\/h1>/);
  assert.match(html, /data-cmd="open"[^>]*>Open global\.yaml/);
  assert.match(html, /<h2>Servers for every project <span class="count">1<\/span>/);
  assert.match(html, /data-server="proxmox-exec" data-path="\[&quot;mcp_servers&quot;,&quot;proxmox-exec&quot;\]"/);
  assert.match(html, /title="Remove this server from crew&#39;s servers for every project"|title="Remove this server from crew's servers for every project"/);
  assert.match(html, /in any project's team|in any project&#39;s team/);
  assert.match(html, /data-cmd="addServer"[^>]*>Add server…</);
  assert.ok(SERVER_KINDS.some((k) => k.value === "proxmox"), "Add server offers Proxmox VE");
  assert.ok(!SERVER_KINDS.some((k) => k.value === "proxmox-exec"), "one Proxmox server: its commands come with it");
  assert.doesNotMatch(html, /From every project/);
  assert.match(html, /These servers read|The keys and tokens these servers read/);
  assert.match(html, /PROXMOX_API_TOKEN/);
  const broken = globalToolsPage({ path: "/g.yaml", exists: true, valid: false, problems: ["mcp_servers.Bad: server names…"], choices: teamInfo().choices, team: { mcp_servers: {} } as unknown as TeamInfo["team"] });
  assert.match(broken, /Problems in global\.yaml/);
  assert.match(broken, /runs do not start until they are fixed/);
});

const builderInfo: BuilderInfo = {
  presets: [
    {
      id: "lowest-tokens",
      title: "Lowest token usage",
      about: "The cheapest model of each AI.",
      backend: "claude-code",
      counts: { supervisor: 1, worker: 1, reviewer: 1 },
      defaults: { "claude-code": { supervisor: "haiku", worker: "haiku", reviewer: "haiku" } },
      efforts: { "claude-code": "low" },
    },
    {
      id: "local-only",
      title: "Local only",
      about: "Ollama models <on this machine>.",
      backend: "ollama",
      backends: ["ollama"],
      counts: { supervisor: 1, worker: 2, "worker:small": 0, reviewer: 1 },
      defaults: { ollama: { worker: "qwen3:32b" } },
    },
  ],
  kinds: AGENT_KINDS.map((k) => ({ id: k.value, min: k.value === "worker:small" || k.value === "researcher" ? 0 : 1, max: 4 })),
  backends: ["claude-code", "ollama", "coderabbit"],
  models: { "claude-code": { models: [{ id: "haiku", name: "Haiku" }], source: "built in" } },
  path: "/repo/team.yaml",
  exists: false,
};

test("how many agents of each kind, in words", () => {
  const kinds = AGENT_KINDS.map((k) => k.value);
  assert.equal(countsText({ supervisor: 1, worker: 2, "worker:small": 1, reviewer: 1 }, kinds), "1 supervisor · 2 workers · 1 small worker · 1 reviewer");
  assert.equal(countsText({ worker: 0, reviewer: 2 }, kinds), "2 reviewers");
});

test("the Build a team page: preset cards, a stepper per kind, the models and its data", () => {
  const html = builderPage(builderInfo, "local-only");
  assert.match(html, /<h1>Build a team<\/h1>/);
  assert.match(html, /data-preset="lowest-tokens" aria-pressed="false"/);
  assert.match(html, /data-preset="local-only" aria-pressed="true"/);
  assert.match(html, /1 supervisor · 1 worker · 1 reviewer/);
  assert.match(html, /<span>low effort<\/span>/);
  assert.match(html, /<span>Ollama only<\/span>/);
  assert.match(html, /Ollama models &lt;on this machine&gt;\./, "preset text is escaped");
  for (const k of AGENT_KINDS) {
    assert.ok(html.includes(`data-kind="${k.value}"`), `a stepper for ${k.value}`);
  }
  assert.match(html, /<template data-backend="claude-code"/);
  assert.match(html, />Create team</);
  // The page's data cannot end its script element early.
  const json = /<script type="application\/json" id="builder-data">(.*)<\/script>/.exec(html)?.[1] ?? "";
  assert.ok(!json.includes("<"), "no < in the data");
  const data = JSON.parse(json);
  assert.equal(data.preset, "local-only");
  assert.equal(data.presets[1].about, "Ollama models <on this machine>.");
  assert.deepEqual(
    data.backends.map((b: { label: string }) => b.label),
    ["Claude Code", "Ollama", "CodeRabbit"],
  );
  assert.equal(data.kinds.find((k: { id: string }) => k.id === "worker:small").label, "Small worker");

  const replace = builderPage({ ...builderInfo, exists: true });
  assert.match(replace, /Building replaces it/);
  assert.match(replace, />Replace team file</);
  assert.doesNotMatch(replace, /aria-pressed="true"/);
});
