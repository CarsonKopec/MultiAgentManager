import { fill, h, icon } from "./ui";

/** WebView2 is the Windows host. A browser opened by wails dev has its own caption. */
export function windowControls(): HTMLElement | undefined {
  const runtime = window.runtime;
  const webview = (window as Window & { chrome?: { webview?: unknown } }).chrome?.webview;
  if (!runtime || !webview) return;

  const root = document.documentElement;
  root.classList.add("custom-caption");
  const button = (label: string, glyph: "minimize" | "maximize" | "closeWindow", action: () => void) =>
    h("button", { type: "button", class: glyph, title: label, "aria-label": label, onclick: action }, icon(glyph));
  const toggle = () => runtime.WindowToggleMaximise();
  const maximize = button("Maximize", "maximize", toggle);
  const controls = h("div", { class: "window-controls", role: "group", "aria-label": "Window controls" },
    button("Minimize", "minimize", () => runtime.WindowMinimise()), maximize,
    button("Close", "closeWindow", () => runtime.Quit()));

  // When maximized, the top-right corner belongs to Close, not the resize edge.
  controls.addEventListener("mousedown", (event) => {
    if (root.classList.contains("maximized")) event.stopPropagation();
  });

  // Windows shortcuts, dragging and snapping can change state without a click.
  let timer: ReturnType<typeof setTimeout>;
  const sync = async () => {
    const maximized = await runtime.WindowIsMaximised();
    root.classList.toggle("maximized", maximized);
    const label = maximized ? "Restore down" : "Maximize";
    if (maximize.title !== label) {
      maximize.title = label;
      maximize.setAttribute("aria-label", label);
      fill(maximize, icon(maximized ? "restore" : "maximize"));
    }
  };
  window.addEventListener("resize", () => {
    clearTimeout(timer);
    timer = setTimeout(sync, 60);
  });
  void sync();
  document.addEventListener("dblclick", (event) => {
    const target = event.target;
    if (event.button === 0 && target instanceof Element && target.closest(".side-head, .bar") &&
        getComputedStyle(target).getPropertyValue("--wails-draggable").trim() === "drag") toggle();
  });
  return controls;
}
