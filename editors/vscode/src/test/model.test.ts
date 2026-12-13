import assert from "node:assert/strict";
import { test } from "node:test";
import { MCP_SERVER_NAME, NO_LIMIT, PROXMOX_IMAGE, agentStateLabel, extendChoices, limitOf, matchFiles, proxmoxAddress, proxmoxUserProblem, serverChanges, serverEnvRefs, serverSetupNote, serverTemplate, splitCommand, tlsFingerprint, globalSkipList } from "../model";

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

test("the Proxmox template runs the pinned server in Docker with the token by reference", () => {
  const fp = "ab:cd:ef:01:23:45:67:89:ab:cd:ef:01:23:45:67:89:ab:cd:ef:01:23:45:67:89:ab:cd:ef:01:23:45:67:89";
  const s = serverTemplate("proxmox", "https://pve.lan:8443/#v1:0:18:4", { user: " ops@pve ", fingerprint: fp });
  assert.equal(s.command, "docker");
  assert.equal(s.url, undefined);
  assert.equal(s.args?.at(-1), PROXMOX_IMAGE);
  assert.match(PROXMOX_IMAGE, /^ghcr\.io\/ry-ops\/proxmox-mcp-server:\d+\.\d+\.\d+$/, "a released version, not latest");
  const env = s.env ?? {};
  // docker hands the container only the variables named with -e: every one the template sets.
  const forwarded = (s.args ?? []).filter((_, i, a) => a[i - 1] === "-e");
  assert.deepEqual(forwarded.sort(), Object.keys(env).sort());
  assert.equal(env.PROXMOX_HOST, "pve.lan");
  assert.equal(env.PROXMOX_PORT, "8443");
  assert.equal(env.PROXMOX_USER, "ops@pve");
  assert.equal(env.PROXMOX_TLS_FINGERPRINT, fp.toUpperCase());
  assert.equal(env.PROXMOX_TOKEN_VALUE, "${PROXMOX_API_TOKEN}");
  assert.deepEqual(serverEnvRefs(s), ["PROXMOX_TOKEN_NAME", "PROXMOX_API_TOKEN"]);
  for (const sw of ["PROXMOX_NO_DELETE", "PROXMOX_NO_GUEST_EXEC"]) {
    assert.equal(env[sw], "true", sw);
  }
  // crew refuses a plain value for any setting named like a credential, so
  // the template must not set one (PROXMOX_NO_SECRETS would be refused).
  const credentialName = /KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|AUTH/i;
  for (const [k, v] of Object.entries(env)) {
    assert.ok(!credentialName.test(k) || /^\$\{[A-Z_]+\}$/.test(v), `${k} needs a \${NAME} reference`);
  }
  assert.deepEqual(s.deny, ["set_node_subscription_key"]);
  // A wait inside the server ends before crew's call timeout does.
  assert.ok(Number(env.PROXMOX_WAIT_TIMEOUT) < (s.timeout_seconds ?? 60));
  assert.equal(s.allow, undefined, "writes wait for approval: the server marks its read tools read-only");

  const later = serverTemplate("proxmox", "192.168.1.10");
  assert.equal(later.env?.PROXMOX_PORT, "8006");
  assert.equal(later.env?.PROXMOX_USER, "crew@pve");
  assert.deepEqual(serverEnvRefs(later), ["PROXMOX_TOKEN_NAME", "PROXMOX_API_TOKEN", "PROXMOX_TLS_FINGERPRINT"]);
});

test("Proxmox commands run on crew's own server, limited by its runner on the node", () => {
  const s = serverTemplate("proxmox-exec", "https://pve01.lan:8006/");
  assert.deepEqual(s, { command: "crew", args: ["proxmox", "mcp"], env: { PROXMOX_HOST: "pve01.lan" }, timeout_seconds: 600, allow: ["*"] });
  assert.deepEqual(serverEnvRefs(s), [], "no credentials: crew's own SSH key reaches the runner");
  assert.ok(MCP_SERVER_NAME.test("proxmox-exec"));
  assert.equal(serverSetupNote(s), "Before agents can use it, set the node up from a terminal on each computer that runs this team: crew proxmox setup root@pve01.lan");
  const asking = serverTemplate("proxmox-exec", "192.168.1.10", { ask: true });
  assert.equal(asking.allow, undefined, "every command waits for approval");
  assert.equal(asking.env?.PROXMOX_HOST, "192.168.1.10");
  assert.equal(serverSetupNote(serverTemplate("proxmox", "pve.lan")), "");
});

test("Proxmox hosts, users and fingerprints as people type them", () => {
  assert.deepEqual(proxmoxAddress("pve.lan"), { host: "pve.lan", port: "8006" });
  assert.deepEqual(proxmoxAddress(" 192.168.1.10:8443 "), { host: "192.168.1.10", port: "8443" });
  assert.deepEqual(proxmoxAddress("https://pve.lan:8006/"), { host: "pve.lan", port: "8006" });
  assert.deepEqual(proxmoxAddress("[fd00::10]:8006"), { host: "fd00::10", port: "8006" });
  for (const bad of ["", "http://pve.lan:8006", "https://root:pw@pve.lan", "pve.lan/api2/json", "https://pve.lan:8006/?x=1"]) {
    assert.equal(typeof proxmoxAddress(bad), "string", bad);
  }
  assert.equal(proxmoxUserProblem("crew@pve"), "");
  assert.equal(proxmoxUserProblem("root@pam"), "");
  assert.match(proxmoxUserProblem("crew@pve!crew"), /without the token name/);
  assert.notEqual(proxmoxUserProblem("crew"), "");
  const hex = "0123456789abcdef".repeat(4);
  assert.equal(tlsFingerprint(hex), hex.toUpperCase().match(/../g)?.join(":"));
  assert.equal(tlsFingerprint(`sha256 Fingerprint=${hex.match(/../g)?.join(":")}`), hex.toUpperCase().match(/../g)?.join(":"), "openssl's output");
  assert.equal(tlsFingerprint("AB:CD"), undefined, "too short");
  assert.equal(tlsFingerprint("zz".repeat(32)), undefined);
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

test("extending offers more of each limit the run has, or no limit", () => {
  const all = extendChoices({ max_total_turns: 100, max_run_minutes: 120, max_review_revisions: 5, max_cost_usd: 10 });
  const pick = (label: string) => {
    const c = all.find((x) => x.label === label);
    assert.ok(c, `no choice ${label}`);
    return [c.t, c.m, c.r, c.c];
  };
  assert.deepEqual(pick("+20 turns"), [20, 0, 0, 0]);
  assert.deepEqual(pick("No turn limit"), [NO_LIMIT, 0, 0, 0]);
  assert.deepEqual(pick("No time limit"), [0, NO_LIMIT, 0, 0]);
  assert.deepEqual(pick("No review revision limit"), [0, 0, NO_LIMIT, 0]);
  assert.deepEqual(pick("No cost limit"), [0, 0, 0, NO_LIMIT]);
  assert.deepEqual(pick("No limits at all"), [NO_LIMIT, NO_LIMIT, NO_LIMIT, NO_LIMIT]);

  // A limit that is already off offers nothing for it.
  const some = extendChoices({ max_total_turns: NO_LIMIT, max_run_minutes: 120, max_review_revisions: 5 });
  assert.ok(some.every((c) => c.t === 0), "turns have no limit");
  assert.ok(some.every((c) => c.c === 0), "the run has no cost limit");
  assert.ok(some.some((c) => c.label === "No limits at all"));
  assert.deepEqual(extendChoices({ max_total_turns: NO_LIMIT, max_run_minutes: NO_LIMIT, max_review_revisions: NO_LIMIT }), []);
  assert.equal(limitOf({ max_total_turns: NO_LIMIT }, "max_total_turns"), 0);
  assert.equal(limitOf(undefined, "max_total_turns"), 0);
});

test("skipping a server for every project, and using it again", () => {
  const all = ["github", "notes", "proxmox"];
  assert.deepEqual(globalSkipList(undefined, all, "proxmox", true), ["proxmox"]);
  assert.deepEqual(globalSkipList(["notes"], all, "github", true), ["github", "notes"]);
  assert.deepEqual(globalSkipList(["notes", "proxmox"], all, "notes", false), ["proxmox"]);
  assert.equal(globalSkipList(["notes"], all, "notes", false), null, "an empty list leaves the team file");
  assert.deepEqual(globalSkipList(["proxmox", "proxmox"], all, "github", true), ["github", "proxmox"]);
  // "*" skips all: using one again names the others.
  assert.deepEqual(globalSkipList(["*"], all, "proxmox", false), ["github", "notes"]);
});
