# crew desktop

A desktop app for crew on Windows, macOS and Linux. It shows every repository you use crew in and its runs, and lets you supervise them without a terminal or an editor:

- a sidebar with your repositories and their runs, and a **Needs you** list of approvals and agent questions with Approve, Reject and Reply buttons;
- a repository page to start a run (type `@` to attach files from the repository), see the team, and see its runs;
- the run dashboard from the VS Code extension: stages, decisions waiting for you, tasks, CI, usage against the run's limits, agents, and a message box that mentions agents with `@`;
- plans, task conversations, reports, CI failure logs and changes, rendered in the app;
- **Build a team**: a preset (lowest token usage, balanced, best quality or local only), how many agents of each kind, and each agent's AI and model, written to the project's `team.yaml` (from a project without a team file, or *Build a team* on Team settings, which asks before replacing the file);
- the team settings editor from the VS Code extension: agents as rows that open to their settings, *Add agent…* with the role picked from a list, and MCP servers (*Add server…* for Jenkins, GitHub, Proxmox VE or another server, *List tools*);
- **Check setup**, which saves the API keys your agents use in the system keychain (never showing them again), runs `crew doctor` and can switch the team to container mode;
- notifications when a run needs you while the app is in the background;
- **Settings** (the gear at the top of the sidebar, or Ctrl+, / ⌘,): the color theme, notifications, where crew runs (this computer or a server, and linking this computer to it), the projects in the sidebar, saved API keys, the MCP servers every project gets, updates, and which app and crew these are;
- updates from crew's GitHub releases (see [Updates](#updates)).

It talks to `crew api`, like the VS Code extension, and never resumes a stopped run on its own: a runner starts only when you act on the run.

It follows the system's light or dark appearance. On Windows 11 the window uses the Mica backdrop, and on macOS the sidebar is translucent with the window buttons inset; Windows 10 and Linux get a solid window.

## Install

Get the installer for your system from the [newest release](https://github.com/CarsonKopec/MultiAgentManager/releases/latest). Each one includes the crew CLI. (Every push also builds them: Actions → desktop → a run → Artifacts. Or build them yourself, below.)

- **Windows 10 and 11** (`crew-setup-<version>-windows-amd64.exe`): run it. It installs crew for you alone, without administrator rights, in `%LOCALAPPDATA%\Programs\crew`, and adds it to the Start menu and to Installed apps. It can also put `crew` on your PATH (on unless you untick it), add a desktop shortcut and start crew when you sign in; run it again to change those, or to update. If crew is open, setup closes it first; runs keep going. Uninstall crew from **Settings › Apps › Installed apps**: your settings, saved keys and runs stay. Setup is not code-signed, so Windows SmartScreen may say it protected your PC: choose **More info**, then **Run anyway**. The app needs the Microsoft Edge WebView2 runtime: Windows 11 includes it, and Windows 10 gets it with Microsoft Edge (setup says if it is missing). To use crew without installing it, the `crew-desktop-<version>-windows-amd64.zip` holds `crew-desktop.exe` and `crew.exe`; keep them side by side.
- **macOS** (`crew-setup-<version>-darwin-universal.pkg`, for Apple silicon and Intel Macs): open it and follow the installer. It puts crew in Applications and links `crew` into `/usr/local/bin` (unless another `crew` is already there). The package is not signed with a Developer ID, so the first time macOS may refuse to open it: choose **Open Anyway** in **System Settings › Privacy & Security**. The app it installs opens without asking. To remove crew, move it from Applications to the Bin and delete `/usr/local/bin/crew`. The `crew-desktop-<version>-darwin-universal.zip` holds just `crew.app`; a copy from there needs right-click → **Open** the first time.
- **Debian and Ubuntu** (`crew_<version>_amd64.deb`): `sudo apt install ./crew_<version>_amd64.deb`. **Fedora and openSUSE** (`crew-<version>-1.x86_64.rpm`): `sudo dnf install ./crew-<version>-1.x86_64.rpm`, or `sudo zypper install` it. Both put `crew` and `crew-desktop` in `/usr/bin` and crew in the applications menu, and bring GTK 3 and WebKitGTK 4.1 along; remove crew with `sudo apt remove crew` or `sudo dnf remove crew`. On other distributions, extract `crew-desktop-<version>-linux-amd64.tar.gz` and run `./install.sh`, which puts `crew` and `crew-desktop` in `~/.local/bin` and adds crew to the applications menu; the app needs GTK 3 and WebKitGTK 4.1.

## Updates

The app looks for a newer release of crew when it starts and twice a day while it runs, and shows **Update** at the bottom of the sidebar when there is one; **Settings › Updates** shows what's new, looks again (**Check now**) and turns the automatic look off. It asks GitHub only for the newest release, and sends nothing about you or your projects.

On Windows the app installs the update itself: **Update and restart** downloads the release's zip, checks it against the release's `SHA256SUMS`, replaces the app and the `crew.exe` beside it (when it has one there, as an installed crew does; runs going on keep using the old crew until they finish), and restarts. A copy that uses a crew from elsewhere (`CREW_BIN`, PATH) updates only the app. On macOS and Linux, **Get the installer** opens the release: install its package over the old one.

## Which crew it uses

The app runs the first of:

1. `CREW_BIN`, if set (an error if it doesn't point to a file);
2. `crew` next to the app's executable (on macOS, also in `Contents/Resources`);
3. `crew` on `PATH`;
4. `crew` in the usual install folders: `GOBIN`, `GOPATH/bin`, `~/go/bin`, `~/.local/bin`, `/usr/local/bin`, `/opt/homebrew/bin`, `/usr/bin`.

Hover the version in the footer to see which one it found.

## Environment

Agents run with the environment crew starts in, so they need your `PATH` and the variables your team file references (such as `${GITHUB_TOKEN}`). Apps started from the Dock, Finder or a desktop launcher on macOS and Linux don't get your shell's environment, so the app loads it at startup: it runs your login shell (`$SHELL -i -l`) once and copies its environment. Set `CREW_DESKTOP_SKIP_SHELL_ENV=1` to turn that off. On Windows, apps get your user environment already; restart the app after changing a variable.

When you add an MCP server, the app says which variables it reads and whether they are set in the app's environment, by name only; it never shows their values.

## Safety

Agents write the text the app shows, so the app treats it as untrusted:

- markdown from agents is rendered with raw HTML shown as text (except the `<details>` folds crew's own conversations use), links only to `http`, `https` and in-page anchors, and no images;
- the pages run under a content security policy that only loads the app's own files;
- files from runs are never opened with the system's default program, which could run them: they open in VS Code when it's installed, or are shown in the file manager;
- links open in your browser only for `http` and `https`;
- the app can run only `crew doctor`, `crew init`, `crew mcp` and `crew version` as commands; everything else goes through `crew api`.

Settings (your repositories, collapsed sections, drafts) are kept in `crew/desktop.json` in your user config folder (`%AppData%`, `~/Library/Application Support` or `~/.config`).

## Build

You need Go (the version in [go.mod](go.mod)), Node 22 or later, and the Wails CLI:

```sh
go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1
```

On Linux, also install the GTK and WebKitGTK development packages (`libgtk-3-dev libwebkit2gtk-4.1-dev` on Debian and Ubuntu). `wails doctor` checks all of this.

```sh
cd desktop
./package.sh            # builds the app and the crew CLI, archives them and builds the installer in build/dist/
wails dev               # runs the app with live reload; also serves it at http://localhost:34115
wails build             # just the app, in build/bin/
```

`package.sh` builds for the platform it runs on (on Windows, run it from Git Bash); on macOS it builds one app for Apple silicon and Intel. Before archiving, it checks that the crew CLI and the app start (the app without opening a window; on macOS both architectures, the Intel one when Rosetta is installed). Then it builds the system's installer: on Windows with NSIS's `makensis` ([packaging/windows/crew.nsi](packaging/windows/crew.nsi)), on macOS with `pkgbuild` and `productbuild` (the Xcode command line tools), and on Linux a `.deb` with `dpkg-deb` and an `.rpm` with `rpmbuild`. It skips an installer whose tool is missing, unless `CREW_INSTALLER=required`. The [desktop workflow](../.github/workflows/desktop.yml) runs it on Windows, macOS and Linux, then installs, checks and removes crew with each installer.

### Releasing

```sh
scripts/release.sh 1.2.3        # sets 1.2.3 in crew, the app and the extension; commits and tags v1.2.3
git push origin HEAD v1.2.3     # the release workflow publishes it
```

The [release workflow](../.github/workflows/release.yml) runs on a `v*` tag: it checks that the tag is the version in the code, builds and tries everything as the desktop workflow does, builds the crew CLI alone for Linux, macOS and Windows, and publishes a GitHub release with all of it and a `SHA256SUMS` file. Installed apps and extensions update from there.

Tests:

```sh
cd desktop/frontend && npm run check && npm test   # types, markdown safety, paths, diffs, run states
cd desktop && go test ./...                        # the crew api bridge, finding crew, links, settings
```

On Linux, add `-tags webkit2_41` to `go vet`, `go test` and `wails build` when only WebKitGTK 4.1 is installed (`package.sh` does this itself).

## How it is built

The app is a [Wails](https://wails.io) program: Go in this folder and a TypeScript frontend in [frontend](frontend).

- Go starts `crew api`, sends it requests and forwards the events it pushes to the frontend ([api.go](api.go)). It also finds crew ([crewbin.go](crewbin.go)), loads the login shell's environment ([shellenv_unix.go](shellenv_unix.go)), and opens folders, files, links and terminals ([open.go](open.go)).
- The frontend ([frontend/src](frontend/src)) draws the sidebar, repository pages, documents and dialogs. The run dashboard and team settings are the VS Code extension's own pages ([editors/vscode](../editors/vscode)), loaded in frames with a small stand-in for the VS Code webview API ([frontend/public/vs/shim.js](frontend/public/vs/shim.js)), so both stay the same in VS Code and here.
- The look is in [frontend/public](frontend/public): design tokens and colors in [theme.css](frontend/public/theme.css), the app's own views in [app.css](frontend/public/app.css), and the dashboard and settings pages restyled for the app (not for VS Code) in [vs/frame.css](frontend/public/vs/frame.css). The type is [Inter](https://rsms.me/inter/), bundled from `@fontsource-variable/inter` under the SIL Open Font License, which ships next to it as `fonts/OFL.txt`.
