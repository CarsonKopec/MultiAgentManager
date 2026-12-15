// The Go side of the app, as Wails exposes it: the bound App methods and the
// runtime's events. Wails injects window.go and window.runtime into the page.

export interface AppInfo {
  version: string;
  platform: "windows" | "darwin" | "linux" | string;
  crew: string;
  crew_error: string;
  vscode: boolean;
  notify: boolean;
  /** The window shows the system backdrop (Mica on Windows 11, vibrancy on macOS). */
  backdrop: boolean;
  /** The server shown, over SSH; absent for this computer. */
  server?: string;
}

export interface ServersState {
  servers: string[];
  /** The server shown; "" for this computer. */
  current: string;
  /** The server this computer links to while the app is open. */
  link: string;
  linked: boolean;
}

/** The newest release of crew next to this app's version (update.go). */
export interface UpdateInfo {
  current: string;
  /** The newest release's version; empty when none is published. */
  latest: string;
  newer: boolean;
  /** The release's page. */
  url: string;
  notes: string;
  published: string;
  /** The app installs it itself (Windows); elsewhere the release page has its installer. */
  can_install: boolean;
  size: number;
  /** In place, and runs once the app restarts. */
  installed: boolean;
}

export interface CrewOutput {
  output: string;
  code: number;
}

interface GoApp {
  Info(): Promise<AppInfo>;
  Call(method: string, params: string, timeoutMs: number): Promise<string>;
  Reconnect(): Promise<AppInfo>;
  Logs(): Promise<string[]>;
  PickFolder(title: string): Promise<string>;
  RepoRoot(dir: string): Promise<string>;
  RepoFiles(repo: string): Promise<string[] | null>;
  RunCrew(args: string[], dir: string): Promise<CrewOutput>;
  OpenURL(url: string): Promise<void>;
  OpenFolder(dir: string): Promise<void>;
  OpenFile(path: string, line: number): Promise<void>;
  OpenTerminal(run: string, dir: string): Promise<void>;
  CopyText(text: string): Promise<void>;
  SetTitle(title: string): Promise<void>;
  Notify(id: string, title: string, body: string, run: string): Promise<void>;
  EnvSet(names: string[]): Promise<Record<string, boolean>>;
  LoadSettings(): Promise<string>;
  SaveSettings(data: string): Promise<void>;
  Servers(): Promise<ServersState>;
  CheckServer(host: string): Promise<string>;
  AddServer(host: string): Promise<void>;
  RemoveServer(host: string): Promise<void>;
  UseServer(host: string): Promise<AppInfo>;
  SetLink(host: string): Promise<void>;
  CheckUpdate(): Promise<UpdateInfo>;
  InstallUpdate(): Promise<UpdateInfo>;
  RestartApp(): Promise<void>;
}

interface WailsRuntime {
  EventsOn(name: string, cb: (...data: unknown[]) => void): () => void;
  WindowMinimise(): void;
  WindowToggleMaximise(): void;
  WindowIsMaximised(): Promise<boolean>;
  Quit(): void;
}

declare global {
  interface Window {
    go?: { main?: { App?: GoApp } };
    runtime?: WailsRuntime;
  }
}

/** The bound Go methods. Throws when the page runs outside the app. */
export function app(): GoApp {
  const a = window.go?.main?.App;
  if (!a) {
    throw new Error("the crew desktop app is not available (is this page running inside it?)");
  }
  return a;
}

/** Subscribes to an event the Go side emits; returns the unsubscribe. */
export function on(name: string, cb: (...data: unknown[]) => void): () => void {
  return window.runtime?.EventsOn(name, cb) ?? (() => undefined);
}

/** Wails rejects with the Go error's text; make it an Error. */
export function asError(err: unknown): Error {
  if (err instanceof Error) {
    return err;
  }
  return new Error(typeof err === "string" ? err : JSON.stringify(err));
}
