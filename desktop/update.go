package main

// Updates from crew's GitHub releases. The app asks GitHub for the newest
// release and, on Windows, installs it itself: it downloads the release's
// archive for this system, checks it against the release's SHA256SUMS, and
// puts the new app (and the crew program, when the app keeps one beside it)
// in place of the running ones. Windows lets a running program be renamed but
// not overwritten, so each old file is moved aside first and removed the
// next time the app starts. Elsewhere the release page has the installer.

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// releaseRepo is the GitHub repository crew is released from; the release
// build sets it to the repository it builds with -ldflags.
var releaseRepo = "CarsonKopec/MultiAgentManager"

// releaseAPI is GitHub's API; tests point it at a local server.
var releaseAPI = "https://api.github.com"

const (
	// sumsName is the release file listing each other file's SHA-256.
	sumsName = "SHA256SUMS"
	// maxDownload bounds an archive's size, so a wrong link cannot fill the disk.
	maxDownload = 512 << 20
	// waitFlag starts the app once the process with the given ID has quit:
	// RestartApp uses it, as the app runs one window at a time.
	waitFlag = "--wait-pid"
	// quitFlag, given to a second start of the app, asks the running one to
	// quit: the Windows installer closes the app with it.
	quitFlag = "--quit"
)

// Update describes the newest release next to this app's version.
type Update struct {
	Current string `json:"current"`
	// Latest is the newest release's version; empty when none is published.
	Latest    string `json:"latest"`
	Newer     bool   `json:"newer"`
	URL       string `json:"url"`
	Notes     string `json:"notes"`
	Published string `json:"published"`
	// CanInstall says the app installs it itself; otherwise the release page
	// has its installer.
	CanInstall bool  `json:"can_install"`
	Size       int64 `json:"size"`
	// Installed says it is in place and runs once the app restarts.
	Installed bool `json:"installed"`
}

type release struct {
	Tag       string         `json:"tag_name"`
	URL       string         `json:"html_url"`
	Body      string         `json:"body"`
	Published string         `json:"published_at"`
	Assets    []releaseAsset `json:"assets"`
}

type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

func (r *release) asset(name string) *releaseAsset {
	for i := range r.Assets {
		if r.Assets[i].Name == name {
			return &r.Assets[i]
		}
	}
	return nil
}

// updater keeps what the app knows about updates between calls.
type updater struct {
	mu        sync.Mutex // one install at a time
	installed string     // the version put in place, waiting for a restart
}

// CheckUpdate asks GitHub for the newest release.
func (a *App) CheckUpdate() (Update, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rel, err := latestRelease(ctx)
	if err != nil || rel == nil {
		return Update{Current: version}, err
	}
	u := describeUpdate(rel, version, runtime.GOOS, runtime.GOARCH)
	a.upd.mu.Lock()
	u.Installed = u.Latest != "" && a.upd.installed == u.Latest
	a.upd.mu.Unlock()
	return u, nil
}

// InstallUpdate downloads the newest release and puts it in place of this
// app; it runs once the app restarts (RestartApp).
func (a *App) InstallUpdate() (Update, error) {
	if !a.upd.mu.TryLock() {
		return Update{Current: version}, errors.New("an update is already being installed")
	}
	defer a.upd.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	rel, err := latestRelease(ctx)
	if err != nil {
		return Update{Current: version}, err
	}
	if rel == nil {
		return Update{Current: version}, errors.New("no release of crew is published yet")
	}
	u := describeUpdate(rel, version, runtime.GOOS, runtime.GOARCH)
	switch {
	case a.upd.installed != "" && a.upd.installed == u.Latest:
		u.Installed = true
		return u, nil
	case !u.Newer:
		return u, fmt.Errorf("this app is up to date (%s)", version)
	case !u.CanInstall:
		return u, fmt.Errorf("the app cannot install crew %s itself here; download its installer from %s", u.Latest, u.URL)
	}
	exe := selfPath()
	if exe == "" {
		return u, errors.New("could not tell where this app is")
	}
	name := archiveName(u.Latest, runtime.GOOS, runtime.GOARCH)
	sums, err := download(ctx, rel.asset(sumsName).URL, 1<<20, nil)
	if err != nil {
		return u, fmt.Errorf("could not read the release's checksums: %w", err)
	}
	want, ok := checksumFor(sums, name)
	if !ok {
		return u, fmt.Errorf("the release's %s does not list %s", sumsName, name)
	}
	asset := rel.asset(name)
	a.logf("downloading %s (%d bytes)", asset.URL, asset.Size)
	data, err := download(ctx, asset.URL, maxDownload, func(done int64) {
		if a.ctx != nil {
			wruntime.EventsEmit(a.ctx, "crew:update-progress", done, asset.Size)
		}
	})
	if err != nil {
		return u, fmt.Errorf("could not download %s: %w", name, err)
	}
	if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != want {
		return u, fmt.Errorf("the downloaded %s does not match the release's checksum, so nothing was changed; try again", name)
	}
	dir, base := filepath.Split(exe)
	replaced, err := applyArchive(data, filepath.Clean(dir), base)
	if err != nil {
		return u, err
	}
	a.logf("installed crew %s in %s (%s)", u.Latest, dir, strings.Join(replaced, ", "))
	markInstalled(filepath.Clean(dir), u.Latest)
	a.upd.installed = u.Latest
	u.Installed = true
	return u, nil
}

// RestartApp starts the app again once this one has quit, so an update put
// in place runs.
func (a *App) RestartApp() error {
	exe := selfPath()
	if exe == "" {
		return errors.New("could not tell where this app is")
	}
	cmd := exec.Command(exe, waitFlag, strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not start the app again: %w", err)
	}
	_ = cmd.Process.Release()
	if a.ctx != nil {
		wruntime.Quit(a.ctx)
	}
	return nil
}

// latestRelease returns the newest published release, or nil when the
// repository has none.
func latestRelease(ctx context.Context) (*release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseAPI+"/repos/"+releaseRepo+"/releases/latest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "crew-desktop/"+version)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach GitHub to look for updates: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return nil, errors.New("GitHub is limiting how often this computer can look for updates; try again in an hour")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("GitHub answered %s when asked for crew's newest release", resp.Status)
	}
	var rel release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("could not read crew's newest release: %w", err)
	}
	return &rel, nil
}

// describeUpdate compares a release with the app's version, and says whether
// the app can install it on this system.
func describeUpdate(rel *release, current, goos, goarch string) Update {
	u := Update{Current: current, Latest: strings.TrimPrefix(rel.Tag, "v"), URL: rel.URL, Notes: rel.Body, Published: rel.Published}
	cur, ok1 := parseVersion(current)
	lat, ok2 := parseVersion(rel.Tag)
	u.Newer = ok1 && ok2 && compareVersions(lat, cur) > 0
	if a := rel.asset(archiveName(u.Latest, goos, goarch)); a != nil {
		u.Size = a.Size
		u.CanInstall = goos == "windows" && rel.asset(sumsName) != nil
	}
	return u
}

// archiveName is the release file with the app for a system, as package.sh
// names it.
func archiveName(ver, goos, goarch string) string {
	switch goos {
	case "windows":
		return fmt.Sprintf("crew-desktop-%s-windows-%s.zip", ver, goarch)
	case "darwin":
		return fmt.Sprintf("crew-desktop-%s-darwin-universal.zip", ver)
	default:
		return fmt.Sprintf("crew-desktop-%s-%s-%s.tar.gz", ver, goos, goarch)
	}
}

// parseVersion reads 1.2.3 (or v1.2.3, ignoring a -suffix).
func parseVersion(s string) ([3]int, bool) {
	var v [3]int
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func compareVersions(a, b [3]int) int {
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// checksumFor finds a file's SHA-256 in sha256sum's output.
func checksumFor(sums []byte, name string) (string, bool) {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), true
		}
	}
	return "", false
}

// download reads a URL into memory, refusing more than limit bytes.
func download(ctx context.Context, url string, limit int64, progress func(done int64)) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "crew-desktop/"+version)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the download answered %s", resp.Status)
	}
	var buf bytes.Buffer
	r := io.LimitReader(resp.Body, limit+1)
	chunk := make([]byte, 256<<10)
	last := time.Time{}
	for {
		n, err := r.Read(chunk)
		buf.Write(chunk[:n])
		if progress != nil && time.Since(last) > 150*time.Millisecond {
			progress(int64(buf.Len()))
			last = time.Now()
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if int64(buf.Len()) > limit {
		return nil, fmt.Errorf("the download is larger than %d MB", limit>>20)
	}
	if progress != nil {
		progress(int64(buf.Len()))
	}
	return buf.Bytes(), nil
}

// applyArchive puts the app from a release's zip in place of exe (in dir),
// and the crew program beside it when the app keeps one there. Both new
// files are written before either old one moves, so a failure leaves the
// app as it was.
func applyArchive(archive []byte, dir, exe string) ([]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, fmt.Errorf("the downloaded archive is not a zip: %w", err)
	}
	const crew = "crew.exe" // the Windows archive's, which is the one installed this way
	targets := map[string]string{"crew-desktop.exe": exe}
	if isFile(filepath.Join(dir, crew)) {
		targets[crew] = crew
	}
	var staged []string // the .new files, removed if anything fails
	cleanup := func() {
		for _, p := range staged {
			_ = os.Remove(p)
		}
	}
	type swap struct{ path, next string }
	var swaps []swap
	for _, f := range zr.File {
		name, ok := targets[path.Base(f.Name)]
		if !ok || f.FileInfo().IsDir() {
			continue
		}
		delete(targets, path.Base(f.Name))
		dst := filepath.Join(dir, name)
		next := dst + ".new"
		staged = append(staged, next)
		if err := extract(f, next); err != nil {
			cleanup()
			return nil, fmt.Errorf("could not write %s: %w", next, err)
		}
		swaps = append(swaps, swap{dst, next})
	}
	if _, missing := targets["crew-desktop.exe"]; missing {
		cleanup()
		return nil, errors.New("the downloaded archive has no crew-desktop.exe")
	}
	var undo []func()
	var done []string
	for _, s := range swaps {
		u, err := swapIn(s.path, s.next)
		if err != nil {
			for i := len(undo) - 1; i >= 0; i-- {
				undo[i]()
			}
			cleanup()
			return nil, fmt.Errorf("could not replace %s: %w", s.path, err)
		}
		undo = append(undo, u)
		done = append(done, filepath.Base(s.path))
	}
	return done, nil
}

func extract(f *zip.File, dst string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(rc, maxDownload)); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// swapIn moves next to path, moving the file at path aside first (a running
// program can be renamed, not replaced). undo puts the old file back.
func swapIn(path, next string) (undo func(), err error) {
	old := fmt.Sprintf("%s.%d.old", path, time.Now().UnixNano())
	moved := true
	if err := os.Rename(path, old); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		moved = false
	}
	if err := os.Rename(next, path); err != nil {
		if moved {
			_ = os.Rename(old, path)
		}
		return nil, err
	}
	return func() {
		_ = os.Remove(path)
		if moved {
			_ = os.Rename(old, path)
		}
	}, nil
}

// removeOld deletes the files an update moved aside, once nothing runs them.
func removeOld(dir, exe string) {
	for _, name := range []string{exe, "crew.exe"} {
		old, _ := filepath.Glob(filepath.Join(dir, name+".*.old"))
		for _, p := range old {
			_ = os.Remove(p)
		}
	}
}
