// Stands in for VS Code's webview API inside the desktop app's frames, so the
// extension's dashboard scripts (run.js, team.js) run unchanged: messages go
// to the app through postMessage, and state lives with the app.
// @ts-check
(function () {
  let state = null;
  try {
    const raw = document.documentElement.dataset.state;
    state = raw ? JSON.parse(raw) : null;
  } catch {
    state = null;
  }
  const api = {
    /** @param {unknown} msg */
    postMessage(msg) {
      window.parent.postMessage({ __crew: "msg", msg }, "*");
    },
    getState() {
      return state;
    },
    /** @param {unknown} s */
    setState(s) {
      state = s;
      window.parent.postMessage({ __crew: "state", state: s }, "*");
      return s;
    },
  };
  // @ts-ignore
  window.acquireVsCodeApi = () => api;

  // Links never navigate the frame: web links open in the browser.
  document.addEventListener(
    "click",
    (e) => {
      const a = e.target instanceof Element ? e.target.closest("a[href]") : null;
      if (!a) {
        return;
      }
      e.preventDefault();
      const href = a.getAttribute("href") || "";
      if (/^https?:\/\//i.test(href)) {
        window.parent.postMessage({ __crew: "link", msg: { arg: href } }, "*");
      }
    },
    true,
  );
})();
