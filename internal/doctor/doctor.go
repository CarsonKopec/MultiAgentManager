// Package doctor checks backend availability, versions, authentication
// readiness, Git, and the execution environment without printing secrets.
package doctor

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"crew/internal/adapter"
	"crew/internal/config"
	"crew/internal/execm"
	"crew/internal/rpc"
	"crew/internal/store"
)

// Check is one diagnostic result.
type Check struct {
	Area   string `json:"area"`
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail
	Detail string `json:"detail"`
}

// Report is the doctor output.
type Report struct {
	Checks []Check `json:"checks"`
	OK     bool    `json:"ok"`
}

func (r *Report) add(area, name, status, format string, args ...any) {
	r.Checks = append(r.Checks, Check{Area: area, Name: name, Status: status, Detail: fmt.Sprintf(format, args...)})
	if status == "fail" {
		r.OK = false
	}
}

// Run executes all checks. team may be nil to survey every backend.
func Run(ctx context.Context, home string, team *config.Team, online bool) *Report {
	r := &Report{OK: true}

	// Git
	if out, err := exec.CommandContext(ctx, "git", "--version").Output(); err != nil {
		r.add("git", "git", "fail", "git is not on PATH")
	} else {
		r.add("git", "git", "ok", "%s", strings.TrimSpace(string(out)))
	}
	root := ""
	if top, err := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel").Output(); err == nil {
		root = strings.TrimSpace(string(top))
		r.add("git", "repository", "ok", "%s", root)
	} else {
		r.add("git", "repository", "warn", "the current directory is not a git repository (use --repo with crew run)")
	}

	// State
	if err := os.MkdirAll(home, 0o700); err != nil {
		r.add("state", "home", "fail", "cannot create %s: %v", home, err)
	} else if st, err := store.Open(filepath.Join(home, "crew.db")); err != nil {
		r.add("state", "database", "fail", "%v", err)
	} else {
		r.add("state", "database", "ok", "%s (schema v%d)", st.Path, st.SchemaVersion())
		st.Close()
	}
	sock := rpc.SocketPath(filepath.Join(home, "runs", fmt.Sprintf("r-probe-%d-xxxxxxxx", os.Getpid())))
	if ln, err := net.Listen("unix", sock); err == nil {
		ln.Close()
		os.Remove(sock)
		r.add("state", "client socket", "ok", "OS-protected Unix domain socket in the run directory")
	} else {
		r.add("state", "client socket", "warn", "Unix sockets unavailable (%v); loopback TCP with a token will be used", err)
	}

	// Execution
	mode := "survey"
	if team != nil {
		mode = team.Execution.Mode
	}
	sh, _ := execm.Shell()
	cerr := execm.ContainerAvailable(ctx)
	switch mode {
	case "container":
		if cerr != nil {
			r.add("execution", "container runtime", "fail", "%v (start Docker, or set execution.mode: local)", cerr)
		} else {
			r.add("execution", "container runtime", "ok", "docker is available; the runtime socket is never mounted into agent containers")
			if execm.ImagePresent(ctx, team.Execution.Image) {
				r.add("execution", "image", "ok", "%s present", team.Execution.Image)
			} else {
				r.add("execution", "image", "warn", "%s is not present locally; pull it explicitly: docker pull %s", team.Execution.Image, team.Execution.Image)
			}
		}
		r.add("execution", "network", "ok", "agent commands run with network=%s", team.Execution.Network)
	case "local":
		r.add("execution", "local shell", "warn", "agent commands run directly on this machine with %s: no sandbox (Git worktrees still keep changes off your checkout)", sh)
		if cerr == nil {
			img, why := SuggestImage(root)
			r.add("execution", "container mode", "warn", "Docker is available: run agent commands in containers instead with crew doctor --use-containers (image %s, from %s; or pass --image)", img, why)
		} else {
			r.add("execution", "container mode", "warn", "install or start Docker to run agent commands in containers (execution.mode: container)")
		}
	default:
		r.add("execution", "local shell", "ok", "%s", sh)
		if cerr != nil {
			r.add("execution", "container runtime", "warn", "%v", cerr)
		} else {
			r.add("execution", "container runtime", "ok", "docker is available")
		}
	}

	// Backends
	type target struct {
		name  string
		agent config.Agent
	}
	var targets []target
	if team != nil {
		for _, n := range team.AgentOrder {
			targets = append(targets, target{n, *team.Agents[n]})
		}
	} else {
		targets = []target{
			{"", config.Agent{Backend: config.BackendClaude}},
			{"", config.Agent{Backend: config.BackendCodex}},
			{"", config.Agent{Backend: config.BackendGemini}},
			{"", config.Agent{Backend: config.BackendAntigravity}},
			{"", config.Agent{Backend: config.BackendGrok, APIKeyEnv: "XAI_API_KEY", Endpoint: config.DefaultGrokEndpoint}},
			{"", config.Agent{Backend: config.BackendOllama, Endpoint: config.DefaultOllamaEndpoint}},
			{"", config.Agent{Backend: config.BackendCodeRabbit}},
			{"", config.Agent{Backend: config.BackendMock}},
		}
	}
	seen := map[string]string{} // probe key -> status of the first probe
	for _, t := range targets {
		key := t.agent.Backend + "|" + t.agent.Model + "|" + t.agent.Endpoint
		label := t.agent.Backend
		if t.name != "" {
			label = t.name + " (" + t.agent.Backend + ")"
		}
		ad, err := adapter.Get(t.agent.Backend)
		if err != nil {
			r.add("backend", label, "fail", "%v", err)
			continue
		}
		if st, ok := seen[key]; ok && t.name != "" {
			r.add("backend", label, st, "same backend and model as above")
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		var p adapter.Probe
		if t.agent.Backend == config.BackendOllama && t.agent.Model == "" {
			// Survey mode: only check the endpoint.
			p = ad.Probe(pctx, config.Agent{Backend: config.BackendOllama, Endpoint: t.agent.Endpoint, Model: "(any)"}, false)
			if len(p.Problems) > 0 && strings.Contains(p.Problems[0], "not installed") {
				p.Problems = nil
				p.OK = true
			}
		} else {
			p = ad.Probe(pctx, t.agent, online)
		}
		cancel()
		caps := ad.Capabilities()
		detail := []string{}
		if p.Version != "" {
			detail = append(detail, "version "+p.Version)
		}
		if p.Auth != "" {
			detail = append(detail, "auth: "+p.Auth)
		}
		if p.Model != "" && p.Model != "(any)" {
			m := "model " + p.Model
			if p.Digest != "" {
				m += " @" + p.Digest[:min(12, len(p.Digest))]
			}
			detail = append(detail, m)
		}
		if p.Location != "" {
			detail = append(detail, p.Location)
		}
		detail = append(detail, fmt.Sprintf("tools via %s; resume=%v usage=%v cost=%v approvals=%v", caps.ToolInterface, caps.SessionResume, caps.Usage, caps.Cost, caps.ApprovalRouting))
		if p.Detail != "" {
			detail = append(detail, p.Detail)
		}
		status := "ok"
		if !p.OK {
			status = "fail"
			if team == nil {
				status = "warn" // survey: an unavailable backend is not an error
			}
			detail = append(detail, p.Problems...)
		}
		seen[key] = status
		r.add("backend", label, status, "%s", strings.Join(detail, "; "))
		for _, w := range p.Warnings {
			r.add("backend", label, "warn", "%s", w)
		}
	}

	if team != nil {
		checkMCP(ctx, r, team, online)
		if team.Workflow.DraftPullRequest {
			if out, err := exec.CommandContext(ctx, "gh", "auth", "status").CombinedOutput(); err != nil {
				r.add("publish", "gh", "fail", "draft pull requests need an authenticated gh CLI: %s", firstLine(string(out)))
			} else {
				r.add("publish", "gh", "ok", "authenticated")
			}
		}
		if team.DataPolicy == config.PolicyLocalOnly {
			r.add("policy", "data_policy", "ok", "local_only: cloud backends rejected, publication disabled, container network none")
		} else {
			var cloud []string
			for _, n := range team.AgentOrder {
				if loc := team.AgentLocation(n); loc != "local" {
					cloud = append(cloud, n+"="+loc)
				}
			}
			if len(cloud) > 0 {
				r.add("policy", "data_policy", "warn", "mixed: messages and artifacts sent to %s leave this machine", strings.Join(cloud, ", "))
			}
		}
		if team.Execution.Mode == "container" {
			for _, n := range team.AgentOrder {
				if b := team.Agents[n].Backend; b == config.BackendCodex {
					r.add("policy", n, "warn", "codex runs its own shell commands in the Codex sandbox, not the crew container; crew checks still use the container")
				}
			}
		}
	}
	return r
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
