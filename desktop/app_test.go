package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary stands in for `crew api` when this variable is set.
const fakeEnv = "CREW_DESKTOP_FAKE_API"

func TestMain(m *testing.M) {
	if os.Getenv(fakeSSHEnv) == "1" {
		fakeSSH()
	}
	if os.Getenv(fakeEnv) == "1" {
		fakeAPI()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeAPI answers like `crew api`: echo returns its params, fail errors,
// push sends a run event first, exit dies without answering, and slow
// never answers.
func fakeAPI() {
	sc := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "echo":
			_ = out.Encode(map[string]any{"id": req.ID, "result": req.Params})
		case "fail":
			_ = out.Encode(map[string]any{"id": req.ID, "error": "no such run"})
		case "push":
			_ = out.Encode(map[string]any{"run": "r-1", "event": map[string]any{"type": "run.status"}})
			_ = out.Encode(map[string]any{"id": req.ID, "result": nil})
		case "exit":
			fmt.Fprintln(os.Stderr, "boom")
			os.Exit(3)
		case "slow":
		}
	}
}

func fakeProc(t *testing.T) (*apiProc, *[]string, *[]error) {
	t.Helper()
	t.Setenv(fakeEnv, "1")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var pushed []string
	var exits []error
	p := &apiProc{
		command: func() (*exec.Cmd, error) { return exec.Command(self, "api"), nil },
		push:    func(line string) { mu.Lock(); pushed = append(pushed, line); mu.Unlock() },
		exited:  func(err error) { mu.Lock(); exits = append(exits, err); mu.Unlock() },
	}
	t.Cleanup(p.Close)
	return p, &pushed, &exits
}

func TestAPICalls(t *testing.T) {
	p, pushed, _ := fakeProc(t)
	res, err := p.Call("echo", json.RawMessage(`{"run":"r-1"}`), 10*time.Second)
	if err != nil || string(res) != `{"run":"r-1"}` {
		t.Fatalf("echo: %s %v", res, err)
	}
	if _, err := p.Call("fail", nil, 10*time.Second); err == nil || err.Error() != "no such run" {
		t.Fatalf("fail: %v", err)
	}
	res, err = p.Call("push", nil, 10*time.Second)
	if err != nil || string(res) != "null" {
		t.Fatalf("push: %s %v", res, err)
	}
	if len(*pushed) != 1 || !strings.Contains((*pushed)[0], `"run":"r-1"`) {
		t.Fatalf("pushed lines: %v", *pushed)
	}
	// Concurrent calls each get their own answer.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			want := fmt.Sprintf(`{"n":%d}`, i)
			res, err := p.Call("echo", json.RawMessage(want), 10*time.Second)
			if err != nil || string(res) != want {
				t.Errorf("call %d: %s %v", i, res, err)
			}
		}(i)
	}
	wg.Wait()
}

func TestAPITimeoutAndRestart(t *testing.T) {
	p, _, exits := fakeProc(t)
	if _, err := p.Call("slow", nil, 200*time.Millisecond); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("slow: %v", err)
	}
	_, err := p.Call("exit", nil, 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("a request in flight when crew exits should fail with its stderr: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(*exits) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(*exits) != 1 {
		t.Fatalf("exits reported: %v", *exits)
	}
	// The next call starts a fresh process.
	if res, err := p.Call("echo", json.RawMessage(`{}`), 10*time.Second); err != nil || string(res) != "{}" {
		t.Fatalf("after restart: %s %v", res, err)
	}
	p.Close()
	if _, err := p.Call("echo", nil, time.Second); err != errClosed {
		t.Fatalf("after close: %v", err)
	}
}

func TestFindCrew(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, crewName())
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREW_BIN", bin)
	got, err := findCrew()
	if err != nil || !samePath(got, bin) {
		t.Fatalf("CREW_BIN: %q %v", got, err)
	}
	t.Setenv("CREW_BIN", filepath.Join(dir, "missing"))
	if _, err := findCrew(); err == nil || !strings.Contains(err.Error(), "CREW_BIN") {
		t.Fatalf("a missing CREW_BIN should say so: %v", err)
	}
	t.Setenv("CREW_BIN", "")
	t.Setenv("PATH", dir)
	t.Setenv("GOBIN", "")
	t.Setenv("GOPATH", "")
	got, err = findCrew()
	if err != nil || !samePath(got, bin) {
		t.Fatalf("PATH: %q %v", got, err)
	}
}

func TestShellEnvOutput(t *testing.T) {
	out := []byte("motd from .zshrc\n__M__{\"PATH\":\"/opt/bin:/usr/bin\",\"TOKEN\":\"x\"}__M__trailing")
	env, err := parseEnvOutput(out, "__M__")
	if err != nil || env["PATH"] != "/opt/bin:/usr/bin" || env["TOKEN"] != "x" {
		t.Fatalf("%v %v", env, err)
	}
	if _, err := parseEnvOutput([]byte("__M__{\"PATH\""), "__M__"); err == nil {
		t.Error("cut-short output was accepted")
	}
	if _, err := parseEnvOutput([]byte("nothing"), "__M__"); err == nil {
		t.Error("output without markers was accepted")
	}
}

func TestLinks(t *testing.T) {
	for _, ok := range []string{"https://github.com/o/r/pull/7", "http://localhost:8080/job/1"} {
		if _, err := webLink(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"file:///etc/passwd", "javascript:alert(1)", "C:\\Windows\\notepad.exe", "vscode://file/x", "https://", "ms-settings:"} {
		if _, err := webLink(bad); err == nil {
			t.Errorf("%s was accepted as a web link", bad)
		}
	}
	p, want := "/home/me/my repo/main.go", "vscode://file/home/me/my%20repo/main.go:12"
	if runtime.GOOS == "windows" {
		p, want = `C:\Users\me\my repo\main.go`, "vscode://file/C:/Users/me/my%20repo/main.go:12"
	}
	if got := editorLink(p, 12); got != want {
		t.Errorf("editor link %q, want %q", got, want)
	}
	if !runID.MatchString("r-20261202-wnnwvy") || runID.MatchString("r-1; rm -rf /") || runID.MatchString("--help") {
		t.Error("run id check")
	}
}

func TestRunCrewAllowlist(t *testing.T) {
	a := NewApp()
	close(a.envReady)
	for _, args := range [][]string{{}, {"api"}, {"delete", "r-1"}, {"prune", "--all"}, {"runner", "--run", "r-1"}} {
		if _, err := a.RunCrew(args, ""); err == nil {
			t.Errorf("crew %v should be refused", args)
		}
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	a := NewApp()
	if got := a.LoadSettings(); got != "{}" {
		t.Fatalf("fresh settings %q", got)
	}
	if err := a.SaveSettings(`{"projects":["/r"]}`); err != nil {
		t.Fatal(err)
	}
	if got := a.LoadSettings(); got != `{"projects":["/r"]}` {
		t.Fatalf("saved settings %q", got)
	}
	if err := a.SaveSettings("not json"); err == nil {
		t.Error("invalid settings were saved")
	}
}
