// @mentions in messages to a run's agents, shared by the run dashboard's
// composer and the extension's tests. "@developer" addresses an agent by name,
// "@reviewer" every agent with that role (unless an agent has that name),
// "@all" everyone, and a unique prefix such as "@dev" works too. References
// that name files ("@docs/spec.md", @"a b.txt") are not mentions: crew
// attaches those files, by the same rules as internal/docref.
// @ts-check
(function (root) {
  const STOP = "\"'<>|,;()[]{}`";
  const ALL = ["all", "everyone"];

  /** @param {string} c */
  const space = (c) => /\s/.test(c);

  /** Whether an @reference clearly names a file (docref.pathLike). @param {string} p */
  function pathLike(p) {
    if (/[\\/]/.test(p) || p.startsWith("~")) {
      return true;
    }
    const dot = p.lastIndexOf(".");
    if (dot <= 0) {
      return false;
    }
    const ext = p.slice(dot);
    return ext.length >= 2 && ext.length <= 10 && /\p{L}/u.test(ext.slice(1));
  }

  /**
   * The @references in text, as crew finds them: an @ at the start or after
   * whitespace or an opening bracket (so e-mail addresses are not references).
   * @param {string} text
   * @returns {{ref: string, start: number, end: number, path: boolean}[]}
   */
  function tokens(text) {
    const out = [];
    for (let i = 0; i < text.length; i++) {
      if (text[i] !== "@" || (i > 0 && !space(text[i - 1]) && !"([{<".includes(text[i - 1]))) {
        continue;
      }
      const start = i;
      let j = i + 1;
      if (text[j] === '"') {
        const end = text.indexOf('"', j + 1);
        if (end < 0) {
          continue;
        }
        const p = text.slice(j + 1, end);
        i = end;
        if (p.trim()) {
          out.push({ ref: p, start, end: end + 1, path: true });
        }
        continue;
      }
      while (j < text.length && !space(text[j]) && !STOP.includes(text[j])) {
        j++;
      }
      const p = text.slice(i + 1, j).replace(/[.:!?]+$/, "");
      i = j - 1;
      if (p && p !== "@") {
        out.push({ ref: p, start, end: start + 1 + p.length, path: pathLike(p) });
      }
    }
    return out;
  }

  /**
   * The agents a mention addresses; none when it is unknown or ambiguous.
   * @template {{name: string, role: string}} A
   * @param {string} ref @param {A[]} agents @returns {A[]}
   */
  function match(ref, agents) {
    const r = ref.toLowerCase();
    const named = agents.filter((a) => a.name.toLowerCase() === r);
    if (named.length) {
      return named;
    }
    if (ALL.includes(r)) {
      return agents.slice();
    }
    const role = agents.filter((a) => a.role.toLowerCase() === r);
    if (role.length || r.length < 2) {
      return role;
    }
    const byName = agents.filter((a) => a.name.toLowerCase().startsWith(r));
    if (byName.length === 1) {
      return byName;
    }
    const roles = [...new Set(agents.filter((a) => a.role.toLowerCase().startsWith(r)).map((a) => a.role))];
    return roles.length === 1 ? agents.filter((a) => a.role === roles[0]) : [];
  }

  /**
   * Who a message goes to: the agents it mentions, in order. Mentions that
   * match no agent are listed in unknown (crew attaches a file by that name
   * if there is one).
   * @param {string} text @param {{name: string, role: string}[]} agents
   */
  function resolve(text, agents) {
    /** @type {string[]} */
    const to = [];
    /** @type {string[]} */
    const unknown = [];
    for (const t of tokens(text)) {
      if (t.path) {
        continue;
      }
      const hit = match(t.ref, agents);
      if (hit.length === 0 && !unknown.includes(t.ref)) {
        unknown.push(t.ref);
      }
      for (const a of hit) {
        if (!to.includes(a.name)) {
          to.push(a.name);
        }
      }
    }
    return { to, unknown };
  }

  /**
   * The @reference being typed at the caret, for suggestions.
   * @param {string} text @param {number} caret
   * @returns {{start: number, end: number, query: string} | null}
   */
  function activeToken(text, caret) {
    let i = caret - 1;
    while (i >= 0 && text[i] !== "@" && !space(text[i]) && !STOP.includes(text[i])) {
      i--;
    }
    if (i < 0 || text[i] !== "@" || (i > 0 && !space(text[i - 1]) && !"([{<".includes(text[i - 1]))) {
      return null;
    }
    let end = caret;
    while (end < text.length && !space(text[end]) && !STOP.includes(text[end])) {
      end++;
    }
    return { start: i, end, query: text.slice(i + 1, caret) };
  }

  /**
   * Mention suggestions for what follows "@": agents, then roles shared by
   * several agents, then everyone.
   * @param {string} query @param {{name: string, role: string}[]} agents
   * @returns {{insert: string, kind: "agent" | "role" | "all", name?: string, role?: string, count?: number}[]}
   */
  function suggest(query, agents) {
    const q = query.toLowerCase();
    /** @param {string} s */
    const score = (s) => (s === q ? 0 : s.startsWith(q) ? 1 : s.includes(q) ? 2 : 9);
    /** @type {{insert: string, kind: "agent" | "role" | "all", name?: string, role?: string, count?: number}[]} */
    const out = [];
    const ranked = agents
      .map((a, i) => ({ a, i, s: Math.min(score(a.name.toLowerCase()), score(a.role.toLowerCase()) + 0.5) }))
      .filter((x) => x.s < 9)
      .sort((x, y) => x.s - y.s || x.i - y.i);
    for (const { a } of ranked) {
      out.push({ insert: a.name, kind: "agent", name: a.name, role: a.role });
    }
    for (const role of [...new Set(agents.map((a) => a.role))]) {
      const count = agents.filter((a) => a.role === role).length;
      if (count > 1 && score(role.toLowerCase()) < 9 && !agents.some((a) => a.name.toLowerCase() === role.toLowerCase())) {
        out.push({ insert: role, kind: "role", role, count });
      }
    }
    if (agents.length > 1 && "all".startsWith(q)) {
      out.push({ insert: "all", kind: "all", count: agents.length });
    }
    return out;
  }

  /** How a file is written as a reference. @param {string} path */
  function fileRef(path) {
    return /[\s"'<>|,;()[\]{}`]/.test(path) ? `@"${path}"` : `@${path}`;
  }

  const api = { tokens, pathLike, match, resolve, activeToken, suggest, fileRef };
  // @ts-ignore: CommonJS for the extension's tests, a global in the webview.
  if (typeof module === "object" && module.exports) {
    // @ts-ignore
    module.exports = api;
  } else {
    root.crewMentions = api;
  }
})(/** @type {any} */ (typeof self !== "undefined" ? self : globalThis));
