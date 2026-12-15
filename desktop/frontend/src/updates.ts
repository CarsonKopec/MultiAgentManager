// New releases of crew, from GitHub. The app looks when it starts and twice
// a day while it runs (unless turned off in Settings), shows a newer release
// in the sidebar, and on Windows installs it: update.go downloads it, checks
// it and puts it in place, and the app restarts into it. Elsewhere the
// release page has the installer for the system.

import { app, asError, type UpdateInfo } from "./bridge";
import type { Settings } from "./context";
import { confirm, toast } from "./ui";

const EVERY = 12 * 60 * 60 * 1000;

interface Host {
  settings: Settings;
  saveSettings(): void;
}

export class Updates {
  info?: UpdateInfo;
  error = "";
  checking = false;
  installing = false;
  /** How much of the update has downloaded, 0 to 1, while installing. */
  progress = 0;
  private readonly listeners = new Set<() => void>();

  constructor(private readonly host: Host) {
    window.runtime?.EventsOn("crew:update-progress", (done, total) => {
      const t = Number(total);
      this.progress = t > 0 ? Math.min(1, Number(done) / t) : 0;
      this.changed();
    });
  }

  /** Whether the app looks for updates by itself. */
  get auto(): boolean {
    return this.host.settings.updates?.check !== false;
  }

  set auto(on: boolean) {
    this.host.settings.updates = { ...this.host.settings.updates, check: on };
    this.host.saveSettings();
    this.changed();
    if (on) {
      void this.check();
    }
  }

  /** When the app last asked GitHub, in milliseconds since the epoch. */
  get lastCheck(): number | undefined {
    return this.host.settings.updates?.lastCheck;
  }

  onChange(cb: () => void): () => void {
    this.listeners.add(cb);
    return () => this.listeners.delete(cb);
  }

  /** Looks soon after the app starts, then every 12 hours while it runs. */
  start(): void {
    setTimeout(() => {
      if (this.auto) {
        void this.check();
      }
    }, 10_000);
    setInterval(() => {
      if (this.auto && Date.now() - (this.lastCheck ?? 0) >= EVERY) {
        void this.check();
      }
    }, 30 * 60 * 1000);
  }

  async check(): Promise<UpdateInfo | undefined> {
    if (this.checking) {
      return this.info;
    }
    this.checking = true;
    this.error = "";
    this.changed();
    try {
      this.info = await app().CheckUpdate();
      this.host.settings.updates = { ...this.host.settings.updates, lastCheck: Date.now() };
      this.host.saveSettings();
    } catch (err) {
      this.error = asError(err).message;
    } finally {
      this.checking = false;
      this.changed();
    }
    return this.info;
  }

  /** Installs the newest release (if not yet), then offers to restart into it. */
  async install(): Promise<void> {
    if (this.installing) {
      return;
    }
    if (!this.info?.installed) {
      this.installing = true;
      this.progress = 0;
      this.error = "";
      this.changed();
      try {
        this.info = await app().InstallUpdate();
      } catch (err) {
        this.error = asError(err).message;
        toast(this.error, "bad", 8000);
        return;
      } finally {
        this.installing = false;
        this.changed();
      }
    }
    if (!this.info?.installed) {
      return;
    }
    const answer = await confirm({
      title: `crew ${this.info.latest} is installed`,
      detail: "Restart the app to use it. Runs keep going while it restarts.",
      ok: "Restart now",
    });
    if (answer === "ok") {
      await this.restart();
    }
  }

  async restart(): Promise<void> {
    try {
      await app().RestartApp();
    } catch (err) {
      toast(asError(err).message, "bad", 8000);
    }
  }

  private changed(): void {
    for (const cb of this.listeners) {
      cb();
    }
  }
}
