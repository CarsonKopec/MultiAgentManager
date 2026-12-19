// What every view gets: the run store, crew, the app's settings and
// navigation.

import type { AppInfo } from "./bridge";
import type { CrewClient } from "./client";
import type { Store } from "./store";
import type { Theme } from "./theme";
import type { Updates } from "./updates";

export type DocKind = "plan" | "run" | "timeline" | "approval" | "artifact" | "diff" | "log";

export type Route =
  | { view: "welcome" }
  | { view: "project"; repo: string }
  | { view: "run"; run: string; compose?: { agent?: string; task?: string } }
  | { view: "team"; repo: string; file?: string; section?: string }
  | { view: "build"; repo: string; preset?: string }
  | { view: "doc"; run: string; kind: DocKind; id?: string }
  | { view: "doctor"; repo?: string }
  | { view: "plugins"; repo?: string }
  | { view: "settings"; section?: string };

export interface Settings {
  /** Missing in older settings, which followed the system appearance. */
  theme?: Theme;
  /** Repositories added to the sidebar. */
  projects: string[];
  /** Repositories crew knows that the operator removed from the sidebar. */
  hidden: string[];
  /** Projects whose run list is collapsed in the sidebar. */
  collapsed: string[];
  /** Whether to show system notifications when a run needs a decision. */
  notifications: boolean;
  /** Message drafts and other page state, by page. */
  pageState: Record<string, unknown>;
  /** The route open when the app last closed. */
  last?: Route;
  /** Looking for new releases: on unless check is false; when it last looked. */
  updates?: { check?: boolean; lastCheck?: number };
}

export const DEFAULT_SETTINGS: Settings = { projects: [], hidden: [], collapsed: [], notifications: true, pageState: {} };

export interface Crumb {
  label: string;
  title?: string;
  route?: Route;
}

export interface Ctx {
  store: Store;
  client: CrewClient;
  info: AppInfo;
  settings: Settings;
  saveSettings(): void;
  /** Opens a route; replace keeps it off the back stack. */
  nav(route: Route, replace?: boolean): void;
  back(): void;
  /** Redraws the bar above the view (its crumbs and actions). */
  refreshBar(): void;
  /** Adds a repository to the sidebar and opens it. */
  addProject(repo: string): void;
  /** Takes a repository off the sidebar; its runs stay. */
  removeProject(repo: string): void;
  /** Puts a repository taken off the sidebar back, without opening it. */
  restoreProject(repo: string): void;
  /** The crew version the app is talking to, once known. */
  crewVersion(): string;
  /** New releases of crew, and installing them. */
  updates: Updates;
  /** The projects shown in the sidebar, in order. */
  projects(): string[];
}

/** One screen of the app: the bar's crumbs and actions, and its content. */
export interface View {
  crumbs(): Crumb[];
  actions?(): Node[];
  mount(el: HTMLElement): void;
  /** The store changed: a run's id, or undefined for the run list. */
  changed?(run: string | undefined): void;
  /** Called every 30 seconds so relative times move on. */
  tick?(): void;
  dispose(): void;
}

/** A stable key for a route, used for page state and comparisons. */
export function routeKey(r: Route): string {
  switch (r.view) {
    case "welcome":
      return "welcome";
    case "project":
      return `project:${r.repo}`;
    case "run":
      return `run:${r.run}`;
    case "team":
      return `team:${r.repo}:${r.file ?? ""}`;
    case "build":
      return `build:${r.repo}`;
    case "doc":
      return `doc:${r.run}:${r.kind}:${r.id ?? ""}`;
    case "doctor":
      return `doctor:${r.repo ?? ""}`;
    case "plugins":
      return `plugins:${r.repo ?? ""}`;
    case "settings":
      return "settings";
  }
}
