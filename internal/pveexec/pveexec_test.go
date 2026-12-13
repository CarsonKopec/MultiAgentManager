package pveexec

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The test binary stands in for ssh when PVEEXEC_FAKE_SSH is set: it
// records its arguments, then either runs the real runner under perl (as
// sshd would run the forced command) or answers like one.
func TestMain(m *testing.M) {
	if os.Getenv("PVEEXEC_FAKE_SSH") == "1" {
		os.Exit(fakeSSH(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakeSSH(args []string) int {
	if f := os.Getenv("PVEEXEC_ARGS"); f != "" {
		b, _ := json.Marshal(args)
		fh, _ := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		fmt.Fprintf(fh, "%s\n", b)
		fh.Close()
	}
	req := args[len(args)-1]
	if r := os.Getenv("PVEEXEC_RUNNER"); r != "" {
		cmd := exec.Command("perl", "-I", os.Getenv("PVEEXEC_LIB"), r)
		cmd.Env = append(os.Environ(), "SSH_ORIGINAL_COMMAND="+req)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode()
			}
			fmt.Fprintln(os.Stderr, err)
			return 254
		}
		return 0
	}
	switch {
	case req == "ping":
		fmt.Println("crew-pct-exec 1 pve01 crew")
	case strings.HasPrefix(req, "exec 107 "):
		fmt.Println("hi")
	case strings.HasPrefix(req, "exec 108 "):
		fmt.Fprintln(os.Stderr, "crew-pct-exec: CT 108 is privileged; crew runs commands only in unprivileged containers")
		return 125
	case strings.HasPrefix(req, "exec 109 "):
		fmt.Fprintln(os.Stderr, "root@pve.lan: Permission denied (publickey).")
		return 255
	case strings.HasPrefix(req, "exec 110 "):
		return 124
	case strings.HasPrefix(req, "exec 111 "):
		fmt.Fprintln(os.Stderr, "oops")
		return 1
	default:
		return 2
	}
	return 0
}

func TestInstaller(t *testing.T) {
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq1 crew@pc"
	grant := func(id string, storages, bridges []string) Setup {
		return Setup{Pool: "crew", Key: key, Grant: id, Storages: storages, Bridges: bridges}
	}
	st, br := []string{"local", "local-lvm"}, []string{"vmbr0"}
	for _, c := range []Setup{
		{Pool: "", Key: key}, {Pool: "crew pool", Key: key}, {Pool: "crew';rm -rf /;'", Key: key}, {Pool: "1crew", Key: key},
		{Pool: "crew", Key: ""}, {Pool: "crew", Key: "ssh-rsa AAAAB3 crew@pc"}, {Pool: "crew", Key: key + "\nssh-ed25519 AAAA evil"},
		{Pool: "crew", Key: "ssh-ed25519 AAAA crew@pc'; rm -rf /"},
		grant("crew", st, br), grant("crew@pve!", st, br), grant("crew@pve!1x", st, br), grant("crew@pve!CrewAI'; id", st, br),
		grant("crew@pve!CrewAI", nil, br), grant("crew@pve!CrewAI", st, nil), grant("crew@pve", []string{"local;id"}, br),
		grant("crew@pve", []string{"$(id)"}, br), grant("crew@pve", st, []string{"vmbr0 vmbr1"}), grant("crew@pve", st, []string{"averyverylongbridge"}),
	} {
		if _, err := Installer(c); err == nil {
			t.Errorf("installer for %+v", c)
		}
	}
	for _, c := range []Setup{{Pool: "crew", Key: key}, grant("crew@pve!CrewAI", st, br)} {
		s, err := Installer(c)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"pool='crew'", "key='" + key + "'", "runner='/usr/local/sbin/crew-pct-exec'",
			"grant='" + c.Grant + "'", "storages='" + strings.Join(c.Storages, " ") + "'", "bridges='" + strings.Join(c.Bridges, " ") + "'",
			"my $POOL    = 'crew';", `line="command=\"$runner\",restrict $key"`, "\nCREW_RUNNER_EOF\n"} {
			if !strings.Contains(s, want) {
				t.Errorf("installer lacks %q", want)
			}
		}
		for _, ph := range []string{"__POOL__", "__KEY__", "__RUNNER", "__GRANT__", "__STORAGES__", "__BRIDGES__"} {
			if strings.Contains(s, ph) {
				t.Errorf("installer has the placeholder %s left", ph)
			}
		}
		if strings.Contains(s, "\r") {
			t.Error("installer has a carriage return; bash and the runner's #! line would break")
		}
		if bash, err := exec.LookPath("bash"); err == nil {
			f := filepath.Join(t.TempDir(), "install.sh")
			os.WriteFile(f, []byte(s), 0o600)
			if out, err := exec.Command(bash, "-n", f).CombinedOutput(); err != nil {
				t.Errorf("bash -n: %v: %s", err, out)
			}
		}
	}
}

// The installer's grants, run with a fake pveum against a fake cluster:
// the user and the token both get each right, and nothing changes when the
// user, token, storage or bridge is missing.
func TestInstallerGrants(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	perlOK(t)
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(p)
	}
	write("pveum", `#!/bin/bash
case "$1 $2" in
"user list") echo '[{"userid":"root@pam"},{"userid":"crew@pve"}]' ;;
"user token") [ "$4" = crew@pve ] && echo '[{"tokenid":"CrewAI"}]' || echo '[]' ;;
"role list") [ -n "$PVE7" ] && echo '[{"roleid":"PVEAuditor"}]' || echo '[{"roleid":"PVEAuditor"},{"roleid":"PVESDNUser"}]' ;;
"acl modify") echo "$*" >> "$ACL_LOG" ;;
*) echo "pveum: $*" >&2; exit 2 ;;
esac
`)
	cfg := write("storage.cfg", "dir: local\n\tpath /var/lib/vz\n\nlvmthin: local-lvm\n\tthinpool data\n\nzfspool: tank\n\tpool tank\n")
	os.MkdirAll(filepath.Join(dir, "net", "vmbr0", "bridge"), 0o755)
	os.MkdirAll(filepath.Join(dir, "net", "eth0"), 0o755)

	// The script's variables, its checks and its grants: the parts that do
	// not need a real node.
	section := func(s, from, to string) string {
		i, j := strings.Index(s, from), strings.Index(s, to)
		if i < 0 || j < i {
			t.Fatalf("installer has no section %q … %q", from, to)
		}
		return s[i:j]
	}
	run := func(t *testing.T, c Setup, env ...string) (string, string, error) {
		t.Helper()
		c.Pool, c.Key = "crew", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq1 crew@pc"
		s, err := Installer(c)
		if err != nil {
			t.Fatal(err)
		}
		head := section(s, "pool='crew'", "\n[ \"$(id -u)\"")
		head = strings.Replace(head, "storage_cfg=/etc/pve/storage.cfg", "storage_cfg='"+cfg+"'", 1)
		head = strings.Replace(head, "net=/sys/class/net", "net='"+filepath.ToSlash(filepath.Join(dir, "net"))+"'", 1)
		script := "set -euo pipefail\n" + head + "\n" + section(s, "# Checked before anything changes.", "\n\nif pvesh get /pools") +
			"\n" + section(s, "# The user and, with privilege separation on", "\nSSH_ORIGINAL_COMMAND=ping")
		f := write("grant.sh", script)
		log := filepath.Join(t.TempDir(), "acl.log")
		cmd := exec.Command(bash, f)
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "ACL_LOG="+filepath.ToSlash(log))
		cmd.Env = append(cmd.Env, env...)
		var out, errs strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errs
		err = cmd.Run()
		b, _ := os.ReadFile(log)
		return string(b), out.String() + errs.String(), err
	}

	st, br := []string{"local", "local-lvm"}, []string{"vmbr0"}
	acl, out, err := run(t, Setup{Grant: "crew@pve!CrewAI", Storages: st, Bridges: br})
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var want []string
	for _, r := range [][2]string{{"/", "PVEAuditor"}, {"/pool/crew", "PVEVMAdmin"}, {"/storage/local", "PVEDatastoreUser"},
		{"/storage/local-lvm", "PVEDatastoreUser"}, {"/sdn/zones/localnetwork/vmbr0", "PVESDNUser"}} {
		want = append(want, "acl modify "+r[0]+" --roles "+r[1]+" --users crew@pve", "acl modify "+r[0]+" --roles "+r[1]+" --tokens crew@pve!CrewAI")
	}
	if got := strings.Split(strings.TrimSpace(acl), "\n"); !slices.Equal(got, want) {
		t.Errorf("grants:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(out, "crew@pve!CrewAI may now read the cluster, and make, start and change containers in the pool crew, on storage local, local-lvm and bridge vmbr0.") {
		t.Errorf("output: %s", out)
	}

	// A user without a token; Proxmox VE 7, which has no bridge right.
	acl, out, err = run(t, Setup{Grant: "crew@pve", Storages: []string{"tank"}, Bridges: br}, "PVE7=1")
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if want := "acl modify / --roles PVEAuditor --users crew@pve\nacl modify /pool/crew --roles PVEVMAdmin --users crew@pve\nacl modify /storage/tank --roles PVEDatastoreUser --users crew@pve\n"; acl != want {
		t.Errorf("grants for a user on PVE 7:\n%s", acl)
	}

	for c, why := range map[*Setup]string{
		{Grant: "bob@pve", Storages: st, Bridges: br}:                        "Proxmox has no user bob@pve",
		{Grant: "crew@pve!Other", Storages: st, Bridges: br}:                 "crew@pve has no API token Other",
		{Grant: "crew@pve", Storages: []string{"local", "nfs"}, Bridges: br}: "this cluster has no storage nfs",
		{Grant: "crew@pve", Storages: []string{"local-l"}, Bridges: br}:      "this cluster has no storage local-l",
		{Grant: "crew@pve", Storages: st, Bridges: []string{"vmbr1"}}:        "has no bridge vmbr1",
		{Grant: "crew@pve", Storages: st, Bridges: []string{"eth0"}}:         "has no bridge eth0",
	} {
		acl, out, err := run(t, *c)
		if err == nil || !strings.Contains(out, "crew: ") || !strings.Contains(out, why) {
			t.Errorf("%+v: %v %q, want %q", *c, err, out, why)
		}
		if acl != "" {
			t.Errorf("%+v changed rights before failing: %s", *c, acl)
		}
	}
}

// node is a fake Proxmox node for the runner: /etc/pve with containers on
// this node and on pve02, pvesh, timeout(1) that prints its arguments, and
// the cluster's SSH, which runs the remote command with sh.
type node struct {
	runner, lib, here string
}

func perlOK(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("no perl")
	}
	if err := exec.Command("perl", "-MJSON::PP", "-MFile::Glob", "-e1").Run(); err != nil {
		t.Skip("perl lacks JSON::PP")
	}
}

func newNode(t *testing.T) node {
	t.Helper()
	perlOK(t)
	dir := filepath.ToSlash(t.TempDir())
	out, err := exec.Command("perl", "-MPOSIX", "-e", "print((POSIX::uname())[1])").Output()
	if err != nil {
		t.Fatal(err)
	}
	here, _, _ := strings.Cut(string(out), ".")
	write := func(p, body string) string {
		p = dir + "/" + p
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("pve/nodes/"+here+"/lxc/107.conf", "arch: amd64\nhostname: ping\nunprivileged: 1\n\n[before]\nunprivileged: 1\n")
	write("pve/nodes/"+here+"/lxc/108.conf", "arch: amd64\nhostname: old\n")
	write("pve/nodes/"+here+"/lxc/109.conf", "arch: amd64\nunprivileged: 1\n")
	write("pve/nodes/"+here+"/lxc/111.conf", "arch: amd64\n\n[snap]\nunprivileged: 1\n")
	write("pve/nodes/pve02/lxc/110.conf", "arch: amd64\nunprivileged: 1\n")
	write("pve/nodes/"+here+"/qemu-server/112.conf", "memory: 512\n")
	pvesh := write("bin/pvesh", `#!/usr/bin/perl
print '[{"type":"lxc","vmid":107,"pool":"crew"},{"type":"lxc","vmid":108,"pool":"crew"},'
    . '{"type":"lxc","vmid":109,"pool":"web"},{"type":"lxc","vmid":110,"pool":"crew"},'
    . '{"type":"lxc","vmid":111,"pool":"crew"},{"type":"qemu","vmid":112,"pool":"crew"}]';
`)
	timeout := write("bin/timeout", `#!/usr/bin/perl
use JSON::PP;
print JSON::PP->new->canonical->encode([@ARGV]), "\n";
exit 7;
`)
	ssh := write("bin/ssh", `#!/usr/bin/perl
print STDERR "ssh $ARGV[-2]\n";
exec('/bin/sh', '-c', $ARGV[-1]) or die "sh: $!";
`)
	write("lib/PVE/SSHInfo.pm", `package PVE::SSHInfo;
sub get_ssh_info { my ($node) = @_; return { ip => '10.0.0.2', name => $node }; }
sub ssh_info_to_command { my ($info) = @_; return ['`+ssh+`', '-o', "HostKeyAlias=$info->{name}", "root\@$info->{ip}"]; }
1;
`)
	r, err := Runner("crew")
	if err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{
		"my $PVE     = '/etc/pve';":         "my $PVE     = '" + dir + "/pve';",
		"my $PVESH   = '/usr/bin/pvesh';":   "my $PVESH   = '" + pvesh + "';",
		"my $TIMEOUT = '/usr/bin/timeout';": "my $TIMEOUT = '" + timeout + "';",
	} {
		if !strings.Contains(r, from) {
			t.Fatalf("the runner no longer has %q", from)
		}
		r = strings.Replace(r, from, to, 1)
	}
	return node{runner: write("crew-pct-exec", r), lib: dir + "/lib", here: here}
}

func (n node) call(t *testing.T, req string) (code int, stdout, stderr string) {
	t.Helper()
	cmd := exec.Command("perl", "-I", n.lib, n.runner)
	cmd.Env = append(os.Environ(), "SSH_ORIGINAL_COMMAND="+req)
	var o, e strings.Builder
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, o.String(), e.String()
}

// The runner runs a command only inside an unprivileged container in crew's
// pool, on this node or another, and never hands the request to a shell on
// the node.
func TestRunner(t *testing.T) {
	n := newNode(t)
	if code, out, errs := n.call(t, "ping"); code != 0 || out != "crew-pct-exec 1 "+n.here+" crew\n" {
		t.Fatalf("ping: %d %q %q", code, out, errs)
	}
	const command = `echo "it's" 'a  b' $HOME; uname -a`
	args := func(vmid string) string {
		b, _ := json.Marshal([]string{"--kill-after=10", "60", "/usr/sbin/pct", "exec", vmid, "--", "/bin/sh", "-c", command})
		return string(b) + "\n"
	}
	// This node: timeout(1) runs pct exec, and the command's status comes back.
	if code, out, errs := n.call(t, "exec 107 60 "+command); code != 7 || out != args("107") || errs != "" {
		t.Fatalf("exec on this node: %d %q %q", code, out, errs)
	}
	// Another node: through the cluster's SSH, quoted so the remote shell
	// hands pct the very same words.
	if _, err := exec.LookPath("sh"); err == nil {
		code, out, errs := n.call(t, "exec 110 60 "+command)
		if code != 7 || out != args("110") || errs != "ssh root@10.0.0.2\n" {
			t.Fatalf("exec on another node: %d %q %q", code, out, errs)
		}
	}
	for req, why := range map[string]string{
		"exec 108 60 id":       "CT 108 is privileged",
		"exec 111 60 id":       "CT 111 is privileged", // only a snapshot says unprivileged
		"exec 109 60 id":       "CT 109 is not in the crew pool",
		"exec 112 60 id":       "CT 112 does not exist", // a VM, not a container
		"exec 999 60 id":       "CT 999 does not exist",
		"exec 107 0 id":        "1 to 7200 seconds",
		"exec 107 60 ":         "only runs commands in crew's containers",
		"exec 107 60":          "only runs commands in crew's containers",
		"exec ../107 60 id":    "only runs commands in crew's containers",
		"exec 107 sixty id":    "only runs commands in crew's containers",
		"bash":                 "only runs commands in crew's containers",
		"":                     "only runs commands in crew's containers",
		"ping; rm -rf /":       "only runs commands in crew's containers",
		"exec 107* 60 id":      "only runs commands in crew's containers",
		"exec 1071 60 id":      "CT 1071 does not exist",
		"exec 107 60 id\nexit": "", // a command over lines runs as given
	} {
		code, out, errs := n.call(t, req)
		if why == "" {
			if code != 7 || errs != "" {
				t.Errorf("%q: %d %q %q", req, code, out, errs)
			}
			continue
		}
		if code != 125 || out != "" || !strings.HasPrefix(errs, "crew-pct-exec: ") || strings.Count(errs, "\n") != 1 || !strings.Contains(errs, why) {
			t.Errorf("%q: %d %q %q, want 125 and %q", req, code, out, errs, why)
		}
	}
}

func newServer(t *testing.T, c Client) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	s := NewServer("test")
	AddExec(s, c, "crew")
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func callExec(t *testing.T, cs *mcp.ClientSession, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "container_exec", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func fakeClient(t *testing.T) (Client, string) {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "id_ed25519"), []byte("not a real key"), 0o600)
	argsFile := filepath.Join(dir, "args")
	t.Setenv("PVEEXEC_FAKE_SSH", "1")
	t.Setenv("PVEEXEC_ARGS", argsFile)
	return Client{Host: "pve.lan", Dir: dir, SSH: os.Args[0]}, argsFile
}

// Agents get one tool that reaches the runner with crew's key alone, and
// they read what happened in plain words.
func TestServer(t *testing.T) {
	c, argsFile := fakeClient(t)
	cs := newServer(t, c)
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "container_exec" || tools.Tools[0].Annotations.ReadOnlyHint ||
		!strings.Contains(tools.Tools[0].Description, "pool=crew") {
		t.Fatalf("tools: %+v", tools.Tools)
	}

	if text, isErr := callExec(t, cs, map[string]any{"vmid": 107, "command": "echo hi"}); isErr || text != "CT 107: exit status 0\n\nstdout:\nhi" {
		t.Errorf("107: %v %q", isErr, text)
	}
	b, _ := os.ReadFile(argsFile)
	var args []string
	json.Unmarshal([]byte(strings.SplitN(string(b), "\n", 2)[0]), &args)
	for _, want := range []string{"-T", filepath.Join(c.Dir, "id_ed25519"), "IdentitiesOnly=yes", "BatchMode=yes",
		"StrictHostKeyChecking=accept-new", "UserKnownHostsFile=" + filepath.Join(c.Dir, "known_hosts"), "root@pve.lan"} {
		if !slices.Contains(args, want) {
			t.Errorf("ssh args %q lack %q", args, want)
		}
	}
	if len(args) == 0 || args[len(args)-1] != "exec 107 300 echo hi" {
		t.Errorf("request %q", args)
	}

	for _, c := range []struct {
		args  map[string]any
		isErr bool
		text  string
	}{
		{map[string]any{"vmid": 108, "command": "id"}, true, "CT 108 is privileged; crew runs commands only in unprivileged containers"},
		{map[string]any{"vmid": 109, "command": "id"}, true, "crew could not log in to pve.lan; set the node up with: crew proxmox setup root@pve.lan (root@pve.lan: Permission denied (publickey).)"},
		{map[string]any{"vmid": 110, "command": "sleep 99", "timeout_seconds": 5}, true, "CT 110: stopped after 5 seconds"},
		{map[string]any{"vmid": 111, "command": "false"}, false, "CT 111: exit status 1\n\nstderr:\noops"},
		{map[string]any{"vmid": 107, "command": "  "}, true, "no command to run"},
		{map[string]any{"vmid": 7, "command": "id"}, true, "7 is not a container ID"},
	} {
		if text, isErr := callExec(t, cs, c.args); isErr != c.isErr || text != c.text {
			t.Errorf("%v: %v %q, want %v %q", c.args, isErr, text, c.isErr, c.text)
		}
	}
	if !strings.Contains(string(mustRead(t, argsFile)), `"exec 110 5 sleep 99"`) {
		t.Error("the timeout did not reach the runner")
	}

	// No node set, or no key on this computer: say what to do.
	if text, isErr := callExec(t, newServer(t, Client{Dir: c.Dir, SSH: c.SSH}), map[string]any{"vmid": 107, "command": "id"}); !isErr || !strings.Contains(text, "PROXMOX_HOST") {
		t.Errorf("no host: %v %q", isErr, text)
	}
	if text, isErr := callExec(t, newServer(t, Client{Host: "pve.lan", Dir: t.TempDir(), SSH: c.SSH}), map[string]any{"vmid": 107, "command": "id"}); !isErr || !strings.Contains(text, "crew proxmox setup root@pve.lan") {
		t.Errorf("no key: %v %q", isErr, text)
	}
	if _, err := (Client{Host: "-oProxyCommand=calc", Dir: c.Dir, SSH: c.SSH}).Ping(context.Background()); err == nil {
		t.Error("a host starting with - reached ssh")
	}
	if got, err := c.Ping(context.Background()); err != nil || got != "crew-pct-exec 1 pve01 crew" {
		t.Errorf("ping: %q %v", got, err)
	}
}

// From the tool to the runner on the node, as it happens for real: ssh's
// forced command hands the request to the runner, which runs pct exec.
func TestToolToRunner(t *testing.T) {
	n := newNode(t)
	c, _ := fakeClient(t)
	t.Setenv("PVEEXEC_RUNNER", n.runner)
	t.Setenv("PVEEXEC_LIB", n.lib)
	cs := newServer(t, c)
	text, isErr := callExec(t, cs, map[string]any{"vmid": 107, "command": "ping -c 4 -W 3 google.com", "timeout_seconds": 30})
	want := `CT 107: exit status 7` + "\n\nstdout:\n" + `["--kill-after=10","30","/usr/sbin/pct","exec","107","--","/bin/sh","-c","ping -c 4 -W 3 google.com"]`
	if isErr || text != want {
		t.Errorf("107: %v %q", isErr, text)
	}
	if text, isErr := callExec(t, cs, map[string]any{"vmid": 109, "command": "id"}); !isErr || text != "CT 109 is not in the crew pool; crew runs commands only in its own containers" {
		t.Errorf("109: %v %q", isErr, text)
	}
	if got, err := c.Ping(context.Background()); err != nil || got != "crew-pct-exec 1 "+n.here+" crew" {
		t.Errorf("ping: %q %v", got, err)
	}
}

func TestEnsureKey(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	dir := filepath.Join(t.TempDir(), "proxmox")
	pub, made, err := EnsureKey(dir)
	if err != nil || !made || !pubKey.MatchString(pub) {
		t.Fatalf("first: %q %v %v", pub, made, err)
	}
	again, made, err := EnsureKey(dir)
	if err != nil || made || again != pub {
		t.Fatalf("second: %q %v %v", again, made, err)
	}
	if _, err := Installer(Setup{Pool: "crew", Key: pub}); err != nil {
		t.Fatalf("crew's own key: %v", err)
	}
	if out, err := exec.Command("ssh-keygen", "-y", "-f", filepath.Join(dir, "id_ed25519")).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen -y: %v: %s", err, out)
	}
}

func mustRead(t *testing.T, f string) []byte {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
