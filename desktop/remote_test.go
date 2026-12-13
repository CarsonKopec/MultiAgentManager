package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The test binary stands in for ssh, copied as ssh(.exe) onto PATH, when
// this variable is set: it answers the commands the app sends a server.
const fakeSSHEnv = "CREW_DESKTOP_FAKE_SSH"

func fakeSSH() {
	args := os.Args[1:]
	host, command := args[len(args)-2], args[len(args)-1]
	switch {
	case strings.HasPrefix(host, "nokey@"):
		fmt.Fprintln(os.Stderr, host+": Permission denied (publickey).")
		os.Exit(255)
	case command == "crew api":
		fakeAPI()
	case command == "crew version":
		fmt.Println("crew 1.2.3")
	case strings.Contains(command, "rev-parse --show-toplevel"):
		fmt.Println("/srv/app")
	case strings.Contains(command, "ls-files -z"):
		fmt.Print("a.go\x00b.go\x00")
	default:
		fmt.Print("ran: " + command)
	}
	os.Exit(0)
}

func fakeSSHOnPath(t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	name := "ssh"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	out.Close()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(fakeSSHEnv, "1")
}

func TestServers(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	fakeSSHOnPath(t)
	const host = "root@crew.lan"
	a := NewApp()
	close(a.envReady)
	defer a.api.Close()

	// Before any server is added, the page still gets a list to show.
	if b, _ := json.Marshal(a.Servers()); !strings.Contains(string(b), `"servers":[]`) {
		t.Fatalf("no servers yet: %s", b)
	}

	for _, bad := range []string{"-oProxyCommand=calc", "root@crew lan", "a;b", ""} {
		if err := a.AddServer(bad); err == nil {
			t.Errorf("added %q", bad)
		}
	}
	if v, err := a.CheckServer(host); err != nil || v != "crew 1.2.3" {
		t.Fatalf("check: %q %v", v, err)
	}
	if _, err := a.CheckServer("nokey@crew.lan"); err == nil || !strings.Contains(err.Error(), "ssh-copy-id") {
		t.Fatalf("check without a key: %v", err)
	}
	if _, err := a.UseServer(host); err == nil {
		t.Fatal("used a server that was never added")
	}
	if err := a.AddServer(host); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveSettings(`{"projects":["C:/here"]}`); err != nil {
		t.Fatal(err)
	}

	info, err := a.UseServer(host)
	if err != nil || info.Server != host || info.CrewError != "" {
		t.Fatalf("use: %+v %v", info, err)
	}
	if got := a.LoadSettings(); got != "{}" {
		t.Fatalf("the server shares this computer's settings: %s", got)
	}
	if err := a.SaveSettings(`{"projects":["/srv/app"]}`); err != nil {
		t.Fatal(err)
	}
	if root, err := a.RepoRoot("/srv/app/sub"); err != nil || root != "/srv/app" {
		t.Fatalf("root %q %v", root, err)
	}
	if files, err := a.RepoFiles("/srv/app"); err != nil || strings.Join(files, ",") != "a.go,b.go" {
		t.Fatalf("files %v %v", files, err)
	}
	out, err := a.RunCrew([]string{"doctor", "--json"}, "/srv/app")
	if err != nil || out.Output != "ran: cd '/srv/app' && crew 'doctor' '--json'" {
		t.Fatalf("run crew: %+v %v", out, err)
	}
	if res, err := a.Call("echo", `{"x":1}`, 10000); err != nil || res != `{"x":1}` {
		t.Fatalf("crew api over ssh: %q %v", res, err)
	}
	if err := a.OpenFolder("/srv/app"); err == nil || !strings.Contains(err.Error(), "on the server") {
		t.Fatalf("open folder: %v", err)
	}
	if _, err := a.PickFolder("x"); err == nil {
		t.Fatal("browsed the server's folders")
	}
	if b := NewApp(); b.remote() != host {
		t.Fatal("the app does not start where it was left")
	}
	if err := a.SetLink("other@host"); err == nil {
		t.Fatal("linked to a server that was never added")
	}

	if err := a.RemoveServer(host); err != nil {
		t.Fatal(err)
	}
	if a.remote() != "" || len(a.Servers().Servers) != 0 {
		t.Fatalf("after remove: %+v", a.Servers())
	}
	if got := a.LoadSettings(); got != `{"projects":["C:/here"]}` {
		t.Fatalf("this computer's settings: %s", got)
	}
}
