import { test } from "node:test";
import assert from "node:assert/strict";

import { agentsText, pluginState, policyLines, secretProblem, settingsToSend, skillText, type Plugin, type PluginServer, type PluginSetting } from "../src/pluginstate";

const server: PluginServer = {
  name: "studio-dev",
  transport: "stdio",
  target: "kds-studio mcp --transport stdio --role developer",
  agents: ["worker"],
  allow: ["studio_get_*", "studio_list_*"],
  approve: ["studio_write_*"],
  deny: [],
  read_only: false,
  local: true,
  timeout_seconds: 60,
  policy: "",
};

test("a server's tool policy reads most permissive first", () => {
  assert.deepEqual(policyLines(server), [
    { tone: "warn", label: "Runs without asking", tools: "studio_get_*, studio_list_*" },
    { tone: "good", label: "Asks you each time", tools: "studio_write_*" },
    { tone: "dim", label: "Any other tool", tools: "runs if read-only; otherwise asks you" },
  ]);
  const tight = policyLines({ ...server, allow: [], approve: [], deny: ["studio_publish"], read_only: true });
  assert.deepEqual(tight.map((l) => l.label), ["Hidden from agents", "Any other tool"]);
  assert.equal(tight[1].tools, "runs if read-only; otherwise hidden");
});

test("no agents named means every agent", () => {
  assert.equal(agentsText([]), "every agent");
  assert.equal(agentsText(["supervisor", "reviewer"]), "supervisor, reviewer");
});

test("a plugin's state for the project", () => {
  const p: Plugin = { id: "kds-studio", name: "KDS Studio", version: "0.1.0", dir: "C:/x", settings: [], servers: [], skills: [], has_doctor: true, listed: false, enabled: false };
  assert.deepEqual(pluginState(p, false), { text: "Installed", tone: "dim" });
  assert.deepEqual(pluginState(p, true), { text: "Not enabled", tone: "dim" });
  assert.deepEqual(pluginState({ ...p, listed: true }, true), { text: "Turned off", tone: "dim" });
  assert.deepEqual(pluginState({ ...p, listed: true, enabled: true }, true), { text: "Enabled", tone: "good" });
  assert.deepEqual(pluginState({ ...p, listed: true, enabled: true, problems: ["workspace is required"] }, true), { text: "Enabled · not loading", tone: "bad" });
});

test("settings left empty or at their default stay out of the team file", () => {
  const settings: PluginSetting[] = [
    { key: "workspace", label: "Workspace", type: "path", required: true, value: "", effective: "" },
    { key: "command", label: "Command", type: "command", required: false, default: "kds-studio", value: "", effective: "kds-studio" },
    { key: "api_key_env", label: "API key", type: "secret", required: false, default: "KDS_STUDIO_API_KEY", value: "KDS_KEY", effective: "${KDS_KEY}" },
    { key: "profile", label: "Profile", type: "string", required: false, value: "old", effective: "old" },
  ];
  assert.deepEqual(settingsToSend(settings, { workspace: " D:/work ", command: "kds-studio", api_key_env: "KDS_STUDIO_API_KEY", profile: "" }), {
    workspace: "D:/work",
    // The team file had another name, so going back to the default is a change to keep.
    api_key_env: "KDS_STUDIO_API_KEY",
  });
});

test("a secret setting takes a variable's name, never the secret", () => {
  assert.equal(secretProblem(""), "");
  assert.equal(secretProblem("KDS_STUDIO_API_KEY"), "");
  assert.equal(secretProblem("${KDS_STUDIO_API_KEY}"), "");
  assert.match(secretProblem("sk-ant-api03-abcdef"), /never the secret itself/);
  assert.match(secretProblem("kds_key"), /capitals/);
});

test("a skill says who gets it and how many files come with it", () => {
  const s = { name: "kds-studio/skills/v/SKILL.md", path: "skills/v/SKILL.md", agents: ["worker"] };
  assert.equal(skillText(s), "for worker");
  assert.equal(skillText({ ...s, files: ["skills/v/references/a.md"] }), "for worker, with 1 file it refers to");
  assert.equal(skillText({ ...s, agents: [], files: ["a", "b"] }), "for every agent, with 2 files it refers to");
});
