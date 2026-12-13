// Path helpers for paths crew reports, which use the host's separators.

/** A key for comparing repository paths: one separator, no trailing slash,
 *  and no case on Windows and macOS (Windows drive letters and macOS's
 *  default file system ignore it). */
export function pathKey(p: string, caseless = defaultCaseless()): string {
  let k = p.replace(/\\/g, "/").replace(/\/+$/, "");
  if (caseless) {
    k = k.toLowerCase();
  }
  return k;
}

let platform = "";

/** Tells the helpers which platform the app runs on. */
export function setPlatform(p: string): void {
  platform = p;
}

function defaultCaseless(): boolean {
  return platform === "windows" || platform === "darwin";
}

/** The last part of a path. */
export function baseName(p: string): string {
  const parts = p.replace(/\\/g, "/").replace(/\/+$/, "").split("/");
  return parts[parts.length - 1] || p;
}

/** Joins a root with a relative path using the root's separator. */
export function joinPath(root: string, rel: string): string {
  const sep = root.includes("\\") && !root.includes("/") ? "\\" : "/";
  const r = root.replace(/[\\/]+$/, "");
  return r + sep + rel.split("/").join(sep);
}

/**
 * Parses "path" or "path:line" from a review finding into a relative path
 * and line, refusing absolute paths and paths that leave the repository.
 */
export function parseLocation(loc: string): { rel: string; line: number } {
  const m = /^(.*?)(?::(\d+))?$/.exec(loc.trim());
  const rel = (m?.[1] ?? "").replace(/\\/g, "/");
  const line = Math.max(1, Number(m?.[2] ?? 1));
  if (!rel || rel.startsWith("/") || /^[a-zA-Z]:/.test(rel) || rel.split("/").includes("..")) {
    throw new Error(`not a file in the repository: ${loc}`);
  }
  return { rel, line };
}
