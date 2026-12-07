// What crew says about each environment variable that holds a key or token:
// from crew api's keys answer and the team answer's env. Names and states
// only; no page ever receives a value. The app's Setup page and the team
// settings page (VS Code and the app) use these.

export interface KeyStatus {
  name: string;
  label?: string;
  used_by?: string;
  help?: string;
  saved: boolean;
  saved_at?: string;
  /** The environment crew started in sets it too. */
  env: boolean;
  /** Why the repository's team reads it. */
  team?: string;
  /** crew cannot save this name; it must come from the environment. */
  env_only?: boolean;
}

export interface KeyList {
  keychain: string;
  keys: KeyStatus[] | null;
  team?: string;
  problem?: string;
}

export interface KeyState {
  tone: "good" | "warn" | "muted";
  sym: string;
  /** Where the value comes from, in a few words. */
  text: string;
}

/** An environment variable name crew can save a key under. */
export const KEY_NAME = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/;

/** The team cannot run without it: an api_key_env, MCP server or publishing reference. */
export function teamNeeds(k: KeyStatus): boolean {
  return !!k.team && k.team.startsWith("needed");
}

export function keyState(k: KeyStatus, keychain: string, now = new Date()): KeyState {
  if (k.saved) {
    const when = k.saved_at ? savedWhen(new Date(k.saved_at), now) : "";
    const text = k.env ? "Saved in crew; used instead of the value in your environment" : `Saved in ${keychain}${when ? ` ${when}` : ""}`;
    return { tone: "good", sym: "✓", text };
  }
  if (k.env) {
    return { tone: "good", sym: "✓", text: "Set in your environment" };
  }
  if (teamNeeds(k)) {
    return { tone: "warn", sym: "!", text: k.env_only ? "Not set; set it in your environment" : "Not set; the team needs it" };
  }
  return { tone: "muted", sym: "–", text: "Not set" };
}

function savedWhen(d: Date, now: Date): string {
  if (Number.isNaN(d.getTime())) {
    return "";
  }
  const day = (x: Date) => `${x.getFullYear()}-${x.getMonth()}-${x.getDate()}`;
  if (day(d) === day(now)) {
    return "today";
  }
  return `on ${d.toLocaleDateString(undefined, { month: "short", day: "numeric", year: d.getFullYear() === now.getFullYear() ? undefined : "numeric" })}`;
}

/** The names, upper-cased, of the variables that have a value: saved in crew or set in the environment. */
export function envSetNames(env: KeyList | null | undefined): string[] {
  return (env?.keys ?? []).filter((k) => k.saved || k.env).map((k) => k.name.toUpperCase());
}

/** Keys the team needs first, then keys that are set, then the rest, each in crew's order. */
export function keyOrder(keys: KeyStatus[]): KeyStatus[] {
  const rank = (k: KeyStatus) => (teamNeeds(k) ? 0 : k.team ? 1 : k.saved || k.env ? 2 : 3);
  return keys.map((k, i) => ({ k, i })).sort((a, b) => rank(a.k) - rank(b.k) || a.i - b.i).map((x) => x.k);
}
