import assert from "node:assert/strict";
import { test } from "node:test";
import { checksumFor, isNewer, parseVersion, vsixOf, type Release } from "../releases";

test("versions compare by number, and other text is not a version", () => {
  assert.deepEqual(parseVersion("v1.2.3"), [1, 2, 3]);
  assert.deepEqual(parseVersion("1.2.3-rc1"), [1, 2, 3]);
  assert.equal(parseVersion("dev"), undefined);
  assert.equal(parseVersion("1.2"), undefined);
  assert.ok(isNewer("0.4.0", "0.3.4"));
  assert.ok(isNewer("0.10.0", "0.9.9"));
  assert.ok(!isNewer("0.4.0", "0.4.0"));
  assert.ok(!isNewer("0.3.9", "0.4.0"));
  assert.ok(!isNewer("dev", "0.1.0"));
});

test("a release's extension and its checksum", () => {
  const rel: Release = {
    tag_name: "v0.4.0",
    html_url: "https://github.com/o/r/releases/tag/v0.4.0",
    assets: [
      { name: "crew-desktop-0.4.0-windows-amd64.zip", browser_download_url: "u1", size: 1 },
      { name: "crew-vscode-0.4.0.vsix", browser_download_url: "u2", size: 2 },
    ],
  };
  assert.equal(vsixOf(rel)?.version, "0.4.0");
  assert.equal(vsixOf(rel)?.asset.browser_download_url, "u2");
  assert.equal(vsixOf({ ...rel, assets: rel.assets.slice(0, 1) }), undefined);

  const a = "a".repeat(64);
  const b = "B".repeat(64);
  const sums = `${a}  crew-vscode-0.4.0.vsix\r\n${b} *crew_0.4.0_amd64.deb\nshort  other\n`;
  assert.equal(checksumFor(sums, "crew-vscode-0.4.0.vsix"), a);
  assert.equal(checksumFor(sums, "crew_0.4.0_amd64.deb"), "b".repeat(64), "sha256sum's binary-mode lines count too");
  assert.equal(checksumFor(sums, "other"), undefined);
  assert.equal(checksumFor(sums, "missing"), undefined);
});
