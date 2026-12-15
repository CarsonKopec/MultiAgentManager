package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// version is the app's version, set at build time with -ldflags.
var version = "dev"

// App is bound to the frontend: its exported methods are what the page can
// call. It drives crew through `crew api` and offers the few things a page
// cannot do itself (dialogs, opening links and folders, terminals).
type App struct {
	ctx context.Context
	api *apiProc

	envReady chan struct{} // closed once the login shell's environment is loaded
	envErr   error

	mu       sync.Mutex
	crewPath string
	crewErr  error
	logs     []string

	files map[string]fileList

	notify bool // whether system notifications work here

	server string    // the server shown (crew api over SSH); "" for this computer
	link   *exec.Cmd // crew link, while the app keeps this computer linked

	upd updater

	// startMu orders startup against secondInstance, which Wails can call
	// before startup has run.
	startMu sync.Mutex
	// quitOnStart: the app is to quit, as soon as it has started. Set when
	// it starts with --quit (no other copy was running to quit) or another
	// copy asks it to quit; later requests are then ignored.
	quitOnStart bool
}

type fileList struct {
	at    time.Time
	files []string
}

// NewApp makes the app; startup finishes setting it up.
func NewApp() *App {
	a := &App{envReady: make(chan struct{}), files: map[string]fileList{}, server: readServers().Current}
	a.api = &apiProc{
		command: a.apiCommand,
		push: func(line string) {
			if a.ctx != nil {
				wruntime.EventsEmit(a.ctx, "crew:push", line)
			}
		},
		exited: func(err error) {
			a.logf("%v", err)
			if a.ctx != nil {
				wruntime.EventsEmit(a.ctx, "crew:exit", err.Error())
			}
		},
		log: func(line string) { a.logf("%s", line) },
	}
	return a
}

func (a *App) startup(ctx context.Context) {
	a.startMu.Lock()
	a.ctx = ctx
	quit := a.quitOnStart
	a.startMu.Unlock()
	if quit {
		wruntime.Quit(ctx)
		return
	}
	if exe := selfPath(); exe != "" {
		go removeOld(filepath.Dir(exe), filepath.Base(exe))
	}
	go func() {
		a.envErr = loadShellEnv()
		if a.envErr != nil {
			a.logf("could not read the login shell's environment: %v", a.envErr)
		}
		close(a.envReady)
		if host := readServers().Link; host != "" {
			if err := a.startLink(host); err != nil {
				a.logf("could not link this computer to %s: %v", host, err)
			}
		}
	}()
	if err := wruntime.InitializeNotifications(ctx); err == nil && wruntime.IsNotificationAvailable(ctx) {
		a.notify = true
		if runtime.GOOS == "darwin" {
			go func() { _, _ = wruntime.RequestNotificationAuthorization(ctx) }()
		}
		wruntime.OnNotificationResponse(ctx, func(r wruntime.NotificationResult) {
			if r.Error != nil {
				return
			}
			if run, _ := r.Response.UserInfo["run"].(string); run != "" {
				wruntime.WindowShow(ctx)
				wruntime.WindowUnminimise(ctx)
				wruntime.EventsEmit(ctx, "crew:open-run", run)
			}
		})
	}
}

func (a *App) shutdown(ctx context.Context) {
	a.api.Close()
	a.stopLink()
	if a.notify {
		wruntime.CleanupNotifications(ctx)
	}
}

// secondInstance brings the window forward when the app is opened again,
// or quits when that start asked it to (--quit, as the installer does).
func (a *App) secondInstance(args []string) {
	quit := slices.Contains(args, quitFlag)
	a.startMu.Lock()
	ctx := a.ctx
	if quit {
		if a.quitOnStart {
			// Quitting already (setup asks again while it waits).
			a.startMu.Unlock()
			return
		}
		// While the app is still starting, startup quits once it runs.
		a.quitOnStart = true
	}
	a.startMu.Unlock()
	if ctx == nil {
		return
	}
	if quit {
		wruntime.Quit(ctx)
		return
	}
	wruntime.WindowUnminimise(ctx)
	wruntime.WindowShow(ctx)
}

// crew finds the crew program once the environment is loaded, and again
// after a failure (it may have been installed since).
func (a *App) crew() (string, error) {
	<-a.envReady
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.crewPath != "" && isFile(a.crewPath) {
		return a.crewPath, nil
	}
	a.crewPath, a.crewErr = findCrew()
	if a.crewErr != nil {
		a.crewPath = ""
	}
	return a.crewPath, a.crewErr
}

func (a *App) logf(format string, args ...any) {
	line := time.Now().Format("15:04:05 ") + fmt.Sprintf(format, args...)
	a.mu.Lock()
	a.logs = append(a.logs, line)
	if len(a.logs) > 500 {
		a.logs = a.logs[len(a.logs)-500:]
	}
	a.mu.Unlock()
}

// ---- bound methods ----------------------------------------------------------

// Info says where crew is and what the app runs on.
type Info struct {
	Version   string `json:"version"`
	Platform  string `json:"platform"`
	Crew      string `json:"crew"`
	CrewError string `json:"crew_error"`
	VSCode    bool   `json:"vscode"`
	Notify    bool   `json:"notify"`
	Backdrop  bool   `json:"backdrop"`
	// Server is the server shown, "" for this computer.
	Server string `json:"server,omitempty"`
}

// Info reports the app's setup; it waits for the environment to load.
func (a *App) Info() Info {
	p, err := a.crew()
	in := Info{Version: version, Platform: runtime.GOOS, Crew: p, VSCode: haveVSCode(), Notify: a.notify, Backdrop: hasBackdrop(), Server: a.remote()}
	if err != nil {
		in.CrewError = err.Error()
	}
	if in.Server != "" {
		in.Crew, in.CrewError = "crew on "+in.Server+" (over SSH)", ""
	}
	return in
}

// Call sends one request to `crew api`: params and the result are JSON.
func (a *App) Call(method string, params string, timeoutMs int) (string, error) {
	if method == "" {
		return "", errors.New("no method")
	}
	res, err := a.api.Call(method, json.RawMessage(params), time.Duration(timeoutMs)*time.Millisecond)
	if err != nil {
		return "", err
	}
	return string(res), nil
}

// Reconnect looks for crew again and restarts `crew api`.
func (a *App) Reconnect() Info {
	a.mu.Lock()
	a.crewPath, a.crewErr = "", nil
	a.mu.Unlock()
	a.api.restart()
	return a.Info()
}

// Logs returns the app's recent diagnostic lines.
func (a *App) Logs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.logs...)
}

// PickFolder asks for a folder and returns the root of the git repository
// it is in.
func (a *App) PickFolder(title string) (string, error) {
	if host := a.remote(); host != "" {
		return "", fmt.Errorf("folders on %s cannot be browsed from here; type the folder's path", host)
	}
	dir, err := wruntime.OpenDirectoryDialog(a.ctx, wruntime.OpenDialogOptions{Title: title})
	if err != nil || dir == "" {
		return "", err
	}
	return a.RepoRoot(dir)
}

// RepoRoot returns the top folder of the git repository dir is in.
func (a *App) RepoRoot(dir string) (string, error) {
	<-a.envReady
	if host := a.remote(); host != "" {
		return a.remoteRepoRoot(host, dir)
	}
	if !isDir(dir) {
		return "", fmt.Errorf("%s is not a folder", dir)
	}
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = dir
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s is not inside a git repository; crew works on git repositories", dir)
	}
	return filepath.Clean(strings.TrimSpace(string(out))), nil
}

// RepoFiles lists a repository's files (tracked and untracked, not ignored)
// for @path suggestions. Lists are kept for 30 seconds.
func (a *App) RepoFiles(repo string) ([]string, error) {
	<-a.envReady
	a.mu.Lock()
	hit, ok := a.files[repo]
	a.mu.Unlock()
	if ok && time.Since(hit.at) < 30*time.Second {
		return hit.files, nil
	}
	var out []byte
	var err error
	if host := a.remote(); host != "" {
		out, err = a.remoteFiles(host, repo)
	} else {
		if !isDir(repo) {
			return nil, fmt.Errorf("%s is not a folder", repo)
		}
		cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
		cmd.Dir = repo
		hideWindow(cmd)
		out, err = cmd.Output()
	}
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var files []string
	for _, f := range bytes.Split(out, []byte{0}) {
		if s := string(f); s != "" && !seen[s] {
			seen[s] = true
			files = append(files, s)
		}
	}
	a.mu.Lock()
	a.files[repo] = fileList{time.Now(), files}
	a.mu.Unlock()
	return files, nil
}

// CrewOutput is what a crew command printed and how it exited.
type CrewOutput struct {
	Output string `json:"output"`
	Code   int    `json:"code"`
}

// crewCommands are the commands the page may run directly; everything else
// goes through `crew api`.
var crewCommands = map[string]bool{"doctor": true, "init": true, "mcp": true, "version": true}

// RunCrew runs a crew command in dir and returns its output.
func (a *App) RunCrew(args []string, dir string) (CrewOutput, error) {
	if len(args) == 0 || !crewCommands[args[0]] {
		return CrewOutput{}, fmt.Errorf("the app does not run crew %s", strings.Join(args, " "))
	}
	if host := a.remote(); host != "" {
		return a.remoteCrew(host, args, dir)
	}
	bin, err := a.crew()
	if err != nil {
		return CrewOutput{}, err
	}
	if dir != "" && !isDir(dir) {
		return CrewOutput{}, fmt.Errorf("%s is not a folder", dir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	res := CrewOutput{Output: string(out)}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		res.Code = ee.ExitCode()
	case err != nil:
		return res, err
	}
	return res, nil
}

// OpenURL opens an http or https link in the default browser.
func (a *App) OpenURL(link string) error {
	u, err := webLink(link)
	if err != nil {
		return err
	}
	return openWithSystem(u)
}

// OpenFolder opens a folder in the file manager.
func (a *App) OpenFolder(dir string) error {
	if host := a.remote(); host != "" {
		return a.onServerError(host, dir)
	}
	if !isDir(dir) {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return openWithSystem(dir)
}

// OpenFile opens a file at a line in VS Code when it is installed, and
// otherwise shows it in the file manager. Files are never run.
func (a *App) OpenFile(path string, line int) error {
	if host := a.remote(); host != "" {
		return a.onServerError(host, path)
	}
	if !isFile(path) {
		return fmt.Errorf("%s is not a file", path)
	}
	if haveVSCode() {
		return openWithSystem(editorLink(path, line))
	}
	return revealFile(path)
}

// OpenTerminal opens a terminal attached to a run (crew attach).
func (a *App) OpenTerminal(run, dir string) error {
	if host := a.remote(); host != "" {
		return a.remoteTerminal(host, run, dir)
	}
	bin, err := a.crew()
	if err != nil {
		return err
	}
	return openTerminal(bin, run, dir)
}

// CopyText puts text on the clipboard.
func (a *App) CopyText(text string) error {
	return wruntime.ClipboardSetText(a.ctx, text)
}

// SetTitle sets the window title.
func (a *App) SetTitle(title string) {
	wruntime.WindowSetTitle(a.ctx, title)
}

// Notify shows a system notification; clicking it opens the run.
func (a *App) Notify(id, title, body, run string) error {
	if !a.notify {
		return errors.New("notifications are not available")
	}
	return wruntime.SendNotification(a.ctx, wruntime.NotificationOptions{ID: id, Title: title, Body: body, Data: map[string]interface{}{"run": run}})
}

// ---- settings ---------------------------------------------------------------

func settingsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "crew", "desktop.json"), nil
}

// placeSettings is the settings file of the place shown: each server keeps
// its own projects and page state.
func (a *App) placeSettings() (string, error) {
	p, err := settingsPath()
	if err != nil {
		return "", err
	}
	if host := a.remote(); host != "" {
		safe := strings.Map(func(r rune) rune {
			if r == '.' || r == '-' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				return r
			}
			return '_'
		}, host)
		p = filepath.Join(filepath.Dir(p), "desktop-"+safe+".json")
	}
	return p, nil
}

// LoadSettings returns the page's saved settings (JSON), or "{}".
func (a *App) LoadSettings() string {
	p, err := a.placeSettings()
	if err != nil {
		return "{}"
	}
	b, err := os.ReadFile(p)
	if err != nil || !json.Valid(b) {
		return "{}"
	}
	return string(b)
}

// SaveSettings stores the page's settings (JSON).
func (a *App) SaveSettings(data string) error {
	if len(data) > 1<<20 || !json.Valid([]byte(data)) {
		return errors.New("settings must be JSON under 1 MB")
	}
	p, err := a.placeSettings()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(data), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// EnvSet reports which of the named environment variables are set, for
// telling the operator what a new MCP server still needs. It never returns
// values.
func (a *App) EnvSet(names []string) map[string]bool {
	<-a.envReady
	out := map[string]bool{}
	for _, n := range names {
		if n == "" || len(names) > 50 {
			continue
		}
		_, ok := os.LookupEnv(n)
		out[n] = ok
	}
	return out
}
