import type { Ctx, Settings } from "./context";
import { h, icon, modal } from "./ui";

export const themes = ["Dusk", "Glacier", "Ember", "Graphite", "Daylight", "System"] as const;
export type Theme = typeof themes[number];

export function resolveTheme(choice: unknown, light: boolean): Exclude<Theme, "System"> {
  const selected = themes.find((name) => name === choice);
  if (selected && selected !== "System") return selected;
  return light ? "Daylight" : "Dusk";
}

const lightScheme = "(prefers-color-scheme: light)";

export function applyTheme(choice: Theme): void {
  const theme = resolveTheme(choice, matchMedia(lightScheme).matches);
  document.documentElement.dataset.theme = theme;
  // Recolor the open run or team editor without reloading it or losing input.
  for (const frame of document.querySelectorAll<HTMLIFrameElement>("iframe.page-frame")) {
    if (frame.contentDocument) frame.contentDocument.documentElement.dataset.theme = theme;
  }
}

export function initTheme(settings: Settings): void {
  if (!settings.theme || !themes.includes(settings.theme)) settings.theme = "System";
  applyTheme(settings.theme);
  matchMedia(lightScheme).addEventListener("change", () => {
    if (settings.theme === "System") applyTheme(settings.theme);
  });
}

export function pickTheme(ctx: Ctx): void {
  const system = matchMedia(lightScheme);
  const systemName = h("span", { class: "system-theme" });
  const updateName = () => { systemName.textContent = resolveTheme("System", system.matches); };
  updateName();
  system.addEventListener("change", updateName);
  void modal<void>(({ box, overlay, close }) => {
    overlay.classList.add("theme-overlay");
    box.setAttribute("aria-label", "Color theme");
    box.append(h("header", {}, h("h2", {}, "Color theme"),
      h("button", { class: "icon-btn small", "aria-label": "Close", onclick: () => close(undefined) }, icon("x", "icon small"))));
    for (const name of themes) {
      if (name === "System") box.append(h("hr"));
      const input = h("input", { type: "radio", name: "theme", value: name, checked: ctx.settings.theme === name });
      input.addEventListener("change", () => {
        ctx.settings.theme = name;
        applyTheme(name);
        ctx.saveSettings();
      });
      box.append(h("label", { class: "theme-choice" }, input,
        h("span", {}, name === "System" ? "Follow system" : name),
        name === "System" ? systemName : h("span", { class: "swatch", "data-theme": name, "aria-hidden": "true" })));
    }
    box.addEventListener("keydown", (e) => {
      if (e.key === "Enter") close(undefined);
    });
  }).finally(() => system.removeEventListener("change", updateName));
}
