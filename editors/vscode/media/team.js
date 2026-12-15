// The team settings page's script: tracks unsaved edits, validates them,
// and sends them to the extension, which writes them with `crew api set_team`.
// @ts-check
(function () {
  // eslint-disable-next-line no-undef
  const vscode = acquireVsCodeApi();
  const main = /** @type {HTMLElement} */ (document.getElementById("main"));
  const banner = /** @type {HTMLElement} */ (document.getElementById("banner"));
  const bar = /** @type {HTMLElement} */ (document.getElementById("savebar"));
  const count = /** @type {HTMLElement} */ (document.getElementById("dirty-count"));
  const saveBtn = /** @type {HTMLButtonElement} */ (document.getElementById("save"));
  const toast = /** @type {HTMLElement} */ (document.getElementById("toast"));

  /** @type {{effort?: Record<string, string[]>}} */
  let choices = {};
  let hash = "";
  let saving = false;
  let filter = "";
  /** @type {Map<HTMLElement, {value: unknown, reset?: boolean, auto?: boolean}>} */
  const dirty = new Map();
  /** @type {{open?: string[]}} */
  const saved = vscode.getState() || {};
  /** The agents whose cards are open; they stay open when the page renders again. */
  const openAgents = new Set(Array.isArray(saved.open) ? saved.open : []);
  /** @type {Set<string> | undefined} The agents of the last render, to spot a new one. */
  let knownAgents;

  /** @returns {HTMLElement[]} */
  function fields(root = main) {
    return Array.from(root.querySelectorAll(".field"));
  }

  /** @param {HTMLElement} f @returns {any} */
  function inputOf(f) {
    return f.querySelector("input, select, textarea");
  }

  /** A limit field's No limit box, if it has one. @param {HTMLElement} f @returns {HTMLInputElement | null} */
  function noLimitOf(f) {
    return f.querySelector("input[data-nolimit]");
  }

  /** @param {HTMLElement} f */
  function pathOf(f) {
    return /** @type {string[]} */ (JSON.parse(f.dataset.path || "[]"));
  }

  // ---- model picker ----

  const OTHER_MODEL = "__other";

  /** A backend's model options, kept in the page's #model-catalog. @param {string} backend */
  function modelTemplate(backend) {
    const all = /** @type {HTMLTemplateElement[]} */ (Array.from(document.querySelectorAll("#model-catalog template")));
    return all.find((t) => t.dataset.backend === backend);
  }

  /**
   * Fills a model field with its backend's list. A name not in the list stays
   * under Other…, unless the backend changed: another backend's model would
   * not run, so the field goes back to the default.
   * @param {HTMLElement} f @param {string} backend @param {boolean} [switched]
   */
  function fillModels(f, backend, switched) {
    const sel = /** @type {HTMLSelectElement | null} */ (f.querySelector("select[data-model-select]"));
    const other = /** @type {HTMLInputElement | null} */ (f.querySelector("input.model-other"));
    const tpl = modelTemplate(backend);
    if (!sel || !other || !tpl) {
      return;
    }
    const cur = /** @type {string | null} */ (read(f)) ?? "";
    sel.textContent = "";
    for (const o of Array.from(tpl.content.querySelectorAll("option"))) {
      sel.add(/** @type {HTMLOptionElement} */ (o.cloneNode(true)));
    }
    const known = cur === "" || Array.from(sel.options).some((o) => o.value === cur && o.value !== OTHER_MODEL);
    if (!known && switched) {
      sel.value = "";
      other.value = "";
    } else {
      sel.value = known ? cur : OTHER_MODEL;
      other.value = known ? "" : cur;
    }
    const src = f.querySelector("[data-model-source]");
    if (src) {
      src.innerHTML = tpl.dataset.source || "";
    }
    showModel(f);
  }

  /** Shows the chosen model's spec, and the name box for Other…. @param {HTMLElement} f */
  function showModel(f) {
    const sel = /** @type {HTMLSelectElement | null} */ (f.querySelector("select[data-model-select]"));
    const other = f.querySelector("input.model-other");
    const spec = f.querySelector("[data-model-spec]");
    if (!sel || !other || !spec) {
      return;
    }
    other.classList.toggle("hidden", sel.value !== OTHER_MODEL);
    const opt = sel.selectedOptions[0];
    spec.innerHTML = opt ? opt.dataset.spec || "" : "";
  }

  /** The team part a card's agent plays, for the model specs' "Suits" marks. @param {HTMLElement} card */
  function applyFitRole(card) {
    const size = fields(card).find((f) => pathOf(f).slice(-1)[0] === "size");
    if (size && card.dataset.fitRole && ["worker", "small"].includes(card.dataset.fitRole)) {
      card.dataset.fitRole = read(size) === "small" ? "small" : "worker";
    }
  }

  function initModels() {
    for (const f of fields()) {
      if (f.dataset.kind === "model") {
        showModel(f);
      }
    }
  }

  /** The field's value as it would be written; null removes the key. @param {HTMLElement} f */
  function read(f) {
    const el = inputOf(f);
    switch (f.dataset.kind) {
      case "model": {
        const sel = /** @type {HTMLSelectElement} */ (f.querySelector("select[data-model-select]"));
        if (sel.value !== OTHER_MODEL) {
          return sel.value === "" ? null : sel.value;
        }
        const t = /** @type {HTMLInputElement} */ (f.querySelector("input.model-other")).value.trim();
        return t === "" ? null : t;
      }
      case "bool":
        return el.checked;
      case "int":
      case "number": {
        // No limit: unlimited in the file, or no value for a cost.
        const off = noLimitOf(f);
        if (off && off.checked) {
          return f.dataset.kind === "int" ? "unlimited" : null;
        }
        const t = el.value.trim();
        return t === "" ? null : Number(t);
      }
      case "list": {
        const lines = el.value
          .split(/\r?\n/)
          .map((/** @type {string} */ s) => s.trim())
          .filter(Boolean);
        return lines.length ? lines : null;
      }
      case "textarea": {
        const t = el.value.replace(/\s+$/, "");
        return t === "" ? null : t;
      }
      case "map": {
        const sep = (f.dataset.sep || "=").trim();
        /** @type {Record<string, string>} */
        const m = {};
        for (const line of el.value.split(/\r?\n/)) {
          const i = line.indexOf(sep);
          if (line.trim() && i > 0) {
            m[line.slice(0, i).trim()] = line.slice(i + sep.length).trim();
          }
        }
        /** @type {Record<string, string>} */
        const sorted = {};
        for (const k of Object.keys(m).sort()) {
          sorted[k] = m[k];
        }
        return Object.keys(sorted).length ? sorted : null;
      }
    }
    const t = el.value.trim();
    return t === "" ? null : t;
  }

  /** @param {HTMLElement} f @param {unknown} v */
  function problem(f, v) {
    const kind = f.dataset.kind;
    if (kind === "map") {
      const sep = (f.dataset.sep || "=").trim();
      const bad = inputOf(f)
        .value.split(/\r?\n/)
        .find((/** @type {string} */ l) => l.trim() && l.indexOf(sep) <= 0);
      if (bad) {
        return `Write each line as name${sep === "=" ? "=" : ": "}value (“${bad.trim().slice(0, 40)}”).`;
      }
    }
    if (f.dataset.ref !== undefined && typeof v === "string" && !/\$\{[A-Za-z_][A-Za-z0-9_]*\}/.test(v)) {
      return "Reference an environment variable, such as ${JENKINS_API_TOKEN}, not the secret itself.";
    }
    if ((kind === "int" || kind === "number") && typeof v === "number") {
      const n = /** @type {number} */ (v);
      if (!Number.isFinite(n)) {
        return "Enter a number.";
      }
      if (kind === "int" && !Number.isInteger(n)) {
        return "Enter a whole number.";
      }
      if (f.dataset.min !== undefined && n < Number(f.dataset.min)) {
        return `Enter ${f.dataset.min} or more, or leave it empty for the default.`;
      }
    }
    return "";
  }

  /** @param {HTMLElement} f */
  function removed(f) {
    return !!f.closest(".removable.removed");
  }

  /** @param {HTMLElement} f */
  function blocking(f) {
    return f.classList.contains("invalid") && !f.classList.contains("hidden") && !removed(f);
  }

  /** @param {HTMLElement} f */
  function update(f) {
    if (f.dataset.kind === "model") {
      showModel(f);
    }
    if (f.classList.contains("reset") || removed(f)) {
      return;
    }
    const off = noLimitOf(f);
    if (off) {
      inputOf(f).disabled = off.checked;
    }
    const v = read(f);
    const err = problem(f, v);
    f.classList.toggle("invalid", !!err);
    const et = f.querySelector(".error-text");
    if (et) {
      et.textContent = err;
    }
    // A pasted secret where a ${NAME} reference belongs: offer to keep it in
    // crew's keychain instead.
    const fix = f.querySelector("[data-ref-fix]");
    if (fix) {
      fix.classList.toggle("hidden", !(err && typeof v === "string" && !v.includes("${")));
    }
    if (JSON.stringify(v) === f.dataset.orig) {
      dirty.delete(f);
    } else {
      dirty.set(f, { value: v });
    }
    f.classList.toggle("dirty", dirty.has(f));
    if (f.dataset.kind === "bool") {
      const t = f.querySelector(".switch-text");
      if (t) {
        t.textContent = v ? "on" : "off";
      }
    }
    refreshBar();
  }

  /** @param {HTMLElement} f @param {boolean} on @param {boolean} [auto] */
  function setReset(f, on, auto) {
    /** @type {(HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement)[]} */
    const els = Array.from(f.querySelectorAll("input, select, textarea"));
    if (on) {
      dirty.set(f, { value: null, reset: true, auto: !!auto });
      f.classList.add("reset", "dirty");
      f.classList.remove("invalid");
      els.forEach((el) => (el.disabled = true));
    } else {
      dirty.delete(f);
      f.classList.remove("reset", "dirty");
      els.forEach((el) => (el.disabled = false));
      update(f);
    }
    refreshBar();
  }

  /** Shows the fields that apply to an agent's backend. @param {HTMLElement} card */
  function applyBackend(card) {
    const bf = fields(card).find((f) => pathOf(f).slice(-1)[0] === "backend");
    if (!bf) {
      return;
    }
    const backend = /** @type {string} */ (read(bf) ?? "");
    for (const f of fields(card)) {
      const only = f.dataset.only ? f.dataset.only.split(",") : null;
      const not = f.dataset.not ? f.dataset.not.split(",") : null;
      const hide = !!((only && !only.includes(backend)) || (not && not.includes(backend)));
      f.classList.toggle("hidden", hide);
      const st = dirty.get(f);
      // A value set for another backend would make the team invalid.
      if (hide && f.querySelector("[data-reset]") && !(st && st.reset)) {
        setReset(f, true, true);
      } else if (!hide && st && st.reset && st.auto) {
        setReset(f, false);
      }
      if (f.dataset.kind === "model" && !hide && !f.classList.contains("reset")) {
        fillModels(f, backend, true);
        update(f);
      }
      if (f.dataset.effort !== undefined && !hide && !f.classList.contains("reset")) {
        const sel = /** @type {HTMLSelectElement} */ (inputOf(f));
        const cur = sel.value;
        const list = (choices.effort && choices.effort[backend]) || [];
        sel.textContent = "";
        sel.add(new Option("default", ""));
        for (const c of list) {
          sel.add(new Option(c, c));
        }
        sel.value = list.includes(cur) ? cur : "";
        update(f);
      }
    }
  }

  // ---- agent cards ----

  /** Opens or closes an agent's card. @param {HTMLElement} card @param {boolean} on */
  function setOpen(card, on) {
    card.classList.toggle("open", on);
    card.querySelector("[data-toggle]")?.setAttribute("aria-expanded", String(on));
    const name = card.dataset.agent || "";
    if (on) {
      openAgents.add(name);
    } else {
      openAgents.delete(name);
    }
    vscode.setState({ ...(vscode.getState() || {}), open: Array.from(openAgents) });
  }

  /** Opens the closed card an element is in, so it can be seen. @param {Element} el */
  function reveal(el) {
    const card = el.closest(".agent-card.collapsible");
    if (card instanceof HTMLElement && !card.classList.contains("open")) {
      setOpen(card, true);
    }
  }

  /**
   * Opens the cards that were open, and a newly added agent's card, which it
   * shows. @returns {void}
   */
  function initAgents() {
    const cards = /** @type {HTMLElement[]} */ (Array.from(main.querySelectorAll(".agent-card.collapsible")));
    const names = cards.map((c) => c.dataset.agent || "");
    const added = knownAgents ? names.filter((n) => !knownAgents?.has(n)) : [];
    knownAgents = new Set(names);
    for (const card of cards) {
      const name = card.dataset.agent || "";
      card.classList.toggle("open", openAgents.has(name) || added.includes(name));
      card.querySelector("[data-toggle]")?.setAttribute("aria-expanded", String(card.classList.contains("open")));
    }
    const fresh = cards.find((c) => added.includes(c.dataset.agent || ""));
    if (fresh) {
      setOpen(fresh, true);
      fresh.scrollIntoView({ block: "start" });
      fresh.classList.remove("flash");
      void fresh.offsetWidth;
      fresh.classList.add("flash");
    }
  }

  /** The value of a card's field, by the last part of its path. @param {HTMLElement} card @param {string} key */
  function cardValue(card, key) {
    const f = fields(card).find((x) => pathOf(x).slice(-1)[0] === key);
    if (!f || f.classList.contains("hidden") || f.classList.contains("reset")) {
      return "";
    }
    const v = read(f);
    return typeof v === "string" ? v : "";
  }

  /** Keeps a card's head (what the agent is and runs on) in step with its fields. @param {HTMLElement} card */
  function refreshHead(card) {
    const summary = card.querySelector(".agent-summary");
    if (summary) {
      const effort = cardValue(card, "effort");
      summary.textContent = [cardValue(card, "backend"), cardValue(card, "model") || "default model", effort ? `${effort} effort` : ""].filter(Boolean).join(" · ");
    }
    const kind = card.querySelector(".agent-kind");
    const size = fields(card).find((x) => pathOf(x).slice(-1)[0] === "size");
    if (kind && size) {
      kind.textContent = `${read(size) === "small" ? "small" : "large"} worker`;
    }
  }

  // ---- section links ----

  /** Marks the section link of the section at the top of the window. */
  function spy() {
    const links = /** @type {HTMLElement[]} */ (Array.from(main.querySelectorAll(".settings-nav .navlink")));
    if (!links.length) {
      return;
    }
    const secs = /** @type {HTMLElement[]} */ (Array.from(main.querySelectorAll(".card.settings"))).filter((x) => !x.classList.contains("filtered"));
    let cur = secs[0];
    const atEnd = window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 4;
    for (const sec of secs) {
      if (sec.getBoundingClientRect().top <= 140) {
        cur = sec;
      }
    }
    if (atEnd && secs.length) {
      cur = secs[secs.length - 1];
    }
    for (const l of links) {
      const on = !!cur && l.dataset.jump === cur.id;
      l.classList.toggle("current", on);
      if (on) {
        l.setAttribute("aria-current", "true");
      } else {
        l.removeAttribute("aria-current");
      }
    }
  }

  let spyQueued = false;
  window.addEventListener(
    "scroll",
    () => {
      if (!spyQueued) {
        spyQueued = true;
        requestAnimationFrame(() => {
          spyQueued = false;
          spy();
        });
      }
    },
    { passive: true },
  );

  function refreshBar() {
    const n = dirty.size;
    bar.classList.toggle("show", n > 0);
    count.textContent = `${n} unsaved change${n === 1 ? "" : "s"}`;
    const bad = fields().some(blocking);
    saveBtn.disabled = saving || bad;
    saveBtn.textContent = saving ? "Saving…" : "Save";
  }

  /** The unsaved changes, or undefined after pointing at an invalid value. */
  function collect() {
    const bad = fields().find(blocking);
    if (bad) {
      reveal(bad);
      bad.scrollIntoView({ block: "center" });
      inputOf(bad).focus();
      return undefined;
    }
    const changes = [];
    for (const [f, st] of dirty) {
      if (!f.classList.contains("removable") && removed(f)) {
        continue;
      }
      changes.push({ path: pathOf(f), value: st.value });
    }
    return changes;
  }

  function save() {
    if (saving || dirty.size === 0) {
      return;
    }
    const changes = collect();
    if (!changes) {
      return;
    }
    saving = true;
    refreshBar();
    vscode.postMessage({ cmd: "save", changes, hash });
  }

  /** Marks a server or agent for removal, or takes the mark back. @param {HTMLElement} card */
  function toggleRemoved(card) {
    const on = !card.classList.contains("removed");
    card.classList.toggle("removed", on);
    if (on) {
      dirty.set(card, { value: null });
      for (const f of fields(card)) {
        dirty.delete(f);
        f.classList.remove("dirty", "invalid");
      }
    } else {
      dirty.delete(card);
      for (const f of fields(card)) {
        if (f.classList.contains("reset")) {
          dirty.set(f, { value: null, reset: true });
          f.classList.add("dirty");
        } else {
          update(f);
        }
      }
    }
    const b = card.querySelector("[data-remove]");
    if (b) {
      b.textContent = on ? "Keep" : "Remove";
    }
    refreshBar();
  }

  function discard() {
    vscode.postMessage({ cmd: "reload" });
  }

  /** @param {string} text @param {"bad"|"warn"|"good"} tone @param {{label: string, cmd: string}} [action] */
  function showBanner(text, tone, action) {
    banner.textContent = "";
    banner.className = `banner tone-${tone}`;
    const t = document.createElement("div");
    t.className = "text";
    t.textContent = text;
    banner.append(t);
    if (action) {
      const b = document.createElement("button");
      b.className = "btn secondary small";
      b.textContent = action.label;
      b.addEventListener("click", () => vscode.postMessage({ cmd: action.cmd }));
      banner.append(b);
    }
    const x = document.createElement("button");
    x.className = "icon-btn";
    x.title = "Dismiss";
    x.textContent = "✕";
    x.addEventListener("click", hideBanner);
    banner.append(x);
    banner.classList.remove("hidden");
    banner.scrollIntoView({ block: "nearest" });
  }

  function hideBanner() {
    banner.classList.add("hidden");
  }

  function applyFilter() {
    const q = filter.trim().toLowerCase();
    main.classList.toggle("filtering", !!q);
    let any = false;
    for (const f of fields()) {
      const hit = !q || (f.dataset.search || "").includes(q);
      f.classList.toggle("filtered", !hit);
      any ||= hit && !f.classList.contains("hidden");
    }
    for (const box of Array.from(main.querySelectorAll(".agent-card, .card.settings"))) {
      const shown = fields(/** @type {HTMLElement} */ (box)).some((f) => !f.classList.contains("filtered") && !f.classList.contains("hidden"));
      box.classList.toggle("filtered", !!q && !shown);
    }
    main.querySelector(".none-match")?.classList.toggle("hidden", any || !q);
    spy();
  }

  /** @type {string} A section asked for before the page had rendered. */
  let pendingJump = "";

  /**
   * Shows a section, clearing a filter that would hide it. Asked for by the
   * extension (a link in VS Code's Settings), it also puts the cursor in the
   * section's first field; from the tabs it scrolls smoothly.
   * @param {string} id @param {boolean} [fromTab]
   */
  function jumpTo(id, fromTab = false) {
    const sec = id ? document.getElementById(id) : null;
    if (!sec) {
      pendingJump = id;
      return;
    }
    pendingJump = "";
    if (filter) {
      filter = "";
      const fi = /** @type {HTMLInputElement | null} */ (document.getElementById("filter"));
      if (fi) {
        fi.value = "";
      }
      applyFilter();
    }
    sec.scrollIntoView({ block: "start", behavior: fromTab ? "smooth" : "auto" });
    sec.classList.remove("flash");
    void sec.offsetWidth;
    sec.classList.add("flash");
    const first = fromTab ? null : sec.querySelector(".field:not(.hidden) input, .field:not(.hidden) select, .field:not(.hidden) textarea");
    if (first instanceof HTMLElement) {
      first.focus({ preventScroll: true });
    }
  }

  window.addEventListener("message", (e) => {
    const m = e.data;
    if (!m) {
      return;
    }
    switch (m.type) {
      case "render":
        main.innerHTML = m.html;
        hash = m.hash || "";
        choices = m.choices || {};
        saving = false;
        dirty.clear();
        if (!m.keepBanner) {
          hideBanner();
        }
        {
          const fi = /** @type {HTMLInputElement | null} */ (document.getElementById("filter"));
          if (fi) {
            fi.value = filter;
          }
        }
        initModels();
        initAgents();
        applyFilter();
        refreshBar();
        if (pendingJump) {
          jumpTo(pendingJump);
        }
        break;
      case "models": {
        // Fresh model lists: each picker keeps its value, so nothing turns
        // into an unsaved change.
        const old = document.getElementById("model-catalog");
        if (old && typeof m.html === "string") {
          old.outerHTML = m.html;
          for (const card of /** @type {HTMLElement[]} */ (Array.from(main.querySelectorAll(".agent-card[data-agent]")))) {
            const bf = fields(card).find((f) => pathOf(f).slice(-1)[0] === "backend");
            const mf = fields(card).find((f) => f.dataset.kind === "model");
            if (bf && mf && !mf.classList.contains("hidden") && !mf.classList.contains("reset")) {
              fillModels(mf, /** @type {string} */ (read(bf) ?? ""));
              update(mf);
            }
          }
        }
        break;
      }
      case "jump":
        jumpTo(m.section || "");
        break;
      case "saved":
        toast.textContent = m.text || "Saved";
        toast.classList.add("show");
        setTimeout(() => toast.classList.remove("show"), 1800);
        break;
      case "error":
        saving = false;
        refreshBar();
        showBanner(m.text, "bad", m.reload ? { label: "Reload", cmd: "reload" } : undefined);
        break;
      case "env": {
        // The Environment section alone, after a key changed: unsaved edits
        // elsewhere on the page stay.
        const old = document.getElementById("env");
        if (old && typeof m.html === "string") {
          old.outerHTML = m.html;
          applyFilter();
        }
        // The servers' "reads NAME ✓ / (not set)" marks.
        /** @type {string[]} */
        const set = Array.isArray(m.set) ? m.set : [];
        for (const el of Array.from(main.querySelectorAll("[data-env-ref]"))) {
          const on = set.includes((/** @type {HTMLElement} */ (el).dataset.envRef || "").toUpperCase());
          el.className = `set-mark tone-${on ? "good" : "warn"}`;
          el.textContent = on ? "✓" : "(not set)";
        }
        break;
      }
      case "useRef": {
        // A secret was saved as a variable: the field now references it.
        const f = fields().find((x) => x.dataset.path === m.path);
        if (f && typeof m.ref === "string") {
          inputOf(f).value = m.ref;
          update(f);
          inputOf(f).focus();
        }
        break;
      }
      case "changed":
        if (dirty.size > 0) {
          showBanner("The team file changed on disk. Reload to see the new values; your unsaved changes here will be lost.", "warn", { label: "Reload", cmd: "reload" });
        } else {
          vscode.postMessage({ cmd: "reload" });
        }
        break;
    }
  });

  main.addEventListener("input", (e) => {
    const t = e.target;
    if (!(t instanceof HTMLElement)) {
      return;
    }
    if (t.id === "filter") {
      filter = /** @type {HTMLInputElement} */ (t).value;
      applyFilter();
      return;
    }
    const f = t.closest(".field");
    if (f instanceof HTMLElement) {
      update(f);
    }
  });

  main.addEventListener("change", (e) => {
    const t = e.target;
    if (!(t instanceof HTMLElement)) {
      return;
    }
    const f = t.closest(".field");
    if (!(f instanceof HTMLElement)) {
      return;
    }
    update(f);
    const card = f.closest(".agent-card");
    if (card instanceof HTMLElement && pathOf(f).slice(-1)[0] === "backend") {
      applyBackend(card);
      applyFilter();
    }
    if (card instanceof HTMLElement && pathOf(f).slice(-1)[0] === "size") {
      applyFitRole(card);
    }
    if (card instanceof HTMLElement && card.classList.contains("collapsible")) {
      refreshHead(card);
    }
  });

  document.addEventListener("click", (e) => {
    const t = e.target instanceof Element ? e.target : null;
    if (!t) {
      return;
    }
    const toggle = t.closest("[data-toggle]");
    if (toggle) {
      e.preventDefault();
      const card = toggle.closest(".agent-card.collapsible");
      if (card instanceof HTMLElement) {
        setOpen(card, !card.classList.contains("open"));
      }
      return;
    }
    const rm = t.closest("[data-remove]");
    if (rm) {
      e.preventDefault();
      const card = rm.closest(".removable");
      if (card instanceof HTMLElement) {
        toggleRemoved(card);
      }
      return;
    }
    const reset = t.closest("[data-reset]");
    if (reset) {
      e.preventDefault();
      const f = reset.closest(".field");
      if (f instanceof HTMLElement) {
        setReset(f, !f.classList.contains("reset"));
      }
      return;
    }
    const fix = t.closest("[data-ref-fix]");
    if (fix) {
      e.preventDefault();
      const f = fix.closest(".field");
      if (f instanceof HTMLElement) {
        const v = read(f);
        if (typeof v === "string") {
          vscode.postMessage({ cmd: "refToEnv", value: v, suggest: f.dataset.suggest || "", path: f.dataset.path || "" });
        }
      }
      return;
    }
    const jump = t.closest("[data-jump]");
    if (jump instanceof HTMLElement) {
      e.preventDefault();
      e.stopPropagation();
      jumpTo(jump.dataset.jump || "", true);
      return;
    }
    const cmd = t.closest("[data-cmd]");
    if (cmd instanceof HTMLElement && main.contains(cmd)) {
      e.preventDefault();
      if (cmd.dataset.cmd === "reload" && dirty.size > 0) {
        showBanner(`Reloading discards ${dirty.size} unsaved change${dirty.size === 1 ? "" : "s"}.`, "warn", { label: "Discard and reload", cmd: "reload" });
        return;
      }
      if (cmd.dataset.cmd === "refreshModels") {
        for (const src of Array.from(main.querySelectorAll("[data-model-source]"))) {
          src.textContent = "Listing this machine's models…";
        }
      }
      if (cmd.dataset.cmd === "globalTools" && dirty.size > 0) {
        showBanner(`Save or discard your ${dirty.size} unsaved change${dirty.size === 1 ? "" : "s"} first.`, "warn");
        return;
      }
      if (cmd.dataset.cmd === "addServer" || cmd.dataset.cmd === "addAgent" || cmd.dataset.cmd === "skipGlobal" || cmd.dataset.cmd === "useGlobal") {
        // Unsaved edits are saved together with the new server or agent.
        const changes = collect();
        if (changes) {
          vscode.postMessage({ cmd: cmd.dataset.cmd, arg: cmd.dataset.arg, changes, hash });
        }
        return;
      }
      vscode.postMessage({ cmd: cmd.dataset.cmd, arg: cmd.dataset.arg });
    }
  });

  saveBtn.addEventListener("click", save);
  document.getElementById("discard")?.addEventListener("click", discard);

  document.addEventListener("keydown", (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s") {
      e.preventDefault();
      save();
    }
  });

  vscode.postMessage({ cmd: "ready" });
})();
