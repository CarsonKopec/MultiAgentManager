// The Build a team page's script: 1, a preset; 2, how many agents of each
// kind; 3, each agent's AI and model. The page's data comes in
// #builder-data; the host builds the team (`crew api build_team`).
// @ts-check
(function () {
  // eslint-disable-next-line no-undef
  const vscode = acquireVsCodeApi();
  const main = /** @type {HTMLElement} */ (document.getElementById("main"));
  const banner = /** @type {HTMLElement} */ (document.getElementById("banner"));
  const OTHER_MODEL = "__other";

  /**
   * @typedef {{id: string, title: string, about: string, backend: string, backends?: string[] | null,
   *   counts: Record<string, number>, defaults: Record<string, Record<string, string>>, efforts?: Record<string, string> | null}} Preset
   * @typedef {{id: string, min: number, max: number, label: string}} Kind
   * @typedef {{preset: string, exists: boolean, presets: Preset[], kinds: Kind[], backends: {id: string, label: string}[]}} Data
   * @typedef {{backend: string, model: string}} Choice
   * @typedef {{preset: string, counts: Record<string, number>, agents: Record<string, Choice[]>}} State
   */

  /** @type {Data | undefined} */
  let data;
  /** @type {State | undefined} */
  let state;
  let building = false;

  /** @param {string} id */
  function presetOf(id) {
    return data?.presets.find((p) => p.id === id);
  }

  /** Whether an agent of a kind may run on a backend under a preset. @param {Preset} p @param {string} backend @param {string} kind */
  function offers(p, backend, kind) {
    if (backend === "coderabbit" && kind !== "reviewer") {
      return false;
    }
    return !(p.backends && p.backends.length && !p.backends.includes(backend));
  }

  /** @param {Preset} p @param {string} kind */
  function startBackend(p, kind) {
    if (offers(p, p.backend, kind)) {
      return p.backend;
    }
    const b = (data?.backends ?? []).find((x) => offers(p, x.id, kind));
    return b ? b.id : p.backend;
  }

  /** The preset's model for a kind on a backend; "" is the backend's own default. @param {Preset} p @param {string} backend @param {string} kind */
  function startModel(p, backend, kind) {
    return (p.defaults[backend] || {})[kind] || "";
  }

  /** @param {string} kind @param {number} i */
  function choiceOf(kind, i) {
    const st = /** @type {State} */ (state);
    const p = /** @type {Preset} */ (presetOf(st.preset));
    const list = (st.agents[kind] = st.agents[kind] || []);
    while (list.length <= i) {
      const backend = startBackend(p, kind);
      list.push({ backend, model: startModel(p, backend, kind) });
    }
    return list[i];
  }

  function save() {
    vscode.setState({ builder: state });
  }

  /** @param {string} id */
  function choosePreset(id) {
    const p = presetOf(id);
    if (!p || !data) {
      return;
    }
    // A preset sets everything again: its counts, AIs and models.
    state = { preset: id, counts: { ...p.counts }, agents: {} };
    for (const k of data.kinds) {
      state.counts[k.id] = state.counts[k.id] || 0;
    }
    render(true);
  }

  // ---- model picker (as on the team settings page) ----

  /** @param {string} backend */
  function modelTemplate(backend) {
    const all = /** @type {HTMLTemplateElement[]} */ (Array.from(document.querySelectorAll("#model-catalog template")));
    return all.find((t) => t.dataset.backend === backend);
  }

  /** Fills a row's model list for its backend and shows its choice. @param {HTMLElement} row @param {Choice} c */
  function fillModels(row, c) {
    const field = /** @type {HTMLElement} */ (row.querySelector(".build-model"));
    const sel = /** @type {HTMLSelectElement} */ (row.querySelector("select[data-model-select]"));
    const other = /** @type {HTMLInputElement} */ (row.querySelector("input.model-other"));
    const src = /** @type {HTMLElement} */ (row.querySelector("[data-model-source]"));
    const tpl = modelTemplate(c.backend);
    // CodeRabbit reviews with its own models: there is nothing to choose.
    const none = c.backend === "coderabbit";
    field.classList.toggle("hidden", none);
    // Where the list comes from is said only when something is wrong with it.
    src.classList.toggle("hidden", none || !tpl?.dataset.problem);
    sel.textContent = "";
    if (tpl && !none) {
      for (const o of Array.from(tpl.content.querySelectorAll("option"))) {
        sel.add(/** @type {HTMLOptionElement} */ (o.cloneNode(true)));
      }
    }
    const known = c.model === "" || Array.from(sel.options).some((o) => o.value === c.model && o.value !== OTHER_MODEL);
    sel.value = known ? c.model : OTHER_MODEL;
    if (!known) {
      other.value = c.model;
    }
    src.innerHTML = tpl?.dataset.source || "";
    showModel(row);
  }

  /** @param {HTMLElement} row */
  function showModel(row) {
    const sel = /** @type {HTMLSelectElement} */ (row.querySelector("select[data-model-select]"));
    const other = /** @type {HTMLInputElement} */ (row.querySelector("input.model-other"));
    const spec = /** @type {HTMLElement} */ (row.querySelector("[data-model-spec]"));
    const none = row.querySelector(".build-model.hidden") !== null;
    other.classList.toggle("hidden", none || sel.value !== OTHER_MODEL);
    const opt = sel.selectedOptions[0];
    spec.innerHTML = none ? `<p class="spec-name">CodeRabbit reviews with its own models.</p>` : opt ? opt.dataset.spec || "" : "";
  }

  // ---- rendering ----

  /** @param {Kind} k @param {number} i @param {number} n */
  function rowLabel(k, i, n) {
    return n > 1 ? `${k.label} ${i + 1}` : k.label;
  }

  /** @param {string} kind */
  function fitRole(kind) {
    return kind === "worker:small" ? "small" : kind;
  }

  /** @param {Kind} k @param {number} i @param {number} n */
  function rowHtml(k, i, n) {
    const id = `agent-${k.id.replace(/[^a-z]/g, "-")}-${i}`;
    return `<div class="build-agent" data-kind="${k.id}" data-index="${i}" data-fit-role="${fitRole(k.id)}">
  <div class="build-agent-name">${esc(rowLabel(k, i, n))}</div>
  <div class="build-agent-fields">
    <label class="build-field"><span class="build-field-label">AI</span><select id="${id}-ai" data-backend></select></label>
    <div class="build-field build-model"><label class="build-field-label" for="${id}-model">Model</label>
      <div class="model-pick"><select id="${id}-model" data-model-select></select></div>
      <input type="text" class="model-other hidden" aria-label="Model name" placeholder="model name" spellcheck="false">
    </div>
  </div>
  <div class="model-spec" data-model-spec></div>
  <p class="model-source muted small" data-model-source></p>
</div>`;
  }

  /** @param {unknown} s */
  function esc(s) {
    return String(s ?? "").replace(/[&<>"']/g, (c) => /** @type {Record<string, string>} */ ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
  }

  /** @param {HTMLElement} row @param {Choice} c */
  function fillRow(row, c) {
    const st = /** @type {State} */ (state);
    const p = /** @type {Preset} */ (presetOf(st.preset));
    const kind = row.dataset.kind || "";
    const ai = /** @type {HTMLSelectElement} */ (row.querySelector("select[data-backend]"));
    ai.textContent = "";
    for (const b of data?.backends ?? []) {
      if (offers(p, b.id, kind)) {
        ai.add(new Option(b.label, b.id, false, b.id === c.backend));
      }
    }
    ai.value = c.backend;
    fillModels(row, c);
  }

  /** Draws the page from the state. rows: make the agent rows again. @param {boolean} rows */
  function render(rows) {
    if (!data) {
      return;
    }
    const st = state;
    for (const card of /** @type {HTMLElement[]} */ (Array.from(main.querySelectorAll(".preset-card")))) {
      card.setAttribute("aria-pressed", String(!!st && card.dataset.preset === st.preset));
    }
    for (const id of ["step-counts", "step-agents"]) {
      document.getElementById(id)?.classList.toggle("waiting", !st);
    }
    const buildBtn = /** @type {HTMLButtonElement} */ (document.getElementById("build"));
    const summary = /** @type {HTMLElement} */ (document.getElementById("build-summary"));
    if (!st) {
      buildBtn.disabled = true;
      summary.textContent = "Choose a preset to start.";
      const box = /** @type {HTMLElement} */ (document.getElementById("agent-rows"));
      box.innerHTML = `<p class="muted">The agents appear here once you choose a preset.</p>`;
      return;
    }
    let total = 0;
    for (const k of data.kinds) {
      const row = /** @type {HTMLElement | null} */ (main.querySelector(`.kind-row[data-kind="${k.id}"]`));
      const n = st.counts[k.id] || 0;
      total += n;
      if (row) {
        /** @type {HTMLOutputElement} */ (row.querySelector(".count-value")).value = String(n);
        /** @type {HTMLButtonElement} */ (row.querySelector('[data-step="-1"]')).disabled = n <= k.min;
        /** @type {HTMLButtonElement} */ (row.querySelector('[data-step="1"]')).disabled = n >= k.max;
        row.classList.toggle("none", n === 0);
      }
    }
    if (rows) {
      const box = /** @type {HTMLElement} */ (document.getElementById("agent-rows"));
      const html = [];
      for (const k of data.kinds) {
        const n = st.counts[k.id] || 0;
        for (let i = 0; i < n; i++) {
          html.push(rowHtml(k, i, n));
        }
      }
      box.innerHTML = html.join("\n");
      for (const row of /** @type {HTMLElement[]} */ (Array.from(box.querySelectorAll(".build-agent")))) {
        fillRow(row, choiceOf(row.dataset.kind || "", Number(row.dataset.index)));
      }
    }
    const p = presetOf(st.preset);
    buildBtn.disabled = building || total === 0;
    buildBtn.textContent = building ? "Building…" : data.exists ? "Replace team file" : "Create team";
    summary.textContent = `${p ? p.title : ""} · ${total} agent${total === 1 ? "" : "s"}`;
    save();
  }

  /** The team to build, as the page shows it. */
  function spec() {
    const st = /** @type {State} */ (state);
    /** @type {{kind: string, backend: string, model: string}[]} */
    const agents = [];
    for (const k of data?.kinds ?? []) {
      for (let i = 0; i < (st.counts[k.id] || 0); i++) {
        const c = choiceOf(k.id, i);
        agents.push({ kind: k.id, backend: c.backend, model: c.backend === "coderabbit" ? "" : c.model });
      }
    }
    return { preset: st.preset, agents, exact: true };
  }

  // ---- events ----

  main.addEventListener("click", (e) => {
    const t = /** @type {HTMLElement} */ (e.target);
    const card = /** @type {HTMLElement | null} */ (t.closest(".preset-card"));
    if (card && card.dataset.preset) {
      choosePreset(card.dataset.preset);
      return;
    }
    const step = /** @type {HTMLElement | null} */ (t.closest("[data-step]"));
    if (step && state && data) {
      const kind = /** @type {HTMLElement} */ (step.closest(".kind-row")).dataset.kind || "";
      const k = data.kinds.find((x) => x.id === kind);
      if (k) {
        const n = Math.min(k.max, Math.max(k.min, (state.counts[kind] || 0) + Number(step.dataset.step)));
        state.counts[kind] = n;
        render(true);
      }
      return;
    }
    if (t.closest("#build") && state && !building) {
      building = true;
      hideBanner();
      render(false);
      vscode.postMessage({ cmd: "build", spec: spec(), replace: !!data?.exists });
      return;
    }
    const cmd = /** @type {HTMLElement | null} */ (t.closest("[data-cmd]"));
    if (cmd) {
      vscode.postMessage({ cmd: cmd.dataset.cmd });
    }
  });

  main.addEventListener("change", (e) => {
    const t = /** @type {HTMLElement} */ (e.target);
    const row = /** @type {HTMLElement | null} */ (t.closest(".build-agent"));
    if (!row || !state) {
      return;
    }
    const kind = row.dataset.kind || "";
    const c = choiceOf(kind, Number(row.dataset.index));
    if (t.matches("select[data-backend]")) {
      // Another AI starts on the preset's model for it.
      c.backend = /** @type {HTMLSelectElement} */ (t).value;
      c.model = startModel(/** @type {Preset} */ (presetOf(state.preset)), c.backend, kind);
      fillModels(row, c);
    } else if (t.matches("select[data-model-select]")) {
      const v = /** @type {HTMLSelectElement} */ (t).value;
      const other = /** @type {HTMLInputElement} */ (row.querySelector("input.model-other"));
      c.model = v === OTHER_MODEL ? other.value.trim() : v;
      showModel(row);
      if (v === OTHER_MODEL) {
        other.focus();
      }
    }
    save();
  });

  main.addEventListener("input", (e) => {
    const t = /** @type {HTMLElement} */ (e.target);
    const row = /** @type {HTMLElement | null} */ (t.closest(".build-agent"));
    if (row && state && t.matches("input.model-other")) {
      choiceOf(row.dataset.kind || "", Number(row.dataset.index)).model = /** @type {HTMLInputElement} */ (t).value.trim();
      save();
    }
  });

  // ---- banner ----

  /** @param {string} text @param {string} tone */
  function showBanner(text, tone) {
    banner.textContent = "";
    banner.className = `banner tone-${tone}`;
    const t = document.createElement("div");
    t.className = "text";
    t.textContent = text;
    banner.append(t);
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

  window.addEventListener("message", (e) => {
    const m = e.data;
    if (!m) {
      return;
    }
    switch (m.type) {
      case "render": {
        main.innerHTML = m.html;
        const el = document.getElementById("builder-data");
        data = el ? JSON.parse(el.textContent || "{}") : undefined;
        building = false;
        // Keep what was chosen when the page is drawn again (fresh model
        // lists, or the view coming back); a preset the host names wins.
        const kept = /** @type {{builder?: State}} */ (vscode.getState() || {}).builder;
        if (data && data.preset && (!kept || kept.preset !== data.preset)) {
          choosePreset(data.preset);
        } else {
          state = kept && presetOf(kept.preset) ? kept : undefined;
          render(true);
        }
        break;
      }
      case "models": {
        // Fresh model lists, and the presets' picks from them: each row
        // keeps its choice; rows added from now on start on the new picks.
        const old = document.getElementById("model-catalog");
        if (old && typeof m.html === "string") {
          old.outerHTML = m.html;
          if (data && Array.isArray(m.presets)) {
            data.presets = m.presets;
          }
          if (state) {
            render(true);
          }
        }
        break;
      }
      case "error":
        building = false;
        render(false);
        showBanner(m.text || "Building the team failed.", "bad");
        break;
      case "cancelled":
        building = false;
        render(false);
        break;
    }
  });

  vscode.postMessage({ cmd: "ready" });
})();
