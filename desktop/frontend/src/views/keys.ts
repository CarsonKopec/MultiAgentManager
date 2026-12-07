// The Setup page's API keys: which keys the repository's team reads, where
// each one comes from, and saving, replacing or removing them. crew keeps
// saved keys in the system keychain (crew keys); a value typed here goes to
// crew once and never comes back to the page.

import { app } from "../bridge";
import type { Ctx } from "../context";
import { KEY_NAME, keyOrder, keyState, type KeyList, type KeyStatus } from "../keystate";
import { confirm, fill, guard, h, icon, prompt, toast } from "../ui";

export class KeysCard {
  readonly el = h("section", { class: "card keys-card" });
  private list?: KeyList;

  /** changed runs after a key is saved or removed (the page checks setup again). */
  constructor(
    private readonly ctx: Ctx,
    private readonly repo: string,
    private readonly changed: () => void,
  ) {}

  async load(): Promise<void> {
    try {
      this.list = await this.ctx.client.request<KeyList>("keys", this.repo ? { repo: this.repo } : {});
      this.draw();
    } catch (err) {
      fill(this.el, this.head(), h("p", { class: "tone-bad" }, `Could not list the keys: ${(err as Error).message}`));
    }
  }

  private head(): HTMLElement {
    return h(
      "div",
      { class: "card-head" },
      h("h2", {}, "API keys"),
      h("span", { class: "grow" }),
      this.list ? h("button", { class: "btn ghost small", onclick: () => void guard(() => this.addOther()) }, icon("plus"), "Add another key") : null,
    );
  }

  private draw(): void {
    const list = this.list;
    if (!list) {
      return;
    }
    const keys = keyOrder(list.keys ?? []);
    fill(
      this.el,
      this.head(),
      h(
        "p",
        { class: "muted keys-intro" },
        `crew keeps keys you save here in ${list.keychain} and gives each one only to the agents that use it. Runs started after you save a key get it; running runs keep the keys they started with.`,
      ),
      list.problem ? h("p", { class: "tone-warn" }, list.problem) : null,
      h(
        "ul",
        { class: "checks keys" },
        keys.map((k) => this.row(k, list.keychain)),
      ),
    );
  }

  private row(k: KeyStatus, keychain: string): HTMLElement {
    const st = keyState(k, keychain);
    const why = k.team || k.used_by || "";
    return h(
      "li",
      { class: `tone-${st.tone}` },
      h("span", { class: "sym", "aria-hidden": "true" }, st.sym),
      h("span", { class: "name" }, h("span", { class: "mono" }, k.name), k.label ? h("span", { class: "label" }, k.label) : null),
      h("span", { class: "detail" }, h("span", { class: "state" }, st.text), why ? h("span", { class: "why" }, why) : null),
      h(
        "span",
        { class: "row-actions" },
        k.help && !k.saved ? h("button", { class: "link", title: k.help, onclick: () => void guard(() => app().OpenURL(k.help!)) }, "Get a key") : null,
        k.env_only
          ? null
          : k.saved
            ? [
                h("button", { class: "btn ghost tiny", onclick: () => void guard(() => this.save(k.name, k.label, true)) }, "Replace"),
                h("button", { class: "btn ghost tiny danger-text", onclick: () => void guard(() => this.remove(k)) }, "Remove"),
              ]
            : h("button", { class: `btn ${k.env ? "ghost" : "secondary"} tiny`, onclick: () => void guard(() => this.save(k.name, k.label, false)) }, k.env ? "Save in crew" : "Add"),
      ),
    );
  }

  /** Asks for a key's value and saves it; the value is dropped right after. */
  private async save(name: string, label: string | undefined, replace: boolean): Promise<void> {
    const keychain = this.list?.keychain ?? "the system keychain";
    const value = await prompt({
      title: `${replace ? "Replace" : "Save"} ${label ?? name}`,
      prompt: `Paste the value of ${name}. crew keeps it in ${keychain}; it is never shown again, here or in run logs.`,
      placeholder: name,
      ok: "Save key",
      secret: true,
      validate: (v) => (v.trim() ? "" : "Paste the key first."),
    });
    if (value === undefined) {
      return;
    }
    const res = await this.ctx.client.request<{ warning?: string }>("set_key", { name, value });
    toast(`Saved ${name}. Runs started from now on use it.`, "good");
    if (res.warning) {
      await confirm({ title: `Check ${name}`, detail: res.warning, ok: "OK" });
    }
    await this.load();
    this.changed();
  }

  private async remove(k: KeyStatus): Promise<void> {
    const keychain = this.list?.keychain ?? "the system keychain";
    const pick = await confirm({
      title: `Remove the saved ${k.name}?`,
      detail: `crew deletes it from ${keychain}. ${k.env ? "Runs started afterwards use the value from your environment again." : "Runs started afterwards no longer get it."} Running runs keep the key they started with.`,
      ok: "Remove key",
      danger: true,
    });
    if (pick !== "ok") {
      return;
    }
    await this.ctx.client.request("delete_key", { name: k.name });
    toast(`Removed the saved ${k.name}`, "good");
    await this.load();
    this.changed();
  }

  /** Saves a key under a name crew does not list, such as one an MCP server reads. */
  private async addOther(): Promise<void> {
    const name = await prompt({
      title: "Add a key",
      prompt: "The environment variable the key belongs in, as the team file or the tool's documentation names it (for example GITHUB_PERSONAL_ACCESS_TOKEN).",
      placeholder: "NAME_OF_THE_VARIABLE",
      ok: "Next",
      validate: (v) => (KEY_NAME.test(v.trim()) ? "" : "Use letters, digits and _, starting with a letter or _."),
    });
    if (name === undefined) {
      return;
    }
    await this.save(name.trim(), undefined, false);
  }
}
