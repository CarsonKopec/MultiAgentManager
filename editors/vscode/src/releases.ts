// crew's GitHub releases, as the extension reads them: which release is
// newest, the extension file it carries, and the file's published SHA-256.
// No VS Code API here, so the tests can load it.

/** The repository crew is released from. */
export const RELEASE_REPO = "CarsonKopec/MultiAgentManager";

export interface ReleaseAsset {
  name: string;
  browser_download_url: string;
  size: number;
}

export interface Release {
  tag_name: string;
  html_url: string;
  body?: string;
  assets: ReleaseAsset[];
}

/** 1.2.3 (or v1.2.3, ignoring a -suffix) as numbers; undefined if it is not one. */
export function parseVersion(v: string): [number, number, number] | undefined {
  const m = /^v?(\d+)\.(\d+)\.(\d+)(?:[-+].*)?$/.exec(v.trim());
  return m ? [Number(m[1]), Number(m[2]), Number(m[3])] : undefined;
}

/** Whether version a is newer than b; false when either is not a version. */
export function isNewer(a: string, b: string): boolean {
  const x = parseVersion(a);
  const y = parseVersion(b);
  if (!x || !y) {
    return false;
  }
  for (let i = 0; i < 3; i++) {
    if (x[i] !== y[i]) {
      return x[i] > y[i];
    }
  }
  return false;
}

/** The release's extension (crew-vscode-1.2.3.vsix) and its version. */
export function vsixOf(rel: Release): { asset: ReleaseAsset; version: string } | undefined {
  for (const asset of rel.assets) {
    const m = /^crew-vscode-(\d+\.\d+\.\d+)\.vsix$/.exec(asset.name);
    if (m) {
      return { asset, version: m[1] };
    }
  }
  return undefined;
}

/** A file's SHA-256 in sha256sum's output (SHA256SUMS). */
export function checksumFor(sums: string, name: string): string | undefined {
  for (const line of sums.split(/\r?\n/)) {
    const f = line.trim().split(/\s+/);
    if (f.length === 2 && f[1].replace(/^\*/, "") === name && /^[0-9a-f]{64}$/i.test(f[0])) {
      return f[0].toLowerCase();
    }
  }
  return undefined;
}
