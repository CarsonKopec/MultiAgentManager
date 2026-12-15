// DOM helpers, dialogs and toasts for the app shell. Elements are built with
// h(), which sets text as text, so data from runs never becomes markup.

type Child = Node | string | number | false | null | undefined | Child[];
type Attrs = Record<string, string | number | boolean | undefined | null | ((e: any) => void)>;

/** Builds an element: h("button", { class: "btn", onclick }, "Save"). */
export function h<K extends keyof HTMLElementTagNameMap>(tag: K, attrs: Attrs = {}, ...children: Child[]): HTMLElementTagNameMap[K] {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v === undefined || v === null || v === false) {
      continue;
    }
    if (typeof v === "function") {
      el.addEventListener(k.replace(/^on/, ""), v);
    } else if (k === "class") {
      el.className = String(v);
    } else if (v === true) {
      el.setAttribute(k, "");
    } else {
      el.setAttribute(k, String(v));
    }
  }
  append(el, children);
  return el;
}

function append(el: Node, children: Child[]): void {
  for (const c of children) {
    if (c === undefined || c === null || c === false) {
      continue;
    }
    if (Array.isArray(c)) {
      append(el, c);
    } else if (c instanceof Node) {
      el.appendChild(c);
    } else {
      el.appendChild(document.createTextNode(String(c)));
    }
  }
}

/** Replaces an element's children. */
export function fill(el: Element, ...children: Child[]): void {
  el.replaceChildren();
  append(el, children);
}

/** An inline SVG icon from a small set (stroke icons on a 24 grid). */
export function icon(name: keyof typeof ICONS, cls = "icon"): SVGSVGElement {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("class", cls);
  svg.setAttribute("aria-hidden", "true");
  for (const d of ICONS[name]) {
    const p = document.createElementNS("http://www.w3.org/2000/svg", "path");
    p.setAttribute("d", d);
    svg.appendChild(p);
  }
  return svg;
}

/** Rounded, single-stroke lettering shared by the sidebar and welcome page. */
export function wordmark(): SVGSVGElement {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("class", "wordmark");
  svg.setAttribute("viewBox", "0 0 157 34");
  svg.setAttribute("role", "img");
  svg.setAttribute("aria-label", "Crew");
  const path = document.createElementNS(ns, "path");
  path.setAttribute("fill", "none");
  path.setAttribute("stroke", "currentColor");
  path.setAttribute("stroke-width", "5.6");
  path.setAttribute("stroke-linecap", "round");
  path.setAttribute("stroke-linejoin", "round");
  path.setAttribute("d", [
    "M30 3.5H17C-1 3.5-1 30.5 17 30.5H30",
    "M41 30.5V3.5H59C71 3.5 71 19 59 19H49M56 19L68 30.5",
    "M103 3.5H86Q78 3.5 78 11.5V22.5Q78 30.5 86 30.5H103M78 17H99",
    "M112 3.5L120 28Q122 33 124 28L133 7L142 28Q144 33 146 28L154 3.5",
  ].join(" "));
  const star = document.createElementNS(ns, "path");
  star.setAttribute("d", "M21 7Q22 16 31 17Q22 18 21 27Q20 18 11 17Q20 16 21 7");
  star.setAttribute("fill", "var(--sun)");
  svg.append(path, star);
  return svg;
}

const ICONS = {
  minimize: ["M4 12h16"],
  maximize: ["M4 4h16v16H4Z"],
  restore: ["M4 8h12v12H4Z", "M8 8V4h12v12h-4"],
  closeWindow: ["M4 4l16 16M20 4 4 20"],
  palette: [
    "M12 3a9 9 0 1 0 0 18h1a2 2 0 0 0 1.4-3.4 1.8 1.8 0 0 1 1.3-3.1h2A3.3 3.3 0 0 0 21 11C21 6.5 17 3 12 3Z",
    "M7.5 13h.1M9 8.5h.1M13 7h.1M17 10h.1",
  ],
  scenery: ["M3 5h18v14H3z", "m3 17 6-7 5 6 3-3 4 4", "M17 9a1 1 0 1 1-2 0 1 1 0 0 1 2 0"],
  search: ["M17 10a7 7 0 1 1-14 0 7 7 0 0 1 14 0M15 15l6 6"],
  logo: ["M12 3a2.5 2.5 0 1 1 0 5 2.5 2.5 0 0 1 0-5Z", "M5 15a2.5 2.5 0 1 1 0 5 2.5 2.5 0 0 1 0-5Z", "M19 15a2.5 2.5 0 1 1 0 5 2.5 2.5 0 0 1 0-5Z", "M10.6 7.6 6.4 15.4M13.4 7.6l4.2 7.8M7.5 17.5h9"],
  plus: ["M12 5v14M5 12h14"],
  refresh: ["M20 11a8 8 0 1 0-2.3 5.7", "M20 4v7h-7"],
  folder: ["M3 6.5A1.5 1.5 0 0 1 4.5 5h4l2 2.5h9A1.5 1.5 0 0 1 21 9v9.5a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 18.5Z"],
  chevron: ["m9 6 6 6-6 6"],
  back: ["m15 6-6 6 6 6"],
  gear: ["M12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6Z", "M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1Z"],
  stethoscope: ["M5 3v5a4 4 0 0 0 8 0V3", "M9 12v3a5 5 0 0 0 10 0v-2", "M19 9a2 2 0 1 0 0 4 2 2 0 0 0 0-4Z"],
  bell: ["M6 8a6 6 0 1 1 12 0c0 7 3 9 3 9H3s3-2 3-9", "M10.3 21a1.9 1.9 0 0 0 3.4 0"],
  trash: ["M3 6h18", "M8 6V4h8v2", "M19 6l-1 14H6L5 6"],
  terminal: ["m4 17 6-5-6-5", "M12 19h8"],
  x: ["M18 6 6 18M6 6l12 12"],
  copy: ["M9 9h11v11H9z", "M5 15H4V4h11v1"],
  send: ["M5 12h14", "m13 6 6 6-6 6"],
  sparkles: ["M12 3.5 13.7 8.3 18.5 10l-4.8 1.7L12 16.5l-1.7-4.8L5.5 10l4.8-1.7Z", "M18.5 15.5l.8 2.2 2.2.8-2.2.8-.8 2.2-.8-2.2-2.2-.8 2.2-.8Z"],
  alert: ["M12 3.8 21.5 20H2.5Z", "M12 10v4.5", "M12 17.3v.2"],
  check: ["m5 12.5 4.5 4.5L19 7.5"],
  inbox: ["M3.5 13.5 6 5.5h12l2.5 8", "M3.5 13.5V19h17v-5.5h-5a3.5 3.5 0 0 1-7 0Z"],
  users: ["M9 11a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7Z", "M2.5 20a6.5 6.5 0 0 1 13 0", "M16 4.3a3.5 3.5 0 0 1 0 6.4", "M18.5 14.2A6.5 6.5 0 0 1 21.5 20"],
  list: ["M8 6h12M8 12h12M8 18h12", "M4 6h.01M4 12h.01M4 18h.01"],
  download: ["M12 4v11", "m7 10 5 5 5-5", "M5 20h14"],
};

// ---- toasts ----------------------------------------------------------------

let toastTimer: ReturnType<typeof setTimeout> | undefined;
let toastBox: { el: HTMLElement; text: HTMLElement; card: HTMLElement } | undefined;

function toastParts(): { el: HTMLElement; text: HTMLElement; card: HTMLElement } {
  if (!toastBox) {
    const text = h("span", { class: "app-toast-text" });
    const card = h("div", { class: "app-toast-card", inert: true }, text);
    const el = h("div", { id: "app-toast", class: "app-toast", role: "status" }, h("div", { class: "app-toast-clip" }, card));
    toastBox = { el, text, card };
  }
  return toastBox;
}

/**
 * Where toasts show. The shell puts it in the sidebar above the connection
 * status, away from the page and its message box; sidebar redraws leave it
 * alone. It takes no room while no message shows.
 */
export function toastArea(): HTMLElement {
  return toastParts().el;
}

/**
 * Shows a short message in the toast area, replacing the one showing. It
 * never takes focus; screen readers announce it (role "status").
 */
export function toast(text: string, tone: "info" | "good" | "bad" = "info", ms = 3500): void {
  const { el, text: textEl, card } = toastParts();
  if (!el.isConnected) {
    // No shell yet (or none at all): the message still gets announced.
    document.body.appendChild(el);
  }
  card.inert = false;
  el.className = `app-toast show tone-${tone}`;
  textEl.textContent = text;
  // A replacement starts with its summary, even if the last notice was scrolled.
  card.scrollTop = 0;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => {
    // A scrolling div can receive Tab focus. Disable it as soon as dismissal
    // starts, while the card can still animate out and the status region stays.
    card.inert = true;
    el.classList.remove("show");
  }, tone === "bad" ? Math.max(ms, 7000) : ms);
}

// ---- dialogs ---------------------------------------------------------------

interface DialogParts {
  box: HTMLElement;
  overlay: HTMLElement;
  close: (v: unknown) => void;
}

/** Opens a modal and resolves with what close() was given (undefined on Escape). */
export function modal<T>(build: (parts: DialogParts) => void, wide = false): Promise<T | undefined> {
  return new Promise((resolve) => {
    const prev = document.activeElement as HTMLElement | null;
    const box = h("div", { class: `dialog${wide ? " wide" : ""}`, role: "dialog", "aria-modal": "true" });
    const overlay = h("div", { class: "overlay" }, box);
    let done = false;
    const close = (v: unknown) => {
      if (done) {
        return;
      }
      done = true;
      overlay.remove();
      document.removeEventListener("keydown", onKey, true);
      prev?.focus?.();
      resolve(v as T | undefined);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        close(undefined);
      } else if (e.key === "Tab") {
        // Keep focus inside the dialog.
        const f = [...box.querySelectorAll<HTMLElement>("button, input, textarea, select, [tabindex]")].filter((x) => !x.matches(":disabled, input[type=radio]:not(:checked)"));
        if (f.length === 0) {
          return;
        }
        const i = f.indexOf(document.activeElement as HTMLElement);
        if (e.shiftKey && (i <= 0 || i === -1)) {
          e.preventDefault();
          f[f.length - 1].focus();
        } else if (!e.shiftKey && i === f.length - 1) {
          e.preventDefault();
          f[0].focus();
        }
      }
    };
    overlay.addEventListener("mousedown", (e) => {
      if (e.target === overlay) {
        close(undefined);
      }
    });
    document.addEventListener("keydown", onKey, true);
    build({ box, overlay, close });
    document.body.appendChild(overlay);
    const first = box.querySelector<HTMLElement>("input[type=radio]:checked") ?? box.querySelector<HTMLElement>("[autofocus], textarea, input, select, button.primary, button");
    first?.focus();
  });
}

export function quickOpen<T>(entries: { label: string; detail: string; value: T }[]): Promise<T | undefined> {
  return modal<T>(({ box, close }) => {
    box.setAttribute("aria-label", "Quick open");
    const input = h("input", { type: "text", placeholder: "Find a project, run or action", "aria-label": "Quick open" });
    const list = h("div", { class: "jump-list" });
    box.append(input, list);
    const filter = () => {
      const query = input.value.trim().toLowerCase();
      const matches = entries.filter(({ label, detail }) => (label + " " + detail).toLowerCase().includes(query));
      fill(list, matches.map(({ label, detail, value }) =>
        h("button", { class: "jump-item", onclick: () => close(value) },
          h("strong", {}, label), h("span", {}, detail))));
      if (!matches.length) list.append(h("p", { class: "muted" }, "No matches"));
    };
    input.addEventListener("input", filter);
    box.addEventListener("keydown", (e) => {
      if (e.isComposing) return;
      const buttons = [...list.querySelectorAll("button")];
      if (e.key === "Enter" && e.target === input) {
        e.preventDefault();
        buttons[0]?.click();
      } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        const index = buttons.indexOf(document.activeElement as HTMLButtonElement);
        const next = index + (e.key === "ArrowDown" ? 1 : -1);
        (buttons[next] ?? input).focus();
      }
    });
    filter();
  });
}

export interface ConfirmOptions {
  title: string;
  detail?: string | Node;
  ok: string;
  danger?: boolean;
  /** A second action, such as "Show plan"; resolves "extra". */
  extra?: string;
}

/** Asks to confirm an action: "ok", "extra" or undefined. */
export function confirm(o: ConfirmOptions): Promise<"ok" | "extra" | undefined> {
  return modal<"ok" | "extra">(({ box, close }) => {
    fill(
      box,
      h("h2", {}, o.title),
      o.detail ? (typeof o.detail === "string" ? h("p", { class: "detail" }, o.detail) : o.detail) : null,
      h(
        "div",
        { class: "actions" },
        o.extra ? h("button", { class: "btn ghost", onclick: () => close("extra") }, o.extra) : null,
        h("span", { class: "grow" }),
        h("button", { class: "btn secondary", onclick: () => close(undefined) }, "Cancel"),
        h("button", { class: `btn ${o.danger ? "danger" : "primary"}`, autofocus: true, onclick: () => close("ok") }, o.ok),
      ),
    );
  });
}

export interface PromptOptions {
  title: string;
  prompt?: string;
  value?: string;
  placeholder?: string;
  ok?: string;
  multiline?: boolean;
  /** A password field: the text is hidden and never autocompleted or spell-checked. */
  secret?: boolean;
  /** Returns why the value is not acceptable, or "" when it is. */
  validate?: (v: string) => string;
}

/** Asks for text; resolves undefined when cancelled. Ctrl/Cmd+Enter submits. */
export function prompt(o: PromptOptions): Promise<string | undefined> {
  return modal<string>(({ box, close }) => {
    const input = o.multiline
      ? h("textarea", { rows: 6, placeholder: o.placeholder ?? "" })
      : h("input", { type: o.secret ? "password" : "text", placeholder: o.placeholder ?? "", autocomplete: o.secret ? "off" : undefined, spellcheck: o.secret ? "false" : undefined });
    input.value = o.value ?? "";
    const err = h("p", { class: "error hidden" });
    const submit = () => {
      const why = o.validate?.(input.value) ?? "";
      if (why) {
        err.textContent = why;
        err.classList.remove("hidden");
        input.focus();
        return;
      }
      close(input.value);
    };
    input.addEventListener("keydown", (e) => {
      const ke = e as KeyboardEvent;
      if (ke.key === "Enter" && (!o.multiline || ke.ctrlKey || ke.metaKey)) {
        e.preventDefault();
        submit();
      }
    });
    fill(
      box,
      h("h2", {}, o.title),
      o.prompt ? h("p", { class: "detail" }, o.prompt) : null,
      input,
      err,
      h(
        "div",
        { class: "actions" },
        o.multiline ? h("span", { class: "muted small" }, "Ctrl+Enter to submit") : null,
        h("span", { class: "grow" }),
        h("button", { class: "btn secondary", onclick: () => close(undefined) }, "Cancel"),
        h("button", { class: "btn primary", onclick: submit }, o.ok ?? "OK"),
      ),
    );
    setTimeout(() => {
      input.focus();
      if (input instanceof HTMLInputElement) {
        input.select();
      }
    });
  });
}

export interface Choice<T> {
  label: string;
  description?: string;
  value: T;
}

/** Asks to pick one item from a list; resolves undefined when cancelled. */
export function choose<T>(title: string, items: Choice<T>[], hint = ""): Promise<T | undefined> {
  return modal<T>(({ box, close }) => {
    fill(
      box,
      h("h2", {}, title),
      hint ? h("p", { class: "detail" }, hint) : null,
      h(
        "div",
        { class: "choices" },
        items.map((it) =>
          h("button", { class: "choice", onclick: () => close(it.value) }, h("span", { class: "label" }, it.label), it.description ? h("span", { class: "desc" }, it.description) : null),
        ),
      ),
      h("div", { class: "actions" }, h("span", { class: "grow" }), h("button", { class: "btn secondary", onclick: () => close(undefined) }, "Cancel")),
    );
  });
}

/** Shows command output in a dialog with a Copy button. */
export function showOutput(title: string, text: string, copy: (t: string) => void, intro?: string): Promise<unknown> {
  return modal(({ box, close }) => {
    fill(
      box,
      h("h2", {}, title),
      intro ? h("p", { class: "detail" }, intro) : null,
      h("pre", { class: "output" }, text.trim() || "(no output)"),
      h(
        "div",
        { class: "actions" },
        h("button", { class: "btn ghost", onclick: () => copy(text) }, "Copy"),
        h("span", { class: "grow" }),
        h("button", { class: "btn primary", onclick: () => close(true) }, "Close"),
      ),
    );
  }, true);
}

/** Runs fn and reports a failure as a toast. */
export async function guard<T>(fn: () => Promise<T>): Promise<T | undefined> {
  try {
    return await fn();
  } catch (err) {
    toast((err as Error).message || String(err), "bad");
    return undefined;
  }
}
