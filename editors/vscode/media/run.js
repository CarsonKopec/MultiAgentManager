// The run dashboard's script: swaps in the markup the extension renders and
// sends clicks back as commands. It holds no state of its own.
// @ts-check
(function () {
  // eslint-disable-next-line no-undef
  const vscode = acquireVsCodeApi();
  const main = /** @type {HTMLElement} */ (document.getElementById("main"));

  window.addEventListener("message", (e) => {
    const m = e.data;
    if (!m || m.type !== "render") {
      return;
    }
    // Keep keyboard focus on the same control across redraws.
    const active = document.activeElement;
    const key = active instanceof HTMLElement && main.contains(active) && active.dataset.cmd ? [active.dataset.cmd, active.dataset.arg ?? ""] : undefined;
    main.innerHTML = m.html;
    if (key) {
      const sel = `[data-cmd="${CSS.escape(key[0])}"]` + (key[1] ? `[data-arg="${CSS.escape(key[1])}"]` : "");
      const again = main.querySelector(sel);
      if (again instanceof HTMLElement) {
        again.focus();
      }
    }
  });

  /** @param {HTMLElement} el */
  function fire(el) {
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

  vscode.postMessage({ cmd: "ready" });
})();
