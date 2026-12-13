import { test } from "node:test";
import assert from "node:assert/strict";

import { KEY_NAME, keyOrder, keyState, type KeyStatus } from "../src/keystate";

const kc = "Windows Credential Manager";
const now = new Date(2026, 11, 6, 15, 0, 0);

test("a key's state says where its value comes from", () => {
  const saved: KeyStatus = { name: "ANTHROPIC_API_KEY", saved: true, saved_at: new Date(2026, 11, 6, 9, 0, 0).toISOString(), env: false };
  assert.deepEqual(keyState(saved, kc, now), { tone: "good", sym: "✓", text: "Saved in Windows Credential Manager today" });
  assert.match(keyState({ ...saved, saved_at: new Date(2026, 10, 2).toISOString() }, kc, now).text, /^Saved in Windows Credential Manager on /);
  assert.match(keyState({ ...saved, env: true }, kc, now).text, /used instead of the value in your environment/);
  assert.equal(keyState({ name: "OPENAI_API_KEY", saved: false, env: true }, kc, now).text, "Set in your environment");

  const needed: KeyStatus = { name: "JENKINS_API_TOKEN", saved: false, env: false, team: "needed by the jenkins MCP server" };
  assert.deepEqual(keyState(needed, kc, now), { tone: "warn", sym: "!", text: "Not set; the team needs it" });
  assert.equal(keyState({ ...needed, env_only: true }, kc, now).text, "Not set; set it in your environment");
  // A backend that can sign in another way does not make a key necessary.
  assert.equal(keyState({ name: "GEMINI_API_KEY", saved: false, env: false, team: "this team's planner can use it" }, kc, now).tone, "muted");
});

test("keys the team needs come first", () => {
  const keys: KeyStatus[] = [
    { name: "ANTHROPIC_API_KEY", saved: false, env: false },
    { name: "OPENAI_API_KEY", saved: true, env: false },
    { name: "GEMINI_API_KEY", saved: false, env: false, team: "this team's planner can use it" },
    { name: "JENKINS_API_TOKEN", saved: false, env: false, team: "needed by the jenkins MCP server" },
  ];
  assert.deepEqual(
    keyOrder(keys).map((k) => k.name),
    ["JENKINS_API_TOKEN", "GEMINI_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY"],
  );
});

test("key names are environment variable names", () => {
  assert.ok(KEY_NAME.test("GITHUB_PERSONAL_ACCESS_TOKEN"));
  assert.ok(KEY_NAME.test("_x1"));
  assert.ok(!KEY_NAME.test("1ABC"));
  assert.ok(!KEY_NAME.test("A-B"));
  assert.ok(!KEY_NAME.test("A B"));
});
