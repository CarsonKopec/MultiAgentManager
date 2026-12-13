// crew server: crew on an always-on machine, such as a container on a
// Proxmox node. crew server run keeps the scheduled jobs of every project
// going, picks interrupted runs back up, runs the Discord bot, and is the hub
// the operator's other computers link to (crew link) so work for them can
// wait until they are on. crew server install makes it a systemd service.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"

	"crew/internal/hub"
	"crew/internal/keys"
	"crew/internal/runner"
)

// hubDir holds the hub's socket, machines and queue.
func hubDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "crew", "hub")
}

func cmdServer(args []string) error {
	if len(args) == 0 {
		return usageErr("usage: crew server install|run|status")
	}
	switch args[0] {
	case "run":
		return serverRun(args[1:])
	case "install":
		return serverInstall(args[1:])
	case "status":
		return serverStatus()
	}
	return usageErr("unknown server command %q (install, run, status)", args[0])
}

func serverRun(args []string) error {
	fs := flag.NewFlagSet("server run", flag.ContinueOnError)
	poll := fs.Duration("poll", 30*time.Second, "")
	guild := fs.String("guild", "", "")
	noDiscord := fs.Bool("no-discord", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	logf := func(format string, a ...any) { eprintf(format+"\n", a...) }
	dir := hubDir()
	h, err := hub.Open(dir)
	if err != nil {
		return err
	}
	h.Logf = logf
	l, err := hub.Listen(dir)
	if err != nil {
		return err
	}
	defer l.Close()
	go func() { _ = h.Serve(l) }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logf("crew server %s: %d project(s); keys from the %s; other computers link with: crew link --server <this host>",
		version, len(knownProjects()), keys.Keychain())
	go jobsLoop(ctx, *poll, logf)
	go recoverLoop(ctx, logf)
	switch token := strings.TrimSpace(os.Getenv(discordTokenVar)); {
	case *noDiscord:
	case token == "":
		logf("Discord is off: save a bot token with crew keys set %s, then restart the server", discordTokenVar)
	default:
		go func() {
			for ctx.Err() == nil {
				dg, err := discordgo.New("Bot " + token)
				if err == nil {
					err = runDiscord(ctx, dg, *guild, newHubBackend(h), logf)
				}
				if ctx.Err() != nil {
					return
				}
				logf("discord: %v (trying again in a minute)", err)
				select {
				case <-ctx.Done():
				case <-time.After(time.Minute):
				}
			}
		}()
	}
	<-ctx.Done()
	logf("crew server stopping; runs keep going")
	return nil
}

// jobsLoop starts the scheduled jobs that are due in every project here,
// including ones that came due while this machine was off.
func jobsLoop(ctx context.Context, every time.Duration, logf func(string, ...any)) {
	last := map[string]string{}
	for {
		for _, p := range knownProjects() {
			err := dispatchJobs(ctx, p.Repo, logf)
			if msg := fmt.Sprint(err); err != nil && msg != last[p.Repo] && ctx.Err() == nil {
				logf("%s: scheduled jobs: %v", p.Name, err)
				last[p.Repo] = msg
			} else if err == nil {
				delete(last, p.Repo)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// dispatchJobs starts a repository's due automations, as crew automate once
// does. A repository without a team file or automations has nothing to do.
func dispatchJobs(ctx context.Context, repo string, logf func(string, ...any)) error {
	root := gitRoot(repo)
	if root == "" {
		return nil
	}
	teamPath := teamFileIn(root)
	if teamPath == "" {
		return nil
	}
	t, err := loadTeam(teamPath, nil)
	if err != nil {
		return err
	}
	if len(t.Automations) == 0 {
		return nil
	}
	s := &runner.Scheduler{Repo: root, TeamPath: teamPath, Team: t, Logf: logf}
	if err := s.Check(); err != nil {
		return err
	}
	home, err := repoState(root)
	if err != nil {
		return err
	}
	st, err := runner.OpenStore(home)
	if err != nil {
		return err
	}
	defer st.Close()
	s.St, s.Home = st, home
	outs, err := s.Dispatch(ctx)
	for _, o := range outs {
		switch o.Action {
		case "started":
			logf("%s: started scheduled job %s (run %s)", filepath.Base(root), o.Job, o.RunID)
		case "failed":
			logf("%s: scheduled job %s: %v", filepath.Base(root), o.Job, o.Err)
		}
	}
	return err
}

// recoverLoop starts runners again for runs whose runner stopped while they
// should be making progress, as after a reboot. A run whose runner keeps
// dying is tried three times an hour at most.
func recoverLoop(ctx context.Context, logf func(string, ...any)) {
	tries := map[string][]time.Time{}
	for {
		if list, err := listStatuses(500, nil); err == nil {
			now := time.Now()
			for _, s := range list {
				if !s.Interrupted {
					continue
				}
				id := s.Run.ID
				var recent []time.Time
				for _, t := range tries[id] {
					if now.Sub(t) < time.Hour {
						recent = append(recent, t)
					}
				}
				if len(recent) >= 3 {
					tries[id] = recent
					continue
				}
				tries[id] = append(recent, now)
				if err := runner.EnsureRunnerContext(ctx, runHome(id), s.Run); err != nil {
					logf("run %s was interrupted; starting it again failed: %v", id, err)
				} else {
					logf("run %s was interrupted; it is running again", id)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// ---- install -------------------------------------------------------------------

const serverBin = "/usr/local/bin/crew"

const serverUnit = `[Unit]
Description=crew server: scheduled jobs, sessions, Discord, and the hub your computers link to
After=network-online.target
Wants=network-online.target

[Service]
User=%s
WorkingDirectory=%s
Environment=PATH=%s
ExecStart=%s server run
Restart=always
RestartSec=5
# Runners serve runs on their own: restarting the server leaves them running.
KillMode=process

[Install]
WantedBy=multi-user.target
`

func serverInstall(args []string) error {
	fs := flag.NewFlagSet("server install", flag.ContinueOnError)
	who := fs.String("user", "", "")
	noStart := fs.Bool("no-start", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if runtime.GOOS != "linux" {
		return usageErr("crew server install sets up a Linux service. On this computer, link to your server with: crew link --server USER@HOST")
	}
	if os.Geteuid() != 0 {
		return usageErr("crew server install writes a systemd service; run it as root: sudo crew server install")
	}
	name := firstNonEmpty(*who, os.Getenv("SUDO_USER"), "root")
	u, err := user.Lookup(name)
	if err != nil {
		return fmt.Errorf("no user %s here: %w", name, err)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	if exe != serverBin {
		if err := copyFile(exe, serverBin, 0o755); err != nil {
			return fmt.Errorf("installing crew as %s: %w", serverBin, err)
		}
		fmt.Printf("Installed crew as %s.\n", serverBin)
	}

	// A server has no desktop keychain: saved keys go to a file only the
	// service's user can read.
	cfg := filepath.Join(u.HomeDir, ".config", "crew")
	for _, d := range []string{filepath.Join(u.HomeDir, ".config"), cfg} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		_ = os.Chown(d, uid, gid)
	}
	secrets := filepath.Join(cfg, "secrets.json")
	if _, err := os.Stat(secrets); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(secrets, []byte("{}\n"), 0o600); err != nil {
			return err
		}
	}
	_ = os.Chown(secrets, uid, gid)
	_ = os.Chmod(secrets, 0o600)

	path := strings.Join([]string{filepath.Join(u.HomeDir, ".local", "bin"), filepath.Join(u.HomeDir, ".npm-global", "bin"),
		filepath.Join(u.HomeDir, "go", "bin"), "/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}, ":")
	unit := fmt.Sprintf(serverUnit, u.Username, u.HomeDir, path, serverBin)
	if err := os.WriteFile("/etc/systemd/system/crew.service", []byte(unit), 0o644); err != nil {
		return err
	}
	steps := [][]string{{"daemon-reload"}, {"enable", "crew"}}
	if !*noStart {
		steps = append(steps, []string{"restart", "crew"})
	}
	for _, s := range steps {
		if out, err := exec.Command("systemctl", s...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(s, " "), err, strings.TrimSpace(string(out)))
		}
	}
	host, _ := os.Hostname()
	as := ""
	if u.Username != "root" {
		as = "sudo -iu " + u.Username + " "
	}
	fmt.Printf(`crew runs as a service now, as %[1]s, and starts with the machine.
  status:  crew server status      logs: journalctl -u crew -f

Next:
  1. Install git and the agent CLIs your teams use (claude, codex, gemini, ...) for %[1]s,
     then check with: %[2]screw doctor
  2. Save keys (kept in %[3]s, readable only by %[1]s):
       %[2]screw keys set ANTHROPIC_API_KEY
  3. Add projects: %[2]screw projects add https://github.com/you/app.git
     (the server needs access: an SSH deploy key or gh auth login, as %[1]s)
  4. Discord (optional): %[2]screw keys set DISCORD_BOT_TOKEN, then: systemctl restart crew
     Stop crew discord on your other computers: one bot per token.
  5. On your PC: crew link --server %[1]s@%[4]s   (needs SSH key login as %[1]s)
     In the crew app: Settings, Servers, add %[1]s@%[4]s.
Restart the service after saving keys: systemctl restart crew
`, u.Username, as, secrets, host)
	return nil
}

func copyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := to + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, to)
}

// ---- status, queue, and the link's far end ----------------------------------------------

func serverStatus() error {
	var ms []hub.Machine
	if err := hub.Ask(hubDir(), "machines", nil, &ms); err != nil {
		return err
	}
	var q []hub.Item
	_ = hub.Ask(hubDir(), "queue", nil, &q)
	waiting := map[string]int{}
	for _, it := range q {
		if it.Status == hub.Queued {
			waiting[it.Machine]++
		}
	}
	fmt.Printf("crew server %s is running. Keys: %s.\n", version, keys.Keychain())
	if os.Getenv(discordTokenVar) != "" {
		fmt.Println("Discord: on.")
	} else {
		fmt.Printf("Discord: off (crew keys set %s, then restart).\n", discordTokenVar)
	}
	fmt.Println("\nProjects here:")
	list := knownProjects()
	if len(list) == 0 {
		fmt.Println("  none yet: crew projects add <folder or git URL>")
	}
	for _, p := range list {
		fmt.Printf("  %-24s %s\n", p.Name, p.Repo)
	}
	fmt.Println("\nLinked computers:")
	if len(ms) == 0 {
		fmt.Println("  none yet: on a computer, crew link --server USER@HOST")
	}
	for _, m := range ms {
		state := "on"
		if !m.Online {
			state = "off since " + m.LastSeen.Local().Format("Jan 2 15:04")
		}
		fmt.Printf("  %-16s %-22s %d project(s), %d queued\n", m.Name, state, len(m.Projects), waiting[m.Name])
	}
	return nil
}

func cmdQueue(args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "list":
		var q []hub.Item
		if err := hub.Ask(hubDir(), "queue", nil, &q); err != nil {
			return err
		}
		if len(q) == 0 {
			fmt.Println("Nothing is queued.")
			return nil
		}
		fmt.Printf("%-24s %-12s %-10s %-17s %s\n", "ID", "COMPUTER", "STATUS", "QUEUED", "WHAT")
		for _, it := range q {
			what := it.Label
			if it.Error != "" {
				what += ": " + it.Error
			}
			fmt.Printf("%-24s %-12s %-10s %-17s %s\n", it.ID, it.Machine, it.Status, it.CreatedAt.Local().Format("Jan 2 15:04"), what)
		}
		return nil
	case "cancel":
		if len(args) != 1 {
			return usageErr("usage: crew queue cancel ID")
		}
		return hub.Ask(hubDir(), "cancel", map[string]string{"id": args[0]}, nil)
	}
	return usageErr("usage: crew queue [list] | cancel ID")
}

// cmdHub is the server end of crew link: it joins the SSH session's input
// and output to the running server's hub.
func cmdHub(args []string) error {
	if len(args) != 1 || args[0] != "attach" {
		return usageErr("usage: crew hub attach (crew link runs it over SSH)")
	}
	c, err := net.Dial("unix", hub.SocketPath(hubDir()))
	if err != nil {
		return errors.New("no crew server is running on this machine for this user (start it: sudo systemctl start crew)")
	}
	defer c.Close()
	go func() {
		_, _ = io.Copy(c, os.Stdin)
		if uc, ok := c.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()
	_, _ = io.Copy(os.Stdout, c)
	return nil
}
