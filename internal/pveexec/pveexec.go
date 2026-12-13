// Package pveexec lets agents run commands inside LXC containers on a
// Proxmox VE cluster, which the Proxmox API cannot do.
//
// `crew proxmox setup` installs a small runner (runner.pl) on a node and
// adds crew's own SSH key to root's authorized_keys as a forced command:
// that key runs the runner and nothing else. The runner accepts only
// unprivileged containers in one pool (crew's), on any node of the cluster,
// and runs the command inside the container, never on the node. Client
// talks to it over ssh, and AddExec offers it to agents as an MCP tool, in
// crew's Proxmox server beside the Proxmox API's tools (see api.go).
package pveexec

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed runner.pl
var runner string

// RunnerPath is where the runner lives on a node.
const RunnerPath = "/usr/local/sbin/crew-pct-exec"

// Exit statuses with a meaning of their own.
const (
	exitTimedOut = 124 // timeout(1) stopped the command
	exitRefused  = 125 // the runner refused the request
	exitSSH      = 255 // ssh could not connect or log in
)

var (
	poolName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	pubKey   = regexp.MustCompile(`^ssh-ed25519 [A-Za-z0-9+/]+={0,2}( [A-Za-z0-9@._-]{1,64})?$`)
	hostName = regexp.MustCompile(`^[A-Za-z0-9_.:%\[\]-]{1,253}$`)
	userName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// Runner returns the runner script for a pool, with Unix line endings
// whatever the checkout has.
func Runner(pool string) (string, error) {
	if !poolName.MatchString(pool) {
		return "", fmt.Errorf("%q is not a Proxmox pool name (letters, digits, - and _, starting with a letter)", pool)
	}
	return strings.ReplaceAll(strings.ReplaceAll(runner, "\r\n", "\n"), "__POOL__", pool), nil
}

// Setup is what crew proxmox setup does to a node.
type Setup struct {
	Pool string // the pool crew's containers are in
	Key  string // crew's public key, which may run the runner and nothing else
	// Grant, if set, is the Proxmox user or API token that crew's Proxmox
	// MCP server logs in as (crew@pve, crew@pve!CrewAI). It may then read
	// the cluster, and make, start and change containers in the pool, with
	// disks and templates on Storages and networks on Bridges; nothing
	// outside the pool.
	Grant    string
	Storages []string
	Bridges  []string
}

var (
	grantID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}@[A-Za-z0-9][A-Za-z0-9._-]{0,63}(![A-Za-z][A-Za-z0-9._-]{0,63})?$`)
	pveName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,63}$`)
	ifName  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,14}$`)
)

// Installer returns the shell script that sets a node up, run as root on it:
// it installs the runner, makes the pool if it is missing, lets the key run
// the runner (and only the runner) as root, and grants the rights in Grant.
func Installer(s Setup) (string, error) {
	r, err := Runner(s.Pool)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(s.Key)
	if !pubKey.MatchString(key) {
		return "", errors.New("crew's public key is not an ssh-ed25519 key it made")
	}
	if strings.Contains(r, "\nCREW_RUNNER_EOF\n") {
		return "", errors.New("the runner contains the installer's end marker")
	}
	if s.Grant != "" {
		if !grantID.MatchString(s.Grant) {
			return "", fmt.Errorf("%q is not a Proxmox user or API token, such as crew@pve or crew@pve!CrewAI", s.Grant)
		}
		if len(s.Storages) == 0 || len(s.Bridges) == 0 {
			return "", errors.New("name the storage and the bridge crew's containers may use")
		}
		for _, n := range s.Storages {
			if !pveName.MatchString(n) {
				return "", fmt.Errorf("%q is not a Proxmox storage name", n)
			}
		}
		for _, n := range s.Bridges {
			if !ifName.MatchString(n) {
				return "", fmt.Errorf("%q is not a bridge name", n)
			}
		}
	}
	out := installer
	out = strings.ReplaceAll(out, "__POOL__", s.Pool)
	out = strings.ReplaceAll(out, "__KEY__", key)
	out = strings.ReplaceAll(out, "__RUNNER_PATH__", RunnerPath)
	out = strings.ReplaceAll(out, "__GRANT__", s.Grant)
	out = strings.ReplaceAll(out, "__STORAGES__", strings.Join(s.Storages, " "))
	out = strings.ReplaceAll(out, "__BRIDGES__", strings.Join(s.Bridges, " "))
	out = strings.Replace(out, "__RUNNER__\n", r, 1)
	return out, nil
}

const installer = `#!/bin/bash
# Sets this Proxmox VE node up for crew: see crew proxmox setup.
set -euo pipefail
pool='__POOL__'
key='__KEY__'
runner='__RUNNER_PATH__'
grant='__GRANT__'
storages='__STORAGES__'
bridges='__BRIDGES__'
storage_cfg=/etc/pve/storage.cfg
net=/sys/class/net
fail() { echo "crew: $*" >&2; exit 1; }
# has FIELD VALUE: whether the JSON list on stdin has an item whose FIELD is VALUE.
has() { F="$1" V="$2" perl -MJSON::PP -0777 -ne 'exit(!(grep { ($_->{$ENV{F}} // "") eq $ENV{V} } @{decode_json($_)}))'; }
[ "$(id -u)" -eq 0 ] || fail "run this as root on a Proxmox VE node"
[ -x /usr/sbin/pct ] && [ -x /usr/bin/pvesh ] || fail "$(hostname) is not a Proxmox VE node (no pct or pvesh)"
perl -MJSON::PP -e1 2>/dev/null || fail "perl's JSON::PP module is missing"

install -d -m 0755 "$(dirname "$runner")"
tmp="$(mktemp "$runner.XXXXXX")"
cat > "$tmp" <<'CREW_RUNNER_EOF'
__RUNNER__
CREW_RUNNER_EOF
chown root:root "$tmp"
chmod 0755 "$tmp"
mv -f "$tmp" "$runner"
echo "Installed crew's runner as $runner."

# Checked before anything changes.
if [ -n "$grant" ]; then
  user="${grant%%!*}"
  pveum user list --output-format json | has userid "$user" || fail "Proxmox has no user $user"
  if [ "$grant" != "$user" ]; then
    pveum user token list "$user" --output-format json | has tokenid "${grant#*!}" || fail "$user has no API token ${grant#*!}"
  fi
  for s in $storages; do
    grep -qE "^[a-z]+: $s\$" "$storage_cfg" || fail "this cluster has no storage $s (crew proxmox setup --storage NAMES)"
  done
  for b in $bridges; do
    [ -d "$net/$b/bridge" ] || fail "$(hostname) has no bridge $b (crew proxmox setup --bridge NAMES)"
  done
fi

if pvesh get /pools --output-format json | has poolid "$pool"; then
  echo "Pool $pool exists."
else
  pvesh create /pools --poolid "$pool" --comment "guests crew manages" >/dev/null
  echo "Made the pool $pool."
fi

# root's authorized_keys is the cluster's shared one on a Proxmox node.
ak=/root/.ssh/authorized_keys
line="command=\"$runner\",restrict $key"
blob="$(printf '%s' "$key" | awk '{print $2}')"
install -d -m 0700 /root/.ssh
touch "$ak"
if grep -qxF -- "$line" "$ak"; then
  echo "crew's key is already allowed to run the runner."
elif grep -qF -- "$blob" "$ak"; then
  grep -vF -- "$blob" "$ak" > "$ak.crew" || true
  printf '%s\n' "$line" >> "$ak.crew"
  cat "$ak.crew" > "$ak"
  rm -f "$ak.crew"
  echo "crew's key may now run only the runner."
else
  if [ -s "$ak" ] && [ -n "$(tail -c1 "$ak")" ]; then echo >> "$ak"; fi
  printf '%s\n' "$line" >> "$ak"
  echo "crew's key may now run the runner, and nothing else."
fi

# The user and, with privilege separation on, the token need the rights:
# granted to both, they work either way.
if [ -n "$grant" ]; then
  allow() {
    pveum acl modify "$1" --roles "$2" --users "$user"
    if [ "$grant" != "$user" ]; then pveum acl modify "$1" --roles "$2" --tokens "$grant"; fi
  }
  allow / PVEAuditor
  allow "/pool/$pool" PVEVMAdmin
  for s in $storages; do allow "/storage/$s" PVEDatastoreUser; done
  # Proxmox VE 8 and later check a bridge's use; 7 has no such right.
  if pveum role list --output-format json | has roleid PVESDNUser; then
    for b in $bridges; do allow "/sdn/zones/localnetwork/$b" PVESDNUser; done
  fi
  echo "$grant may now read the cluster, and make, start and change containers in the pool $pool, on storage ${storages// /, } and bridge ${bridges// /, }."
fi

SSH_ORIGINAL_COMMAND=ping "$runner" >/dev/null || fail "the runner did not start"
echo "Done: crew can run commands in unprivileged containers in the pool $pool, on any node of this cluster, through $(hostname)."
`

// Dir is where crew keeps its Proxmox SSH key and known hosts on this
// machine.
func Dir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "crew", "proxmox"), nil
}

// EnsureKey makes crew's SSH key in dir if it has none, and returns its
// public half and whether it was made now.
func EnsureKey(dir string) (pub string, made bool, err error) {
	key := filepath.Join(dir, "id_ed25519")
	if _, err := os.Stat(key); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", false, err
		}
		host, _ := os.Hostname()
		comment := "crew@" + regexp.MustCompile(`[^A-Za-z0-9._-]`).ReplaceAllString(host, "")
		cmd := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", comment, "-f", key)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", false, fmt.Errorf("ssh-keygen: %v: %s", err, bytes.TrimSpace(out))
		}
		made = true
	} else if err != nil {
		return "", false, err
	}
	b, err := os.ReadFile(key + ".pub")
	if err != nil {
		return "", made, err
	}
	pub = strings.TrimSpace(string(b))
	if !pubKey.MatchString(pub) {
		return "", made, fmt.Errorf("%s.pub is not an ssh-ed25519 public key", key)
	}
	return pub, made, nil
}

// Client reaches the runner on a node.
type Client struct {
	Host string // the node, as ssh reaches it
	User string // root unless set
	Port string // 22 unless set
	Dir  string // crew's key and known hosts (Dir() unless set)
	SSH  string // the ssh program ("ssh" unless set)
}

// Result is what a command did.
type Result struct {
	Code   int
	Stdout string
	Stderr string
}

// Validate says why the client cannot reach a node, or nil.
func (c Client) Validate() error {
	if c.Host == "" {
		return errors.New("no Proxmox node is set (PROXMOX_HOST)")
	}
	if !hostName.MatchString(c.Host) || strings.HasPrefix(c.Host, "-") {
		return fmt.Errorf("%q is not a host name or address", c.Host)
	}
	if c.User != "" && !userName.MatchString(c.User) {
		return fmt.Errorf("%q is not a user name", c.User)
	}
	if c.Port != "" {
		if n, err := strconv.Atoi(c.Port); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%q is not a port", c.Port)
		}
	}
	return nil
}

// args are ssh's arguments for one request: crew's key only, no terminal,
// no prompts, and a known-hosts file of crew's own that learns the node's
// key the first time.
func (c Client) args(dir, request string) []string {
	known := filepath.Join(dir, "known_hosts")
	if strings.ContainsAny(known, " \t") {
		known = `"` + known + `"`
	}
	user := c.User
	if user == "" {
		user = "root"
	}
	a := []string{"-T", "-i", filepath.Join(dir, "id_ed25519"),
		"-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=accept-new", "-o", "UserKnownHostsFile=" + known,
		"-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=30", "-o", "LogLevel=ERROR"}
	if c.Port != "" {
		a = append(a, "-p", c.Port)
	}
	return append(a, user+"@"+c.Host, request)
}

func (c Client) run(ctx context.Context, request string) (Result, error) {
	if err := c.Validate(); err != nil {
		return Result{}, err
	}
	dir := c.Dir
	if dir == "" {
		d, err := Dir()
		if err != nil {
			return Result{}, err
		}
		dir = d
	}
	if _, err := os.Stat(filepath.Join(dir, "id_ed25519")); err != nil {
		return Result{}, fmt.Errorf("crew has no Proxmox key on this computer yet; run: crew proxmox setup root@%s", c.Host)
	}
	prog := c.SSH
	if prog == "" {
		prog = "ssh"
	}
	cmd := exec.CommandContext(ctx, prog, c.args(dir, request)...)
	var out, errb capped
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	r := Result{Stdout: out.String(), Stderr: errb.String()}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return r, fmt.Errorf("stopped waiting for %s: %w", c.Host, ctx.Err())
	case errors.As(err, &ee):
		r.Code = ee.ExitCode()
	default:
		return r, err
	}
	return r, nil
}

// Ping asks the runner who it is: "crew-pct-exec <version> <node> <pool>".
func (c Client) Ping(ctx context.Context) (string, error) {
	r, err := c.run(ctx, "ping")
	if err != nil {
		return "", err
	}
	if r.Code != 0 || !strings.HasPrefix(r.Stdout, "crew-pct-exec ") {
		return "", fmt.Errorf("%s did not answer as crew's runner: %s", c.Host, explain(c.Host, r))
	}
	return strings.TrimSpace(r.Stdout), nil
}

// Exec runs command with /bin/sh inside container vmid, for at most secs.
func (c Client) Exec(ctx context.Context, vmid, secs int, command string) (Result, error) {
	if vmid < 100 || vmid > 999999999 {
		return Result{}, fmt.Errorf("%d is not a container ID", vmid)
	}
	if secs < 1 || secs > 7200 {
		return Result{}, errors.New("a command may run for 1 to 7200 seconds")
	}
	if strings.TrimSpace(command) == "" {
		return Result{}, errors.New("no command to run")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(secs+30)*time.Second)
	defer cancel()
	return c.run(ctx, fmt.Sprintf("exec %d %d %s", vmid, secs, command))
}

// explain says what went wrong for an exit status that is not the command's.
func explain(host string, r Result) string {
	msg := strings.TrimSpace(r.Stderr)
	switch r.Code {
	case exitSSH:
		hint := "crew could not log in to " + host
		if strings.Contains(msg, "Permission denied") {
			hint += "; set the node up with: crew proxmox setup root@" + host
		}
		if msg != "" {
			hint += " (" + msg + ")"
		}
		return hint
	case exitRefused:
		return strings.TrimPrefix(msg, "crew-pct-exec: ")
	case exitTimedOut:
		return "the command did not finish in time and was stopped"
	}
	if msg == "" {
		return fmt.Sprintf("exit status %d", r.Code)
	}
	return msg
}

// capped keeps the last 64 KiB written to it.
type capped struct {
	b   []byte
	cut bool
}

const capBytes = 64 << 10

func (c *capped) Write(p []byte) (int, error) {
	c.b = append(c.b, p...)
	if len(c.b) > capBytes {
		c.b, c.cut = append([]byte(nil), c.b[len(c.b)-capBytes:]...), true
	}
	return len(p), nil
}

func (c *capped) String() string {
	b := c.b
	if !c.cut {
		return strings.ToValidUTF8(string(b), "�")
	}
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	return "…" + strings.ToValidUTF8(string(b), "�")
}

// ExecInput is container_exec's input.
type ExecInput struct {
	VMID           int    `json:"vmid" jsonschema:"the container's ID (CT ID)"`
	Command        string `json:"command" jsonschema:"the command, run with /bin/sh -c as root inside the container"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"stop the command after this many seconds (default 300, at most 570)"`
}

// The longest a container_exec call waits: under crew's longest tool call
// (timeout_seconds 600), so the answer arrives before crew stops waiting.
const (
	defaultSecs = 300
	maxSecs     = 570
)

// ExecTool is the name of the tool that runs commands in containers.
const ExecTool = "container_exec"

// NewServer is crew's Proxmox server, without tools yet: AddExec and AddAPI
// add them.
func NewServer(version string) *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "crew-proxmox", Version: version}, nil)
}

// AddExec offers the runner to agents as one tool, container_exec.
func AddExec(s *mcp.Server, c Client, pool string) {
	yes := true
	mcp.AddTool(s, &mcp.Tool{
		Name: ExecTool,
		Description: "Run a shell command as root inside an LXC container on the Proxmox VE cluster, and get its output and exit status. " +
			"Only running, unprivileged containers in the " + pool + " pool qualify: create containers with pool=" + pool +
			" and unprivileged=1 to use this (Proxmox refuses crew's API token a container outside that pool, with a 403). The command runs with /bin/sh -c, without a terminal or input, so use " +
			"non-interactive forms (apt-get -y, DEBIAN_FRONTEND=noninteractive). A command may run for up to 570 seconds; " +
			"start longer work in the background (nohup ... > /root/job.log 2>&1 &) and read its log in later calls. " +
			"Output is cut to its last 64 KiB.",
		Annotations: &mcp.ToolAnnotations{Title: "Run a command in a container", DestructiveHint: &yes, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ExecInput) (*mcp.CallToolResult, any, error) {
		secs := in.TimeoutSeconds
		if secs <= 0 {
			secs = defaultSecs
		}
		secs = min(secs, maxSecs)
		r, err := c.Exec(ctx, in.VMID, secs, in.Command)
		if err != nil {
			return toolText(true, err.Error()), nil, nil
		}
		switch r.Code {
		case exitSSH, exitRefused:
			return toolText(true, explain(c.Host, r)), nil, nil
		}
		var b strings.Builder
		if r.Code == exitTimedOut {
			fmt.Fprintf(&b, "CT %d: stopped after %d seconds\n", in.VMID, secs)
		} else {
			fmt.Fprintf(&b, "CT %d: exit status %d\n", in.VMID, r.Code)
		}
		if r.Stdout != "" {
			fmt.Fprintf(&b, "\nstdout:\n%s", r.Stdout)
			if !strings.HasSuffix(r.Stdout, "\n") {
				b.WriteString("\n")
			}
		}
		if r.Stderr != "" {
			fmt.Fprintf(&b, "\nstderr:\n%s", r.Stderr)
		}
		return toolText(r.Code == exitTimedOut, strings.TrimRight(b.String(), "\n")), nil, nil
	})
}

func toolText(isErr bool, text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: isErr, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}
