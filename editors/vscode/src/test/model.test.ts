import assert from "node:assert/strict";
import { test } from "node:test";
import { MCP_SERVER_NAME, agentStateLabel, matchFiles, serverChanges, serverEnvRefs, serverTemplate, splitCommand } from "../model";

test("server templates reference credentials by name only", () => {
  const jenkins = serverTemplate("jenkins", "https://ci.example.org/mcp-server/mcp");
  assert.equal(jenkins.url, "https://ci.example.org/mcp-server/mcp");
  assert.deepEqual(jenkins.basic_auth, { user: "${JENKINS_USER}", password: "${JENKINS_API_TOKEN}" });
  assert.deepEqual(serverEnvRefs(jenkins), ["JENKINS_USER", "JENKINS_API_TOKEN"]);
  assert.ok(jenkins.allow?.includes("get*"), "read-type Jenkins tools run without asking");

  const hosted = serverTemplate("github-hosted");
  assert.equal(hosted.headers?.Authorization, "Bearer ${GITHUB_PERSONAL_ACCESS_TOKEN}");
  assert.equal(hosted.command, undefined);
  for (const kind of ["github-local", "github-docker"] as const) {
    const s = serverTemplate(kind);
    assert.ok(s.command && !s.url, `${kind} is a command server`);
    assert.deepEqual(serverEnvRefs(s), ["GITHUB_PERSONAL_ACCESS_TOKEN"]);
  }
  assert.deepEqual(serverTemplate("http", "http://localhost:9000/mcp"), { url: "http://localhost:9000/mcp" });
  assert.deepEqual(serverTemplate("stdio", `my-server --root "C:\\My Repo" --verbose`), { command: "my-server", args: ["--root", "C:\\My Repo", "--verbose"] });
  assert.deepEqual(serverTemplate("stdio", "solo"), { command: "solo" });
});

test("a server is written one field at a time", () => {
  const changes = serverChanges("jenkins", { url: "https://ci/mcp", basic_auth: { user: "${U}", password: "${P}" }, allow: ["get*"], deny: undefined });
  assert.deepEqual(changes, [
    { path: ["mcp_servers", "jenkins", "url"], value: "https://ci/mcp" },
    { path: ["mcp_servers", "jenkins", "basic_auth"], value: { user: "${U}", password: "${P}" } },
    { path: ["mcp_servers", "jenkins", "allow"], value: ["get*"] },
  ]);
});

test("command lines and server names", () => {
  assert.deepEqual(splitCommand(`  npx -y 'some pkg'  "a b" c `), ["npx", "-y", "some pkg", "a b", "c"]);
  assert.deepEqual(splitCommand(""), []);
  for (const ok of ["jenkins", "github-2", "a"]) {
    assert.ok(MCP_SERVER_NAME.test(ok), ok);
  }
  for (const bad of ["Jenkins", "2fa", "-x", "a_b", "abcdefghijklmnopq"]) {
    assert.ok(!MCP_SERVER_NAME.test(bad), bad);
  }
});

test("file suggestions rank names before paths", () => {
  const files = ["docs/spec.md", "internal/spec/spec_test.go", "cmd/crew/status.go", "README.md", "docs/inspect.md", "spec.md"];
  assert.deepEqual(matchFiles(files, "spec"), ["spec.md", "docs/spec.md", "internal/spec/spec_test.go", "docs/inspect.md"]);
  assert.deepEqual(matchFiles(files, "docs\\SP"), ["docs/spec.md"], "backslashes and case do not matter");
  assert.deepEqual(matchFiles(files, ""), []);
  assert.equal(matchFiles(files, "s", 2).length, 2);
});

test("an agent waiting out a usage limit reads as such", () => {
  assert.equal(agentStateLabel("waiting_limit"), "usage limit");
  assert.equal(agentStateLabel("waiting_reply"), "waiting reply");
  assert.equal(agentStateLabel("running"), "running");
});
