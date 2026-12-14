// The run dashboard's script: swaps in the markup the extension renders, sends
// clicks back as commands, and runs the message composer under the page (its
// draft survives redraws and is kept in the webview's state).
// @ts-check
(function () {
  // eslint-disable-next-line no-undef
  const vscode = acquireVsCodeApi();
  const main = /** @type {HTMLElement} */ (document.getElementById("main"));
  /** @type {any} */
  const M = /** @type {any} */ (window).crewMentions;

  /** @param {unknown} s */
  const esc = (s) => String(s).replace(/[&<>"']/g, (c) => /** @type {Record<string, string>} */ ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
  /** @param {string[]} list */
  const names = (list) => (list.length <= 1 ? list.join("") : `${list.slice(0, -1).join(", ")} and ${list[list.length - 1]}`);

  // ---- composer ---------------------------------------------------------------

  const $ = (/** @type {string} */ id) => /** @type {HTMLElement} */ (document.getElementById(id));
  const composer = $("composer");
  const ta = /** @type {HTMLTextAreaElement} */ ($("msg"));
  const pick = /** @type {HTMLSelectElement} */ ($("to-pick"));
  const chips = $("to-chips");
  const about = $("about");
  const note = $("composer-note");
  const sendBtn = /** @type {HTMLButtonElement} */ ($("send"));
  const pop = $("suggest");
  const toastEl = $("toast");

  /** @typedef {{id: string, name: string, role: string, backend: string, state: string, sym: string}} AgentInfo */
  /** @type {AgentInfo[]} */
  let agents = [];
  let agentsSig = "";
  let active = false;
  /** A session page: a conversation with its supervisor. */
  let session = false;
  let sending = false;
  let error = "";
  /** @type {any} A compose request that came before the agents did. */
  let pending;
  const saved = vscode.getState() || {};
  ta.value = saved.draft || "";
  /** The recipient when the message mentions no one. */
  let chosen = saved.to || "";
  /** @type {{id: string, seq: number, title: string} | undefined} */
  let task = saved.task;

  /** @type {{type: "agent" | "file", insert: string, kind?: string, name?: string, role?: string, count?: number}[]} */
  let items = [];
  let sel = 0;
  /** @type {{start: number, end: number, query: string} | null} */
  let tok = null;
  let fileQuery = "";
  /** @type {string[]} */
  let files = [];
  /** @type {ReturnType<typeof setTimeout> | undefined} */
  let fileTimer;

  /** @param {{active: boolean, agents: AgentInfo[], preferred: string, session?: boolean, placeholder?: string}} c */
  function setComposer(c) {
    agents = c.agents || [];
    active = !!c.active;
    session = !!c.session;
    if (c.placeholder && ta.placeholder !== c.placeholder) {
      ta.placeholder = c.placeholder;
    }
    composer.classList.toggle("hidden", !active);
    document.body.classList.toggle("has-composer", active);
    if (!active) {
      closeSuggest();
    }
    if (!agents.some((a) => a.name === chosen)) {
      chosen = c.preferred || (agents[0] ? agents[0].name : "");
    }
    // Rebuilding the list would close it under the mouse; only do it when it changes.
    const sig = JSON.stringify(agents.map((a) => [a.name, a.role]));
    if (sig !== agentsSig) {
      agentsSig = sig;
      pick.innerHTML = agents.map((a) => `<option value="${esc(a.name)}">${esc(a.name)}${a.role !== a.name ? ` · ${esc(a.role)}` : ""}</option>`).join("");
    }
    pick.value = chosen;
    if (pending && agents.length) {
      const req = pending;
      pending = undefined;
      applyCompose(req);
    }
    refresh();
  }

  function recipients() {
    const { to } = M.resolve(ta.value, agents);
    return to.length ? to : chosen ? [chosen] : [];
  }

  /** @param {string} name */
  function chip(name) {
    const a = agents.find((x) => x.name === name);
    return `<span class="chip"><span class="avatar mini role-${esc(a ? a.role : "")}">${esc(a ? a.sym : "?")}</span>${esc(name)}</span>`;
  }

  function refresh() {
    const { to } = M.resolve(ta.value, agents);
    // Say nothing about the reference still being typed.
    const typing = document.activeElement === ta ? M.activeToken(ta.value, ta.selectionEnd) : null;
    const unknown = M.resolve(ta.value, agents).unknown.filter((/** @type {string} */ u) => !typing || u !== typing.query);
    pick.classList.toggle("hidden", to.length > 0);
    chips.innerHTML = to.map(chip).join("");
    about.classList.toggle("hidden", !task);
    about.innerHTML = task
      ? `About <b>#${esc(task.seq)}</b> <span class="muted">${esc(task.title)}</span><button class="x" id="clear-task" title="Don't tie the message to this task" aria-label="Don't tie the message to this task">×</button>`
      : "";
    note.classList.toggle("bad", !!error);
    note.textContent = error || (sending ? "Sending…" : unknown.length ? `${unknown.map((/** @type {string} */ u) => "@" + u).join(", ")}: no agent by that name; crew attaches a file by that name if there is one.` : "");
    sendBtn.disabled = sending || !ta.value.trim() || recipients().length === 0;
    sendBtn.textContent = to.length > 1 ? `Send to ${to.length}` : "Send";
    vscode.setState({ draft: ta.value, to: chosen, task });
    ta.style.height = "auto";
    ta.style.height = `${Math.min(ta.scrollHeight + 2, 220)}px`;
  }

  /** @param {{agent?: string, task?: {id: string, seq: number, title: string}}} req */
  function applyCompose(req) {
    if (req.task) {
      task = req.task;
    }
    if (req.agent && agents.some((a) => a.name === req.agent)) {
      const { to } = M.resolve(ta.value, agents);
      if (to.length === 0) {
        chosen = req.agent;
        pick.value = chosen;
      } else if (!to.includes(req.agent)) {
        ta.value = `@${req.agent} ${ta.value}`;
      }
    }
    error = "";
    refresh();
    ta.focus();
    ta.setSelectionRange(ta.value.length, ta.value.length);
  }

  function send() {
    const text = ta.value.trim();
    const to = recipients();
    if (sending || !text || to.length === 0) {
      return;
    }
    closeSuggest();
    sending = true;
    error = "";
    refresh();
    vscode.postMessage({ cmd: "send", text, to, task: task ? task.id : "" });
  }

  /** @param {string} text */
  function toast(text) {
    toastEl.textContent = text;
    toastEl.classList.add("show");
    setTimeout(() => toastEl.classList.remove("show"), 2600);
  }

  // ---- suggestions ------------------------------------------------------------

  function closeSuggest() {
    pop.classList.add("hidden");
    pop.innerHTML = "";
    ta.removeAttribute("aria-activedescendant");
    items = [];
    tok = null;
  }

  function updateSuggest() {
    tok = active && ta.selectionStart === ta.selectionEnd ? M.activeToken(ta.value, ta.selectionStart) : null;
    if (!tok) {
      closeSuggest();
      return;
    }
    const q = tok.query;
    const pathy = M.pathLike(q) || /[\\/]/.test(q);
    if (q && q !== fileQuery) {
      clearTimeout(fileTimer);
      fileTimer = setTimeout(() => vscode.postMessage({ cmd: "files", arg: q }), 120);
    }
    items = [
      ...(pathy ? [] : M.suggest(q, agents).map((/** @type {any} */ s) => ({ ...s, type: "agent" }))),
      ...(q && q === fileQuery ? files.map((f) => ({ type: /** @type {"file"} */ ("file"), insert: f })) : []),
    ];
    if (items.length === 0) {
      const t = tok;
      closeSuggest();
      tok = t;
      return;
    }
    sel = Math.min(sel, items.length - 1);
    renderSuggest();
  }

  function renderSuggest() {
    let fileHead = false;
    pop.innerHTML = items
      .map((it, i) => {
        const attrs = `id="opt-${i}" class="opt${i === sel ? " sel" : ""}" role="option" aria-selected="${i === sel}" data-i="${i}"`;
        if (it.type === "file") {
          const head = fileHead ? "" : `<div class="opt-head">Attach a file</div>`;
          fileHead = true;
          const slash = it.insert.lastIndexOf("/");
          return `${head}<div ${attrs}><span class="avatar mini file">⎘</span><span class="opt-main">${esc(it.insert.slice(slash + 1))}</span><span class="muted small opt-sub">${esc(slash > 0 ? it.insert.slice(0, slash) : "")}</span></div>`;
        }
        if (it.kind === "agent") {
          const a = agents.find((x) => x.name === it.name);
          const sub = a ? [a.role, a.backend, a.state.replace(/_/g, " ")].join(" · ") : "";
          return `<div ${attrs}><span class="avatar mini role-${esc(a ? a.role : "")}">${esc(a ? a.sym : "@")}</span><span class="opt-main">@${esc(it.insert)}</span><span class="muted small opt-sub">${esc(sub)}</span></div>`;
        }
        const sub = it.kind === "role" ? `all ${it.count} ${it.role} agents` : `everyone (${it.count} agents)`;
        return `<div ${attrs}><span class="avatar mini group">${it.kind === "role" ? "⁂" : "∗"}</span><span class="opt-main">@${esc(it.insert)}</span><span class="muted small opt-sub">${esc(sub)}</span></div>`;
      })
      .join("");
    pop.classList.remove("hidden");
    ta.setAttribute("aria-activedescendant", `opt-${sel}`);
    const cur = pop.querySelector(".opt.sel");
    if (cur) {
      cur.scrollIntoView({ block: "nearest" });
    }
  }

  /** @param {number} i */
  function accept(i) {
    const it = items[i];
    if (!it || !tok) {
      return;
    }
    const ins = it.type === "file" ? M.fileRef(it.insert) : `@${it.insert}`;
    const before = ta.value.slice(0, tok.start);
    const after = ta.value.slice(tok.end);
    const gap = /^\s/.test(after) ? "" : " ";
    ta.value = before + ins + gap + after;
    const caret = (before + ins + gap).length;
    ta.setSelectionRange(caret, caret);
    closeSuggest();
    error = "";
    refresh();
    ta.focus();
  }

  ta.addEventListener("keydown", (e) => {
    if (e.isComposing) {
      return;
    }
    if (items.length && !pop.classList.contains("hidden")) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        sel = (sel + (e.key === "ArrowDown" ? 1 : items.length - 1)) % items.length;
        renderSuggest();
        return;
      }
      if ((e.key === "Enter" || e.key === "Tab") && !e.shiftKey) {
        e.preventDefault();
        accept(sel);
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        closeSuggest();
        return;
      }
    }
    if (e.key === "Enter" && !e.shiftKey && !e.altKey) {
      e.preventDefault();
      send();
    }
  });
  ta.addEventListener("input", () => {
    sel = 0;
    error = "";
    refresh();
    updateSuggest();
  });
  ta.addEventListener("click", updateSuggest);
  ta.addEventListener("keyup", (e) => {
    if (["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) {
      updateSuggest();
      refresh();
    }
  });
  ta.addEventListener("blur", () =>
    setTimeout(() => {
      if (document.activeElement !== ta) {
        closeSuggest();
        refresh();
      }
    }, 150),
  );
  pop.addEventListener("mousedown", (e) => {
    const o = e.target instanceof Element ? e.target.closest("[data-i]") : null;
    if (o instanceof HTMLElement) {
      e.preventDefault();
      accept(Number(o.dataset.i));
    }
  });
  pick.addEventListener("change", () => {
    chosen = pick.value;
    refresh();
  });
  sendBtn.addEventListener("click", send);
  about.addEventListener("click", (e) => {
    if (e.target instanceof Element && e.target.closest("#clear-task")) {
      task = undefined;
      refresh();
      ta.focus();
    }
  });

  // ---- sessions: the conversation ----------------------------------------------

  /** Text the supervisor is writing, shown under its typing dots until its answer arrives. */
  let streamText = "";
  /** Scroll to the newest message on the next redraw (after sending). */
  let stick = false;
  let seenChat = false;
  /** Panels the user opened or closed by hand, by id: redraws keep them so. @type {Record<string, boolean>} */
  const opened = {};
  /** When each message of the conversation was first shown, by its ID. @type {Map<string, number>} */
  const shownAt = new Map();
  /** How long a new message takes to come in: .msg.arrive in crew.css. */
  const ARRIVE_MS = 180;

  function nearBottom() {
    const d = document.documentElement;
    return window.innerHeight + window.scrollY >= d.scrollHeight - 140;
  }

  function toBottom() {
    window.scrollTo(0, document.documentElement.scrollHeight);
  }

  /**
   * Brings in the messages a redraw shows for the first time. The transcript
   * the page opens with shows as it is. Every redraw replaces the markup, so
   * a message still coming in gets its motion back from where it was; one
   * that has come in never moves again.
   * @param {boolean} opening
   */
  function arrivals(opening) {
    const now = performance.now();
    for (const el of main.querySelectorAll(".chat .msg[data-msg]")) {
      if (!(el instanceof HTMLElement) || !el.dataset.msg) {
        continue;
      }
      const id = el.dataset.msg;
      const at = shownAt.get(id);
      if (at === undefined) {
        shownAt.set(id, opening ? -Infinity : now);
        if (!opening) {
          el.classList.add("arrive");
        }
      } else if (now - at < ARRIVE_MS) {
        el.classList.add("arrive");
        el.style.animationDelay = `${at - now}ms`;
      }
    }
  }

  function showStream() {
    const el = main.querySelector("#typing .stream");
    if (el) {
      el.textContent = streamText;
    } else {
      streamText = "";
    }
  }

  // Only the user's clicks count: redraws also fire toggle events.
  document.addEventListener("click", (e) => {
    const sum = e.target instanceof Element ? e.target.closest("summary") : null;
    const d = sum ? sum.parentElement : null;
    if (d instanceof HTMLDetailsElement && d.id && main.contains(d)) {
      opened[d.id] = !d.open;
    }
  });

  // ---- messages from the extension --------------------------------------------

  window.addEventListener("message", (e) => {
    const m = e.data;
    if (!m) {
      return;
    }
    switch (m.type) {
      case "render": {
        // Keep keyboard focus on the same control across redraws.
        const activeEl = document.activeElement;
        const key = activeEl instanceof HTMLElement && main.contains(activeEl) && activeEl.dataset.cmd ? [activeEl.dataset.cmd, activeEl.dataset.arg ?? ""] : undefined;
        const bottom = nearBottom();
        main.innerHTML = m.html;
        for (const d of main.querySelectorAll("details[id]")) {
          if (d instanceof HTMLDetailsElement && d.id in opened) {
            d.open = opened[d.id];
          }
        }
        if (main.querySelector(".chat")) {
          arrivals(!seenChat);
          showStream();
          if (bottom || stick || !seenChat) {
            toBottom();
          }
          seenChat = true;
          stick = false;
        }
        if (key) {
          const q = `[data-cmd="${CSS.escape(key[0])}"]` + (key[1] ? `[data-arg="${CSS.escape(key[1])}"]` : "");
          const again = main.querySelector(q);
          if (again instanceof HTMLElement) {
            again.focus();
          }
        }
        if (m.composer) {
          setComposer(m.composer);
        }
        return;
      }
      case "compose":
        if (agents.length) {
          applyCompose(m);
        } else {
          pending = m;
        }
        return;
      case "stream": {
        const bottom = nearBottom();
        streamText = (streamText ? `${streamText}\n\n` : "") + String(m.text || "");
        if (streamText.length > 6000) {
          streamText = `…${streamText.slice(-6000)}`;
        }
        showStream();
        if (bottom) {
          toBottom();
        }
        return;
      }
      case "sendResult":
        sending = false;
        if (m.ok) {
          ta.value = "";
          task = undefined;
          if (session) {
            stick = true;
          } else {
            toast(`Sent to ${names(m.sent || [])}`);
          }
        } else {
          error = m.error || "Not sent.";
        }
        refresh();
        return;
      case "files":
        fileQuery = m.query;
        files = m.files || [];
        if (tok && tok.query === m.query) {
          updateSuggest();
        }
        return;
    }
  });

  // ---- clicks on the page -----------------------------------------------------

  /** Composer shortcuts are handled here; everything else goes to the extension. @param {HTMLElement} el */
  function fire(el) {
    if (active && el.dataset.cmd === "message") {
      applyCompose({});
      return;
    }
    const a = active && el.dataset.cmd === "messageAgent" ? agents.find((x) => x.id === el.dataset.arg) : undefined;
    if (a) {
      applyCompose({ agent: a.name });
      return;
    }
    vscode.postMessage({ cmd: el.dataset.cmd, arg: el.dataset.arg });
  }

  document.addEventListener("click", (e) => {
    const t = e.target instanceof Element ? e.target.closest("[data-cmd]") : null;
    if (!(t instanceof HTMLElement) || !main.contains(t)) {
      return;
    }
    e.preventDefault();
    e.stopPropagation();
    fire(t);
  });

  document.addEventListener("keydown", (e) => {
    const t = e.target;
    if ((e.key === "Enter" || e.key === " ") && t instanceof HTMLElement && t.getAttribute("role") === "button" && t.dataset.cmd) {
      e.preventDefault();
      fire(t);
    }
  });

  refresh();
  vscode.postMessage({ cmd: "ready" });
})();
