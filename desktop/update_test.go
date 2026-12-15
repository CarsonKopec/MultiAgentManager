package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAndCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"0.4.0", "0.3.9", 1},
		{"v0.4.0", "0.4.0", 0},
		{"0.10.0", "0.9.9", 1},
		{"1.0.0-rc1", "1.0.0", 0},
		{"0.3.4", "0.4.0", -1},
	} {
		a, ok1 := parseVersion(c.a)
		b, ok2 := parseVersion(c.b)
		if !ok1 || !ok2 {
			t.Fatalf("%s or %s did not parse", c.a, c.b)
		}
		if got := compareVersions(a, b); got != c.want {
			t.Errorf("compare(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	for _, bad := range []string{"dev", "", "1.2", "1.2.x", "1.2.3.4"} {
		if _, ok := parseVersion(bad); ok {
			t.Errorf("%q parsed as a version", bad)
		}
	}
}

func TestChecksumFor(t *testing.T) {
	sums := []byte(strings.Repeat("a", 64) + "  crew-desktop-0.4.0-windows-amd64.zip\n" +
		strings.Repeat("B", 64) + " *crew_0.4.0_amd64.deb\n" +
		"short  other\n")
	if got, ok := checksumFor(sums, "crew-desktop-0.4.0-windows-amd64.zip"); !ok || got != strings.Repeat("a", 64) {
		t.Errorf("zip: %q %v", got, ok)
	}
	if got, ok := checksumFor(sums, "crew_0.4.0_amd64.deb"); !ok || got != strings.Repeat("b", 64) {
		t.Errorf("binary-mode line: %q %v", got, ok)
	}
	if _, ok := checksumFor(sums, "other"); ok {
		t.Error("a malformed line counted")
	}
}

func testRelease() *release {
	return &release{
		Tag: "v0.4.0", URL: "https://github.com/o/r/releases/tag/v0.4.0", Body: "notes", Published: "2026-12-15T00:00:00Z",
		Assets: []releaseAsset{
			{Name: "crew-desktop-0.4.0-windows-amd64.zip", URL: "https://x/win.zip", Size: 1200},
			{Name: "crew-desktop-0.4.0-darwin-universal.zip", URL: "https://x/mac.zip", Size: 1300},
			{Name: "SHA256SUMS", URL: "https://x/sums"},
		},
	}
}

func TestDescribeUpdate(t *testing.T) {
	u := describeUpdate(testRelease(), "0.3.4", "windows", "amd64")
	if !u.Newer || !u.CanInstall || u.Latest != "0.4.0" || u.Size != 1200 || u.Notes != "notes" {
		t.Errorf("windows: %+v", u)
	}
	if u := describeUpdate(testRelease(), "0.3.4", "darwin", "arm64"); !u.Newer || u.CanInstall {
		t.Errorf("macOS installs from the release page: %+v", u)
	}
	if u := describeUpdate(testRelease(), "0.4.0", "windows", "amd64"); u.Newer {
		t.Errorf("same version is not newer: %+v", u)
	}
	if u := describeUpdate(testRelease(), "dev", "windows", "amd64"); u.Newer {
		t.Errorf("a dev build is never offered updates: %+v", u)
	}
	rel := testRelease()
	rel.Assets = rel.Assets[:2]
	if u := describeUpdate(rel, "0.3.4", "windows", "amd64"); u.CanInstall {
		t.Errorf("no checksums, no install: %+v", u)
	}
	if u := describeUpdate(testRelease(), "0.3.4", "windows", "arm64"); u.CanInstall {
		t.Errorf("no archive for this system: %+v", u)
	}
}

func TestLatestRelease(t *testing.T) {
	var path, agent string
	found := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, agent = r.URL.Path, r.Header.Get("User-Agent")
		if !found {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v0.4.0", "html_url": "u", "assets": []map[string]any{{"name": "SHA256SUMS", "browser_download_url": "s", "size": 3}}})
	}))
	defer srv.Close()
	defer func(api, repo string) { releaseAPI, releaseRepo = api, repo }(releaseAPI, releaseRepo)
	releaseAPI, releaseRepo = srv.URL, "owner/repo"

	rel, err := latestRelease(context.Background())
	if err != nil || rel == nil || rel.Tag != "v0.4.0" || rel.asset("SHA256SUMS") == nil {
		t.Fatalf("latest: %+v %v", rel, err)
	}
	if path != "/repos/owner/repo/releases/latest" || !strings.HasPrefix(agent, "crew-desktop/") {
		t.Errorf("asked %s as %q", path, agent)
	}
	found = false
	if rel, err := latestRelease(context.Background()); rel != nil || err != nil {
		t.Errorf("no releases yet: %+v %v", rel, err)
	}
}

func TestDownloadLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 1000))
	}))
	defer srv.Close()
	var last int64
	data, err := download(context.Background(), srv.URL, 1000, func(n int64) { last = n })
	if err != nil || len(data) != 1000 || last != 1000 {
		t.Fatalf("download: %d bytes, progress %d, %v", len(data), last, err)
	}
	if _, err := download(context.Background(), srv.URL, 999, nil); err == nil {
		t.Error("a download over the limit was accepted")
	}
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestApplyArchive(t *testing.T) {
	archive := zipOf(t, map[string]string{
		"crew-desktop-0.4.0-windows-amd64/crew-desktop.exe": "new app",
		"crew-desktop-0.4.0-windows-amd64/crew.exe":         "new crew",
	})

	// An installed copy: the app keeps crew beside it, and both are replaced.
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "crew.exe"), []byte("old crew"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "my-crew.exe"), []byte("old app"), 0o755)
	done, err := applyArchive(archive, dir, "my-crew.exe")
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 2 || read(t, filepath.Join(dir, "my-crew.exe")) != "new app" || read(t, filepath.Join(dir, "crew.exe")) != "new crew" {
		t.Fatalf("replaced %v", done)
	}
	old, _ := filepath.Glob(filepath.Join(dir, "*.old"))
	if len(old) != 2 {
		t.Fatalf("the old files should be moved aside: %v", old)
	}
	removeOld(dir, "my-crew.exe")
	if old, _ := filepath.Glob(filepath.Join(dir, "*.old")); len(old) != 0 {
		t.Errorf("left %v", old)
	}

	// A copy that uses crew from elsewhere: only the app changes.
	dir = t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "crew-desktop.exe"), []byte("old app"), 0o755)
	if done, err := applyArchive(archive, dir, "crew-desktop.exe"); err != nil || len(done) != 1 {
		t.Fatalf("%v %v", done, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "crew.exe")); err == nil {
		t.Error("crew.exe was added next to an app that does not keep one")
	}

	// An archive without the app changes nothing.
	dir = t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "crew-desktop.exe"), []byte("old app"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "crew.exe"), []byte("old crew"), 0o755)
	if _, err := applyArchive(zipOf(t, map[string]string{"x/crew.exe": "new crew"}), dir, "crew-desktop.exe"); err == nil {
		t.Fatal("an archive without the app was applied")
	}
	if read(t, filepath.Join(dir, "crew.exe")) != "old crew" || read(t, filepath.Join(dir, "crew-desktop.exe")) != "old app" {
		t.Error("files changed after a failed update")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.new")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if _, err := applyArchive([]byte("not a zip"), dir, "crew-desktop.exe"); err == nil {
		t.Error("a broken archive was applied")
	}
}

// Setup asks a running crew to quit before replacing it; Wails can pass that
// on before startup has run, and the app must not drop it.
func TestQuitAskedWhileStarting(t *testing.T) {
	a := &App{}
	a.secondInstance([]string{"--something"})
	if a.quitOnStart {
		t.Fatal("a second start without --quit made the app quit")
	}
	a.secondInstance([]string{quitFlag})
	if !a.quitOnStart {
		t.Fatal("--quit while starting was dropped; startup would not quit")
	}
	a.secondInstance([]string{quitFlag}) // asked again while quitting: ignored
}
