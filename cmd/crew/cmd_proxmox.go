package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"crew/internal/pveexec"
)

// crew proxmox: commands inside crew's containers on a Proxmox VE cluster,
// which the Proxmox API cannot run. See internal/pveexec.
func cmdProxmox(args []string) error {
	if len(args) == 0 {
		return usageErr("usage: crew proxmox setup|check|exec|key|mcp")
	}
	switch sub, rest := args[0], args[1:]; sub {
	case "setup":
		return proxmoxSetup(rest)
	case "check":
		return proxmoxCheck(rest)
	case "exec":
		return proxmoxExec(rest)
	case "key":
		return proxmoxKey()
	case "mcp":
		return proxmoxMCP()
	default:
		return usageErr("unknown proxmox command %q (setup, check, exec, key, mcp)", sub)
	}
}

// parseTarget reads [root@]host; crew logs in to nodes as root, which its
// key may use only to run the runner.
func parseTarget(s string) (string, error) {
	user, host, ok := strings.Cut(s, "@")
	if !ok {
		user, host = "root", s
	}
	if user != "root" {
		return "", fmt.Errorf("crew sets a node up as root, not %s: crew proxmox setup root@%s", user, host)
	}
	if err := (pveexec.Client{Host: host}).Validate(); err != nil {
		return "", err
	}
	return host, nil
}

func proxmoxSetup(args []string) error {
	fs := flag.NewFlagSet("proxmox setup", flag.ContinueOnError)
	pool := fs.String("pool", "crew", "")
	port := fs.String("port", "", "")
	grant := fs.String("grant", "", "")
	storage := fs.String("storage", "local,local-lvm", "")
	bridge := fs.String("bridge", "vmbr0", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew proxmox setup root@NODE [--grant USER@REALM!TOKEN [--storage local,local-lvm] [--bridge vmbr0]] [--pool crew] [--port 22]")
	}
	host, err := parseTarget(pos[0])
	if err != nil {
		return usageErr("%v", err)
	}
	c := pveexec.Client{Host: host, Port: *port}
	if err := c.Validate(); err != nil {
		return usageErr("%v", err)
	}
	dir, err := pveexec.Dir()
	if err != nil {
		return err
	}
	pub, made, err := pveexec.EnsureKey(dir)
	if err != nil {
		return err
	}
	if made {
		fmt.Printf("Made crew's SSH key for Proxmox: %s\n", dir)
	}
	setup := pveexec.Setup{Pool: *pool, Key: pub, Grant: *grant}
	if *grant != "" {
		setup.Storages, setup.Bridges = splitList(*storage), splitList(*bridge)
	}
	script, err := pveexec.Installer(setup)
	if err != nil {
		return usageErr("%v", err)
	}

	fmt.Printf("Setting up %s over SSH as root; ssh may ask for root's password once.\n", host)
	sshArgs := []string{"-o", "ConnectTimeout=15"}
	if *port != "" {
		sshArgs = append(sshArgs, "-p", *port)
	}
	cmd := exec.Command("ssh", append(sshArgs, "root@"+host, "bash -s")...)
	cmd.Stdin = strings.NewReader(script)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("setting up %s failed (%v); nothing else changed on this computer", host, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	who, err := c.Ping(ctx)
	if err != nil {
		return fmt.Errorf("the node is set up, but crew cannot reach its runner: %w", err)
	}
	user := "crew@pve"
	if u, _, ok := strings.Cut(*grant, "!"); ok {
		user = u
	}
	fmt.Printf(`
crew reaches its runner (%s).

Next, give agents the tools: in the team's settings, Tools, Add Proxmox…, with
node %s; its container_exec runs commands in the pool's containers. Or in
team.yaml (global.yaml for every project):

  mcp_servers:
    proxmox:
      command: crew
      args: [proxmox, mcp]
      env:
        PROXMOX_HOST: %s
        PROXMOX_USER: %s
        PROXMOX_TOKEN_NAME: ${PROXMOX_TOKEN_NAME}
        PROXMOX_TOKEN_VALUE: ${PROXMOX_API_TOKEN}
        PROXMOX_TLS_FINGERPRINT: ${PROXMOX_TLS_FINGERPRINT}
      allow: [container_exec]  # commands run without asking; the runner limits them
      timeout_seconds: 600

Agents create containers for it with pool=%s and unprivileged=1. Run this setup on
every computer that runs the team: each uses a key of its own (%s).
`, who, host, host, user, *pool, dir)
	if *grant == "" {
		fmt.Printf(`
For agents to make containers with the Proxmox server too, run this setup again
with --grant and the API token that server uses, such as --grant crew@pve!crew.
`)
	}
	return nil
}

// splitList splits a list given as "a,b" or "a b".
func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}

func proxmoxCheck(args []string) error {
	fs := flag.NewFlagSet("proxmox check", flag.ContinueOnError)
	port := fs.String("port", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("usage: crew proxmox check NODE [--port 22]")
	}
	host, err := parseTarget(pos[0])
	if err != nil {
		return usageErr("%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	who, err := (pveexec.Client{Host: host, Port: *port}).Ping(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("crew reaches its runner on %s: %s\n", host, who)
	return nil
}

func proxmoxExec(args []string) error {
	fs := flag.NewFlagSet("proxmox exec", flag.ContinueOnError)
	port := fs.String("port", "", "")
	secs := fs.Int("timeout", 600, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 3 {
		return usageErr("usage: crew proxmox exec NODE CTID [--timeout 600] -- COMMAND...")
	}
	host, err := parseTarget(pos[0])
	if err != nil {
		return usageErr("%v", err)
	}
	vmid, err := strconv.Atoi(pos[1])
	if err != nil {
		return usageErr("%q is not a container ID", pos[1])
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r, err := (pveexec.Client{Host: host, Port: *port}).Exec(ctx, vmid, *secs, strings.Join(pos[2:], " "))
	if err != nil {
		return err
	}
	os.Stdout.WriteString(r.Stdout)
	os.Stderr.WriteString(r.Stderr)
	if r.Code != 0 {
		return &exitErr{code: r.Code}
	}
	return nil
}

func proxmoxKey() error {
	dir, err := pveexec.Dir()
	if err != nil {
		return err
	}
	pub, made, err := pveexec.EnsureKey(dir)
	if err != nil {
		return err
	}
	if made {
		fmt.Fprintf(os.Stderr, "Made crew's SSH key for Proxmox in %s\n", dir)
	}
	fmt.Println(pub)
	return nil
}

// proxmoxMCP serves crew's Proxmox server on stdin and stdout, for a team's
// mcp_servers entry (command: crew, args: [proxmox, mcp]): container_exec,
// and with an API token in its settings the Proxmox API's tools too, from
// the Proxmox VE MCP server that it runs in Docker.
func proxmoxMCP() error {
	pool := os.Getenv("PROXMOX_POOL")
	if pool == "" {
		pool = "crew"
	}
	c := pveexec.Client{Host: os.Getenv("PROXMOX_HOST"), Port: os.Getenv("PROXMOX_SSH_PORT")}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s := pveexec.NewServer(version)
	var own []string
	if !pveexec.ReadOnly(os.Getenv) {
		pveexec.AddExec(s, c, pool)
		own = append(own, pveexec.ExecTool)
	}
	if pveexec.WantsAPI(os.Getenv) {
		// Within crew's 45 seconds for a server to start.
		start, cancel := context.WithTimeout(ctx, 40*time.Second)
		api, err := pveexec.StartAPI(start, version)
		cancel()
		if err != nil {
			return err
		}
		var closing atomic.Bool
		defer func() {
			closing.Store(true)
			api.Close()
		}()
		go func() {
			// Without the API server the tools it served would only fail;
			// stopping lets crew start both again on the next call.
			err := api.Wait()
			if !closing.Load() {
				fmt.Fprintf(os.Stderr, "crew proxmox mcp: the Proxmox API server stopped (%v)\n", err)
				os.Exit(1)
			}
		}()
		if _, err := pveexec.AddAPI(ctx, s, api, own); err != nil {
			return err
		}
	}
	err := s.Run(ctx, &mcp.StdioTransport{})
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
