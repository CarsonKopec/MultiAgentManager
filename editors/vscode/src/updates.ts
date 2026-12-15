// Updates of the extension from crew's GitHub releases. It looks when VS Code
// starts (at most twice a day, unless crew.checkForUpdates is off) and on
// crew: Check for Updates; when a release carries a newer extension, it
// offers to install it: it downloads the .vsix, checks it against the
// release's SHA256SUMS, installs it and offers to reload the window.

import { createHash } from "node:crypto";
import * as vscode from "vscode";
import { RELEASE_REPO, checksumFor, isNewer, vsixOf, type Release } from "./releases";

const EVERY = 12 * 60 * 60 * 1000;
const LAST_CHECK = "crew.updates.lastCheck";
const SKIPPED = "crew.updates.skipped";

export class Updates implements vscode.Disposable {
  private timer?: ReturnType<typeof setInterval>;
  private busy = false;

  constructor(
    private readonly ctx: vscode.ExtensionContext,
    private readonly log: (line: string) => void,
  ) {}

  private get current(): string {
    return String(this.ctx.extension.packageJSON.version ?? "");
  }

  private get auto(): boolean {
    return vscode.workspace.getConfiguration("crew").get<boolean>("checkForUpdates") ?? true;
  }

  /** Looks soon after VS Code starts, then every 12 hours while it runs. */
  start(): void {
    const due = () => this.auto && Date.now() - this.ctx.globalState.get<number>(LAST_CHECK, 0) >= EVERY;
    setTimeout(() => {
      if (due()) {
        void this.check(false);
      }
    }, 20_000);
    this.timer = setInterval(() => {
      if (due()) {
        void this.check(false);
      }
    }, 60 * 60 * 1000);
  }

  dispose(): void {
    clearInterval(this.timer);
  }

  /** Asks GitHub for the newest release; manual says the user asked, so the answer is shown either way. */
  async check(manual: boolean): Promise<void> {
    if (this.busy) {
      return;
    }
    this.busy = true;
    try {
      const rel = await this.latest();
      await this.ctx.globalState.update(LAST_CHECK, Date.now());
      const found = rel && vsixOf(rel);
      if (!rel || !found || !isNewer(found.version, this.current)) {
        this.log(`updates: ${rel ? `newest release ${rel.tag_name}` : "no release published yet"}; this is ${this.current}`);
        if (manual) {
          void vscode.window.showInformationMessage(rel ? `crew ${this.current} is the newest release.` : "No release of crew is published yet.");
        }
        return;
      }
      if (!manual && this.ctx.globalState.get<string>(SKIPPED) === found.version) {
        return;
      }
      const pick = await vscode.window.showInformationMessage(
        `crew ${found.version} is available (you have ${this.current}).`,
        "Install",
        "Release Notes",
        "Skip This Version",
      );
      if (pick === "Install") {
        await this.install(rel, found.asset.name, found.version);
      } else if (pick === "Release Notes") {
        await vscode.env.openExternal(vscode.Uri.parse(rel.html_url));
      } else if (pick === "Skip This Version") {
        await this.ctx.globalState.update(SKIPPED, found.version);
      }
    } catch (err) {
      this.log(`updates: ${(err as Error).message}`);
      if (manual) {
        void vscode.window.showWarningMessage(`crew: could not look for updates: ${(err as Error).message}`);
      }
    } finally {
      this.busy = false;
    }
  }

  private async latest(): Promise<Release | undefined> {
    const res = await fetch(`https://api.github.com/repos/${RELEASE_REPO}/releases/latest`, {
      headers: { Accept: "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28", "User-Agent": `crew-vscode/${this.current}` },
      signal: AbortSignal.timeout(30_000),
    });
    if (res.status === 404) {
      return undefined;
    }
    if (res.status === 403 || res.status === 429) {
      throw new Error("GitHub is limiting how often this computer can look for updates; try again in an hour");
    }
    if (!res.ok) {
      throw new Error(`GitHub answered ${res.status} ${res.statusText}`);
    }
    return (await res.json()) as Release;
  }

  private async install(rel: Release, name: string, version: string): Promise<void> {
    const file = await vscode.window.withProgress(
      { location: vscode.ProgressLocation.Notification, title: `crew: installing ${version}…` },
      async () => {
        const sums = rel.assets.find((a) => a.name === "SHA256SUMS");
        const asset = rel.assets.find((a) => a.name === name);
        if (!sums || !asset) {
          throw new Error(`the release has no ${sums ? name : "SHA256SUMS"}`);
        }
        const want = checksumFor(await (await download(sums.browser_download_url)).text(), name);
        if (!want) {
          throw new Error(`the release's SHA256SUMS does not list ${name}`);
        }
        const data = new Uint8Array(await (await download(asset.browser_download_url)).arrayBuffer());
        if (createHash("sha256").update(data).digest("hex") !== want) {
          throw new Error(`the downloaded ${name} does not match the release's checksum; nothing was installed`);
        }
        const dir = this.ctx.globalStorageUri;
        await vscode.workspace.fs.createDirectory(dir);
        const uri = vscode.Uri.joinPath(dir, name);
        await vscode.workspace.fs.writeFile(uri, data);
        await vscode.commands.executeCommand("workbench.extensions.installExtension", uri);
        return uri;
      },
    ).then(
      (uri) => uri,
      (err: Error) => {
        this.log(`updates: ${err.message}`);
        void vscode.window.showErrorMessage(`crew: could not install ${version}: ${err.message}`);
        return undefined;
      },
    );
    if (!file) {
      return;
    }
    this.log(`updates: installed ${name}`);
    const pick = await vscode.window.showInformationMessage(`crew ${version} is installed. Reload the window to use it.`, "Reload Window");
    if (pick === "Reload Window") {
      await vscode.commands.executeCommand("workbench.action.reloadWindow");
    }
  }
}

async function download(url: string): Promise<Response> {
  const res = await fetch(url, { signal: AbortSignal.timeout(5 * 60_000) });
  if (!res.ok) {
    throw new Error(`downloading ${url} answered ${res.status}`);
  }
  return res;
}
