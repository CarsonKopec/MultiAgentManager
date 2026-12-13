package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// configHere points crew's settings folder, in this process and the ones it
// starts, at a temporary folder.
func configHere(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	vars := []string{"APPDATA", "XDG_CONFIG_HOME", "HOME"}
	env := os.Environ()
	for _, v := range vars {
		t.Setenv(v, dir)
		env = append(env, v+"="+dir)
	}
	return env
}

func TestLinkLockOnePerUser(t *testing.T) {
	configHere(t)
	if linkRunning() {
		t.Fatal("crew link counts as running before any started")
	}
	unlock, err := linkLock()
	if err != nil {
		t.Fatal(err)
	}
	if !linkRunning() {
		t.Error("crew link does not count as running while it holds the lock")
	}
	if _, err := linkLock(); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("a second crew link started: %v", err)
	}
	unlock()
	if linkRunning() {
		t.Error("crew link still counts as running after it stopped")
	}
	unlock, err = linkLock()
	if err != nil {
		t.Fatalf("crew link could not start again: %v", err)
	}
	unlock()
}

// A crew link that is killed, as the app's is when the app stops, must not
// keep the next one from starting. (With a unix socket as the lock, Windows
// left a file behind that nothing could remove.)
func TestLinkLockGoesWithAKilledLink(t *testing.T) {
	env := configHere(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "link") // no server: it runs scheduled jobs until stopped
	cmd.Env = append(env, "CREW_TEST_AS_CREW=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); !linkRunning(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("crew link did not start: %s", out.String())
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	// The OS lets go of a dead process's locks, though not always at once.
	var unlock func()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if unlock, err = linkLock(); err == nil || time.Now().After(deadline) {
			break
		}
	}
	if err != nil {
		t.Fatalf("crew link could not start after the last one was killed: %v", err)
	}
	unlock()
}
