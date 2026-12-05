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

const ICONS = {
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
};

// ---- toasts ----------------------------------------------------------------

let toastTimer: ReturnType<typeof setTimeout> | undefined;

/** Shows a short message at the bottom of the window. */
export function toast(text: string, tone: "info" | "good" | "bad" = "info", ms = 3500): void {
  let el = document.getElementById("app-toast");
  if (!el) {
    el = h("div", { id: "app-toast", class: "app-toast", role: "status" });
    document.body.appendChild(el);
  }
  el.className = `app-toast show tone-${tone}`;
  el.textContent = text;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => el?.classList.remove("show"), tone === "bad" ? Math.max(ms, 7000) : ms);
}

// ---- dialogs ---------------------------------------------------------------

interface DialogParts {
  box: HTMLElement;
  close: (v: unknown) => void;
}

/** Opens a modal and resolves with what close() was given (undefined on Escape). */
function modal<T>(build: (parts: DialogParts) => void, wide = false): Promise<T | undefined> {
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
        const f = [...box.querySelectorAll<HTMLElement>("button, input, textarea, select, [tabindex]")].filter((x) => !x.hasAttribute("disabled"));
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
    build({ box, close });
    document.body.appendChild(overlay);
    const first = box.querySelector<HTMLElement>("[autofocus], textarea, input, select, button.primary, button");
    first?.focus();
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
  /** Returns why the value is not acceptable, or "" when it is. */
  validate?: (v: string) => string;
}

/** Asks for text; resolves undefined when cancelled. Ctrl/Cmd+Enter submits. */
export function prompt(o: PromptOptions): Promise<string | undefined> {
  return modal<string>(({ box, close }) => {
    const input = o.multiline ? h("textarea", { rows: 6, placeholder: o.placeholder ?? "" }) : h("input", { type: "text", placeholder: o.placeholder ?? "" });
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
