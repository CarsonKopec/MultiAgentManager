import assert from "node:assert/strict";
import { test } from "node:test";

interface A {
  name: string;
  role: string;
}

// The composer's parser is a plain script shared with the webview.
// eslint-disable-next-line @typescript-eslint/no-require-imports
const M = require("../../media/mentions.js") as {
  tokens(text: string): { ref: string; start: number; end: number; path: boolean }[];
  resolve(text: string, agents: A[]): { to: string[]; unknown: string[] };
  activeToken(text: string, caret: number): { start: number; end: number; query: string } | null;
  suggest(query: string, agents: A[]): { insert: string; kind: string; count?: number }[];
  fileRef(path: string): string;
};

const team: A[] = [
  { name: "planner", role: "planner" },
  { name: "developer", role: "developer" },
  { name: "rev-claude", role: "reviewer" },
  { name: "rev-codex", role: "reviewer" },
];

test("references follow crew's @path rules", () => {
  assert.deepEqual(
    M.tokens(`@developer see @docs/spec.md, (@"my notes.txt") and mail a@b.c; @dev!`).map((t) => [t.ref, t.path]),
    [
      ["developer", false],
      ["docs/spec.md", true],
      ["my notes.txt", true],
      ["dev", false],
    ],
  );
  const [t] = M.tokens("hi @planner: go");
  assert.deepEqual([t.start, t.end], [3, 11], "trailing punctuation is not part of the name");
  assert.deepEqual(M.tokens("@ @@ @1.2"), [{ ref: "1.2", start: 5, end: 9, path: false }]);
});

test("mentions address agents by name, role, prefix or everyone", () => {
  assert.deepEqual(M.resolve("@developer please fix", team), { to: ["developer"], unknown: [] });
  assert.deepEqual(M.resolve("@reviewer take a look", team).to, ["rev-claude", "rev-codex"], "a role reaches every agent in it");
  assert.deepEqual(M.resolve("@Dev and @PLANNER", team).to, ["developer", "planner"], "case does not matter, order is kept");
  assert.deepEqual(M.resolve("@rev-codex only", team).to, ["rev-codex"]);
  assert.deepEqual(M.resolve("@rev", team).to, ["rev-claude", "rev-codex"], "a prefix of one role");
  assert.deepEqual(M.resolve("@all heads up", team).to, team.map((a) => a.name));
  assert.deepEqual(M.resolve("@p @developer @developer", team).to, ["developer"], "one letter is too short to guess from");
  assert.deepEqual(M.resolve("@Makefile and @docs/spec.md for @developer", team), { to: ["developer"], unknown: ["Makefile"] }, "files are not mentions");
  assert.deepEqual(M.resolve("no one", team), { to: [], unknown: [] });
  // A name wins over a role of the same name.
  const named = [...team, { name: "reviewer", role: "reviewer" }];
  assert.deepEqual(M.resolve("@reviewer", named).to, ["reviewer"]);
});

test("suggestions for the reference being typed", () => {
  assert.equal(M.activeToken("ask @dev", 8)?.query, "dev");
  assert.deepEqual(M.activeToken("ask @dev now", 6), { start: 4, end: 8, query: "d" }, "the whole token is replaced");
  assert.equal(M.activeToken("mail a@b", 8), null);
  assert.equal(M.activeToken("ask @dev now", 12), null);
  assert.equal(M.activeToken("@", 1)?.query, "");

  assert.deepEqual(
    M.suggest("", team).map((s) => s.insert),
    ["planner", "developer", "rev-claude", "rev-codex", "reviewer", "all"],
  );
  assert.deepEqual(
    M.suggest("rev", team).map((s) => [s.insert, s.kind]),
    [
      ["rev-claude", "agent"],
      ["rev-codex", "agent"],
      ["reviewer", "role"],
    ],
  );
  assert.deepEqual(
    M.suggest("dev", team).map((s) => s.insert),
    ["developer"],
  );
  assert.deepEqual(M.suggest("zzz", team), []);
  assert.equal(M.fileRef("docs/spec.md"), "@docs/spec.md");
  assert.equal(M.fileRef("docs/my notes.md"), '@"docs/my notes.md"');
});
