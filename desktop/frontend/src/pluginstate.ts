// What the Plugins page shows of crew's plugins (crew api plugins, see
// cmd/crew/plugins.go): their types, and the words for a server's tool
// policy and a plugin's state, kept apart from the page so tests can check
// them.

export interface PluginSetting {
  key: string;
  label: string;
  type: "path" | "command" | "string" | "secret" | string;
  description?: string;
  required: boolean;
  /** The manifest's default, worked out. */
  default?: string;
  /** What the team file says; "" when it says nothing. */
  value: string;
  /** What the plugin gets. */
  effective: string;
  /** For a secret: whether its environment variable is set. */
  env_set?: boolean;
}

export interface PluginServer {
  name: string;
  transport: string;
  target: string;
  agents: string[];
  allow: string[];
  approve: string[];
  deny: string[];
  read_only: boolean;
  local: boolean;
  timeout_seconds: number;
  /** What the team file adds to the manifest's policy. */
  tightened?: string;
  policy: string;
  /** Allow globs with wildcards. */
  broad?: string[];
  env_refs?: string[];
}

export interface PluginSkill {
  name: string;
  path: string;
  agents: string[];
  /** Files that come with the skill (its folder's references, examples). */
  files?: string[];
}

/** What a skill gives, in a few words: who gets it, and its other files. */
export function skillText(s: PluginSkill): string {
  const n = s.files?.length ?? 0;
  const files = n === 0 ? "" : n === 1 ? ", with 1 file it refers to" : `, with ${n} files it refers to`;
  return `for ${agentsText(s.agents)}${files}`;
}

export interface Plugin {
  id: string;
  name: string;
  version: string;
  description?: string;
  dir: string;
  docs?: string;
  settings: PluginSetting[];
  servers: PluginServer[];
  skills: PluginSkill[];
  has_doctor: boolean;
  doctor?: string;
  listed: boolean;
  enabled: boolean;
  problems?: string[];
}

export interface PluginsResult {
  global: string;
  team?: string;
  team_exists: boolean;
  team_hash?: string;
  team_problem?: string;
  plugins: Plugin[];
  broken?: { dir: string; error: string }[];
  missing?: string[];
}

export interface PluginHealth {
  plugin: string;
  status: "ok" | "fail" | "none" | string;
  summary: string;
  problems?: string[];
  command?: string;
  exit_code: number;
  output?: string;
  seconds: number;
}

export interface PluginTool {
  name: string;
  exposed: string;
  policy: "run" | "ask" | "hidden" | string;
  read_only: boolean;
  description?: string;
}

export interface PluginServerTools {
  name: string;
  server?: string;
  error?: string;
  tools: PluginTool[];
}

/** One line of a server's tool policy: what happens, and to which tools. */
export interface PolicyLine {
  tone: "good" | "warn" | "bad" | "dim";
  label: string;
  tools: string;
}

/** A server's tool policy in words, most permissive first. */
export function policyLines(s: PluginServer): PolicyLine[] {
  const out: PolicyLine[] = [];
  if (s.allow.length) {
    out.push({ tone: "warn", label: "Runs without asking", tools: s.allow.join(", ") });
  }
  if (s.approve.length) {
    out.push({ tone: "good", label: "Asks you each time", tools: s.approve.join(", ") });
  }
  if (s.deny.length) {
    out.push({ tone: "dim", label: "Hidden from agents", tools: s.deny.join(", ") });
  }
  out.push({ tone: "dim", label: "Any other tool", tools: s.read_only ? "runs if read-only; otherwise hidden" : "runs if read-only; otherwise asks you" });
  return out;
}

/** Who gets a server or skill. */
export function agentsText(agents: string[]): string {
  return agents.length ? agents.join(", ") : "every agent";
}

/** The plugin's state for the project: its pill's text and tone. */
export function pluginState(p: Plugin, hasTeam: boolean): { text: string; tone: string } {
  if (p.enabled && p.problems?.length) {
    return { text: "Enabled · not loading", tone: "bad" };
  }
  if (p.enabled) {
    return { text: "Enabled", tone: "good" };
  }
  if (p.listed) {
    return { text: "Turned off", tone: "dim" };
  }
  return { text: hasTeam ? "Not enabled" : "Installed", tone: "dim" };
}

/**
 * The settings to send for a plugin: each field's value, except one left
 * empty or at its default, which the team file then leaves to the default.
 */
export function settingsToSend(settings: PluginSetting[], values: Record<string, string>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const s of settings) {
    const v = (values[s.key] ?? "").trim();
    if (v && (v !== (s.default ?? "") || s.value !== "")) {
      out[s.key] = v;
    }
  }
  return out;
}

/** Why a value cannot be a secret setting's, or "" when it can. */
export function secretProblem(v: string): string {
  const name = v.trim().replace(/^\$\{(.*)\}$/, "$1");
  if (!name) {
    return "";
  }
  return /^[A-Z_][A-Z0-9_]*$/.test(name) ? "" : "Give the name of the environment variable that holds the secret (capitals, digits and _), never the secret itself.";
}
