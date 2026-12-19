// Package config loads, validates and resolves team configuration files.
package config

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// CurrentSchema is the only accepted team schema version.
const CurrentSchema = 1

//go:embed schema.json
var JSONSchema []byte

// Backends supported by this build.
const (
	BackendClaude = "claude-code"
	BackendCodex  = "codex"
	BackendGemini = "gemini-cli"
	BackendGrok   = "grok"
	BackendOllama = "ollama"
	BackendMock   = "mock"
	// BackendAntigravity is Google Antigravity CLI (agy) in headless stream-json mode.
	BackendAntigravity = "antigravity"
	// BackendCodeRabbit is the CodeRabbit CLI as an automated reviewer.
	BackendCodeRabbit = "coderabbit"
)

var Backends = []string{BackendClaude, BackendCodex, BackendGemini, BackendAntigravity, BackendGrok, BackendOllama, BackendCodeRabbit, BackendMock}

// Roles and permission profiles. A supervisor plans each request, assigns
// its parts to workers by size and checks the combined result; workers
// build; reviewers review; a researcher investigates on request.
const (
	RoleSupervisor = "supervisor"
	RoleWorker     = "worker"
	RoleReviewer   = "reviewer"
	// RoleResearcher investigates on request and never edits; optional.
	RoleResearcher = "researcher"

	// RolePlanner and RoleDeveloper are the old names of the supervisor and
	// worker roles. Team files and runs that use them still work: they are
	// read as supervisor and worker.
	RolePlanner   = "planner"
	RoleDeveloper = "developer"

	// Worker sizes: a small worker takes contained parts and hands its part
	// to a large worker when it gets stuck.
	SizeSmall = "small"
	SizeLarge = "large"

	PermPlan     = "plan"
	PermDevelop  = "develop"
	PermReview   = "review"
	PermResearch = "research"
)

// Roles lists every agent role, in display order.
var Roles = []string{RoleSupervisor, RoleResearcher, RoleWorker, RoleReviewer}

// Sizes lists the worker sizes.
var Sizes = []string{SizeLarge, SizeSmall}

// CanonicalRole maps the old role names to the current ones.
func CanonicalRole(role string) string {
	switch role {
	case RolePlanner:
		return RoleSupervisor
	case RoleDeveloper:
		return RoleWorker
	}
	return role
}

// workflow.apply: what happens to a run's approved work.
const (
	ApplyAuto = "auto" // merge it into the branch checked out in the repository
	ApplyOff  = "off"  // leave it on the run's branch until the operator applies it
)

const (
	PolicyMixed     = "mixed"
	PolicyLocalOnly = "local_only"

	DefaultOllamaEndpoint = "http://127.0.0.1:11434"
	DefaultGrokEndpoint   = "https://api.x.ai/v1"
	DefaultImage          = "debian:bookworm-slim"
)

type Team struct {
	SchemaVersion int               `yaml:"schema_version" json:"schema_version"`
	DataPolicy    string            `yaml:"data_policy,omitempty" json:"data_policy"`
	Agents        map[string]*Agent `yaml:"agents" json:"agents"`
	Workflow      Workflow          `yaml:"workflow,omitempty" json:"workflow"`
	Execution     Execution         `yaml:"execution,omitempty" json:"execution"`
	Limits        Limits            `yaml:"limits,omitempty" json:"limits"`
	Inference     Inference         `yaml:"inference,omitempty" json:"inference"`
	Publish       Publish           `yaml:"publish,omitempty" json:"publish"`
	// MCPServers are external MCP servers (GitHub, Jenkins, ...) whose tools
	// agents may call through crew's policy.
	MCPServers map[string]*MCPServer `yaml:"mcp_servers,omitempty" json:"mcp_servers,omitempty"`
	// SkipGlobalMCP names servers for every project (crew's global.yaml)
	// that this team does without; "*" skips them all.
	SkipGlobalMCP []string `yaml:"skip_global_mcp_servers,omitempty" json:"skip_global_mcp_servers,omitempty"`
	// Automations are named recurring jobs started by `crew automate`.
	Automations map[string]*Automation `yaml:"automations,omitempty" json:"automations,omitempty"`
	// Plugins are the add-ons installed on this computer that the team
	// uses, by id, with their settings (see package plugin).
	Plugins map[string]*PluginUse `yaml:"plugins,omitempty" json:"plugins,omitempty"`

	// Skills are the Agent Skill files of the plugins the team enables,
	// added when the team is loaded with them.
	Skills []*Skill `yaml:"-" json:"skills,omitempty"`

	// AgentOrder keeps the file order of agents for stable display.
	AgentOrder []string `yaml:"-" json:"agent_order"`
	// Sources records where each effective value came from.
	Sources map[string]string `yaml:"-" json:"sources,omitempty"`

	// global: these are the servers for every project, not a team's.
	global bool
}

type Agent struct {
	Role    string `yaml:"role,omitempty" json:"role"`
	Backend string `yaml:"backend" json:"backend"`
	Model   string `yaml:"model,omitempty" json:"model,omitempty"`
	// Effort is the reasoning effort for backends that support it
	// (claude-code, codex, antigravity).
	Effort      string `yaml:"effort,omitempty" json:"effort,omitempty"`
	Endpoint    string `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	APIKeyEnv   string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	Permissions string `yaml:"permissions,omitempty" json:"permissions"`
	// Size is a worker's size: small workers take contained parts, large
	// ones take the core work and the parts small workers get stuck on.
	Size string `yaml:"size,omitempty" json:"size,omitempty"`
	// Supervisor puts a worker in that supervisor's group. Workers with no
	// supervisor are shared by every supervisor.
	Supervisor   string         `yaml:"supervisor,omitempty" json:"supervisor,omitempty"`
	Instructions string         `yaml:"instructions,omitempty" json:"instructions,omitempty"`
	Options      map[string]any `yaml:"options,omitempty" json:"options,omitempty"`
	ContextSize  int            `yaml:"context_tokens,omitempty" json:"context_tokens,omitempty"`
	Script       string         `yaml:"script,omitempty" json:"script,omitempty"` // mock backend scenario
	// MaxTurnMinutes overrides limits.max_turn_minutes for this agent
	// (CodeRabbit reviews take longer than a model turn).
	MaxTurnMinutes Limit `yaml:"max_turn_minutes,omitempty" json:"max_turn_minutes,omitempty"`
}

// Automation is a recurring job: crew starts a run for Task every
// IntervalMinutes, with the named supervisor when one is set.
type Automation struct {
	Task            string `yaml:"task" json:"task"`
	IntervalMinutes int    `yaml:"interval_minutes" json:"interval_minutes"`
	// Planner names the supervisor that plans the job's runs; supervisor is
	// the same setting under its new name.
	Planner    string `yaml:"planner,omitempty" json:"planner,omitempty"`
	Supervisor string `yaml:"supervisor,omitempty" json:"supervisor,omitempty"`
}

// MaxIntervalMinutes bounds a job's interval (ten years), well inside what a
// time.Duration can hold.
const MaxIntervalMinutes = 5256000

// DefaultPlanner is the supervisor that plans a run when none is named:
// the first one with the plan profile that is not the agent answering the
// human's questions, else the first with the plan profile. It is "" when
// there is no such supervisor; automations need one.
func (t *Team) DefaultPlanner() string {
	first := ""
	for _, n := range t.AgentOrder {
		a := t.Agents[n]
		if a == nil || a.Role != RoleSupervisor || a.Permissions != PermPlan {
			continue
		}
		if n != t.Workflow.HumanQuestionAgent {
			return n
		}
		if first == "" {
			first = n
		}
	}
	return first
}

// AutomationNames returns the job names in sorted order.
func (t *Team) AutomationNames() []string { return sortedKeys(t.Automations) }

type Workflow struct {
	// HumanQuestionAgent names a planning agent that answers the questions
	// agents would otherwise put to the human. Empty: questions go to the
	// human.
	HumanQuestionAgent string `yaml:"human_question_agent,omitempty" json:"human_question_agent,omitempty"`
	ApprovePlan        *bool  `yaml:"approve_plan,omitempty" json:"approve_plan"`
	// AnswerQuestions lets the planner answer a question (information,
	// analysis, advice) itself instead of planning a report for the
	// developer. A reviewer checks the answer once and their findings are
	// added to it as notes.
	AnswerQuestions  *bool `yaml:"answer_questions,omitempty" json:"answer_questions"`
	DraftPullRequest bool  `yaml:"draft_pull_request,omitempty" json:"draft_pull_request"`
	// Apply: auto merges the run's approved work into the branch checked out
	// in the repository when the run completes, so the files land in the
	// operator's folder; off leaves it on the run's branch (crew apply, or
	// Apply on the run page, merges it later). The default is auto, or off
	// when draft_pull_request is on.
	Apply              string   `yaml:"apply,omitempty" json:"apply,omitempty"`
	ApprovePublication *bool    `yaml:"approve_publication,omitempty" json:"approve_publication"`
	Checks             []string `yaml:"checks,omitempty" json:"checks,omitempty"`
	// ReviewQuorum decides a review panel (several reviewer agents):
	// all (default), majority, or any of the submitted verdicts must approve.
	ReviewQuorum  string `yaml:"review_quorum,omitempty" json:"review_quorum"`
	RequireChecks *bool  `yaml:"require_checks,omitempty" json:"require_checks"`
	// SupervisorCheck has the supervisor check the combined result once its
	// workers' parts are built, reviewed and merged: it accepts the work or
	// sends follow-up parts (limits.max_followup_rounds bounds the rounds).
	SupervisorCheck *bool `yaml:"supervisor_check,omitempty" json:"supervisor_check"`
	// CI watches the pull request's checks after crew publishes it.
	CI CI `yaml:"ci,omitempty" json:"ci"`
}

// CI configures watching the published pull request's CI checks.
type CI struct {
	// Watch keeps the run open after the draft pull request opens and
	// follows its checks until they finish.
	Watch          *bool `yaml:"watch,omitempty" json:"watch"`
	TimeoutMinutes Limit `yaml:"timeout_minutes,omitempty" json:"timeout_minutes"`
	PollSeconds    int   `yaml:"poll_seconds,omitempty" json:"poll_seconds"`
	// Required names the checks that decide the result; empty means every
	// check except skipped ones.
	Required []string `yaml:"required,omitempty" json:"required,omitempty"`
	// OnFailure: ask (approval before sending the failure to the developer),
	// auto (send it right away) or off (finish the run).
	OnFailure      string `yaml:"on_failure,omitempty" json:"on_failure"`
	MaxFixAttempts Limit  `yaml:"max_fix_attempts,omitempty" json:"max_fix_attempts"`
	// CodeRabbit: off, wait (wait for the CodeRabbit app's review of the
	// pull request and treat its comments as findings) or request (also ask
	// for that review with an @coderabbitai comment).
	CodeRabbit string `yaml:"coderabbit,omitempty" json:"coderabbit"`
}

// Supervising reports whether the supervisor checks the combined result.
// Runs pinned before the setting existed do not.
func (w Workflow) Supervising() bool { return w.SupervisorCheck != nil && *w.SupervisorCheck }

// Watching reports whether CI is watched after publication.
func (w Workflow) Watching() bool {
	return w.DraftPullRequest && (w.CI.Watch == nil || *w.CI.Watch)
}

type Execution struct {
	Mode                  string `yaml:"mode,omitempty" json:"mode"`
	Image                 string `yaml:"image,omitempty" json:"image,omitempty"`
	Network               string `yaml:"network,omitempty" json:"network"`
	MaxConcurrentTurns    int    `yaml:"max_concurrent_turns,omitempty" json:"max_concurrent_turns"`
	MaxWritersPerRun      int    `yaml:"max_writers_per_run,omitempty" json:"max_writers_per_run"`
	CommandTimeoutSeconds int    `yaml:"command_timeout_seconds,omitempty" json:"command_timeout_seconds"`
	MaxOutputKB           int    `yaml:"max_output_kb,omitempty" json:"max_output_kb"`
	CPUs                  string `yaml:"cpus,omitempty" json:"cpus,omitempty"`
	Memory                string `yaml:"memory,omitempty" json:"memory,omitempty"`
}

// Limits bound a run. Each can be switched off with unlimited (see Limit);
// the cost limit applies only when it is set.
type Limits struct {
	MaxTotalTurns      Limit `yaml:"max_total_turns,omitempty" json:"max_total_turns"`
	MaxReviewRevisions Limit `yaml:"max_review_revisions,omitempty" json:"max_review_revisions"`
	// MaxReportRevisions bounds review rounds on a written report; reviewers
	// tend to ask for more rounds on prose, and a round costs no checks.
	MaxReportRevisions     Limit `yaml:"max_report_revisions,omitempty" json:"max_report_revisions,omitempty"`
	MaxRunMinutes          Limit `yaml:"max_run_minutes,omitempty" json:"max_run_minutes"`
	QuestionTimeoutMinutes Limit `yaml:"question_timeout_minutes,omitempty" json:"question_timeout_minutes"`
	MaxTurnMinutes         Limit `yaml:"max_turn_minutes,omitempty" json:"max_turn_minutes"`
	MaxStepsPerTurn        Limit `yaml:"max_steps_per_turn,omitempty" json:"max_steps_per_turn"`
	MaxIdleTurns           Limit `yaml:"max_idle_turns,omitempty" json:"max_idle_turns"`
	// MaxFollowupRounds bounds how many times a supervisor's check of the
	// combined result can send follow-up parts to the workers.
	MaxFollowupRounds Limit `yaml:"max_followup_rounds,omitempty" json:"max_followup_rounds,omitempty"`
	MaxCostUSD        Cost  `yaml:"max_cost_usd,omitempty" json:"max_cost_usd,omitempty"`
}

// ReportRevisions is the review-round limit for written reports:
// max_report_revisions, or by default 8 (max_review_revisions if higher,
// so none when code reviews have no limit). Runs pinned before the setting
// existed get the default too.
func (l Limits) ReportRevisions() Limit {
	switch {
	case l.MaxReportRevisions > 0 || l.MaxReportRevisions.Unlimited():
		return l.MaxReportRevisions
	case l.MaxReviewRevisions.Unlimited():
		return NoLimit
	}
	return max(8, l.MaxReviewRevisions)
}

type Inference struct {
	MaxConcurrentPerOllama int      `yaml:"max_concurrent_requests_per_ollama_endpoint,omitempty" json:"max_concurrent_requests_per_ollama_endpoint"`
	ApprovedLocalEndpoints []string `yaml:"approved_local_endpoints,omitempty" json:"approved_local_endpoints,omitempty"`
}

type Publish struct {
	Remote   string `yaml:"remote,omitempty" json:"remote"`
	Base     string `yaml:"base,omitempty" json:"base,omitempty"`
	TokenEnv string `yaml:"token_env,omitempty" json:"token_env,omitempty"`
}

// Error collects every validation problem so operators can fix them at once.
type Error struct{ Problems []string }

func (e *Error) Error() string {
	return "invalid team configuration:\n  - " + strings.Join(e.Problems, "\n  - ")
}

// Load reads, strictly decodes, defaults, and validates a team file.
func Load(path string) (*Team, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data, path)
}

// Parse decodes YAML with unknown fields rejected.
func Parse(data []byte, source string) (*Team, error) {
	var t Team
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return nil, &Error{Problems: []string{fmt.Sprintf("%s: %s", source, cleanYAMLError(err))}}
	}
	// Recover agent order from the document.
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err == nil && len(doc.Content) > 0 {
		root := doc.Content[0]
		for i := 0; i+1 < len(root.Content); i += 2 {
			if root.Content[i].Value == "agents" {
				m := root.Content[i+1]
				for j := 0; j+1 < len(m.Content); j += 2 {
					t.AgentOrder = append(t.AgentOrder, m.Content[j].Value)
				}
			}
		}
	}
	t.Sources = map[string]string{}
	t.markSources("file:"+source, data)
	t.ApplyDefaults()
	t.ApplyEnv()
	if err := t.Validate(); err != nil {
		return &t, err
	}
	return &t, nil
}

func cleanYAMLError(err error) string {
	s := err.Error()
	s = strings.TrimPrefix(s, "yaml: ")
	s = strings.ReplaceAll(s, "unmarshal errors:\n  ", "")
	s = strings.ReplaceAll(s, "in type config.", "in ")
	return s
}

// markSources records which top-level keys came from the file.
func (t *Team) markSources(src string, data []byte) {
	var raw map[string]any
	if yaml.Unmarshal(data, &raw) != nil {
		return
	}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		if m, ok := v.(map[string]any); ok {
			for k, vv := range m {
				walk(join(prefix, k), vv)
			}
			return
		}
		t.Sources[prefix] = src
	}
	walk("", raw)
}

func join(a, b string) string {
	if a == "" {
		return b
	}
	return a + "." + b
}

func (t *Team) setDefault(key string) {
	if _, ok := t.Sources[key]; !ok {
		t.Sources[key] = "default"
	}
}

func boolp(b bool) *bool { return &b }

// ApplyDefaults fills unset values with the proposed pilot defaults.
func (t *Team) ApplyDefaults() {
	if t.Sources == nil {
		t.Sources = map[string]string{}
	}
	if t.DataPolicy == "" {
		t.DataPolicy = PolicyMixed
		t.setDefault("data_policy")
	}
	if t.Workflow.ApprovePlan == nil {
		t.Workflow.ApprovePlan = boolp(true)
		t.setDefault("workflow.approve_plan")
	}
	if t.Workflow.ApprovePublication == nil {
		t.Workflow.ApprovePublication = boolp(true)
		t.setDefault("workflow.approve_publication")
	}
	if t.Workflow.AnswerQuestions == nil {
		t.Workflow.AnswerQuestions = boolp(true)
		t.setDefault("workflow.answer_questions")
	}
	if t.Workflow.ReviewQuorum == "" {
		t.Workflow.ReviewQuorum = "all"
		t.setDefault("workflow.review_quorum")
	}
	if t.Workflow.RequireChecks == nil {
		t.Workflow.RequireChecks = boolp(true)
		t.setDefault("workflow.require_checks")
	}
	if t.Workflow.SupervisorCheck == nil {
		t.Workflow.SupervisorCheck = boolp(true)
		t.setDefault("workflow.supervisor_check")
	}
	if t.Workflow.Apply == "" {
		t.Workflow.Apply = t.defaultApply()
		t.setDefault("workflow.apply")
	}
	ci := &t.Workflow.CI
	if ci.Watch == nil {
		ci.Watch = boolp(true)
		t.setDefault("workflow.ci.watch")
	}
	if ci.TimeoutMinutes == 0 {
		ci.TimeoutMinutes = 60
		t.setDefault("workflow.ci.timeout_minutes")
	}
	if ci.PollSeconds == 0 {
		ci.PollSeconds = 30
		t.setDefault("workflow.ci.poll_seconds")
	}
	if ci.OnFailure == "" {
		ci.OnFailure = "ask"
		t.setDefault("workflow.ci.on_failure")
	}
	if ci.MaxFixAttempts == 0 {
		ci.MaxFixAttempts = 2
		t.setDefault("workflow.ci.max_fix_attempts")
	}
	if ci.CodeRabbit == "" {
		ci.CodeRabbit = "off"
		t.setDefault("workflow.ci.coderabbit")
	}
	e := &t.Execution
	if e.Mode == "" {
		e.Mode = "container"
		t.setDefault("execution.mode")
	}
	if e.Image == "" {
		e.Image = DefaultImage
		t.setDefault("execution.image")
	}
	if e.Network == "" {
		if t.DataPolicy == PolicyLocalOnly {
			e.Network = "none"
		} else {
			e.Network = "bridge"
		}
		t.setDefault("execution.network")
	}
	if e.CommandTimeoutSeconds == 0 {
		e.CommandTimeoutSeconds = 600
		t.setDefault("execution.command_timeout_seconds")
	}
	if e.MaxOutputKB == 0 {
		e.MaxOutputKB = 256
		t.setDefault("execution.max_output_kb")
	}
	l := &t.Limits
	defLimit := func(p *Limit, v Limit, key string) {
		if *p == 0 {
			*p = v
			t.setDefault(key)
		}
	}
	defLimit(&l.MaxTotalTurns, 100, "limits.max_total_turns")
	defLimit(&l.MaxReviewRevisions, 5, "limits.max_review_revisions")
	defLimit(&l.MaxReportRevisions, l.ReportRevisions(), "limits.max_report_revisions")
	defLimit(&l.MaxRunMinutes, 120, "limits.max_run_minutes")
	defLimit(&l.QuestionTimeoutMinutes, 30, "limits.question_timeout_minutes")
	defLimit(&l.MaxTurnMinutes, 30, "limits.max_turn_minutes")
	defLimit(&l.MaxStepsPerTurn, 60, "limits.max_steps_per_turn")
	defLimit(&l.MaxIdleTurns, 3, "limits.max_idle_turns")
	defLimit(&l.MaxFollowupRounds, 2, "limits.max_followup_rounds")
	if t.Inference.MaxConcurrentPerOllama == 0 {
		t.Inference.MaxConcurrentPerOllama = 1
		t.setDefault("inference.max_concurrent_requests_per_ollama_endpoint")
	}
	if t.Publish.Remote == "" {
		t.Publish.Remote = "origin"
		t.setDefault("publish.remote")
	}
	t.canonicalRoles()
	for name, a := range t.Agents {
		if a == nil {
			continue
		}
		if a.Role == "" {
			switch r := CanonicalRole(name); r {
			case RoleSupervisor, RoleWorker, RoleReviewer, RoleResearcher:
				a.Role = r
				t.setDefault("agents." + name + ".role")
			}
		}
		if a.Role == RoleWorker && a.Size == "" {
			a.Size = SizeLarge
			t.setDefault("agents." + name + ".size")
		}
		if a.Permissions == "" {
			switch a.Role {
			case RoleSupervisor:
				a.Permissions = PermPlan
			case RoleWorker:
				a.Permissions = PermDevelop
			case RoleReviewer:
				a.Permissions = PermReview
			case RoleResearcher:
				a.Permissions = PermResearch
			}
			t.setDefault("agents." + name + ".permissions")
		}
		if a.Backend == BackendOllama && a.Endpoint == "" {
			a.Endpoint = DefaultOllamaEndpoint
			t.setDefault("agents." + name + ".endpoint")
		}
		if a.Backend == BackendCodeRabbit && a.MaxTurnMinutes == 0 {
			a.MaxTurnMinutes = 45
			t.setDefault("agents." + name + ".max_turn_minutes")
		}
		if a.Backend == BackendGrok {
			if a.Endpoint == "" {
				a.Endpoint = DefaultGrokEndpoint
				t.setDefault("agents." + name + ".endpoint")
			}
			if a.APIKeyEnv == "" {
				a.APIKeyEnv = "XAI_API_KEY"
				t.setDefault("agents." + name + ".api_key_env")
			}
		}
	}
	// Every worker can work at once (each in its own copy), with room for
	// a supervisor or reviewer turn beside them.
	devs := 0
	for _, a := range t.Agents {
		if a != nil && a.Role == RoleWorker {
			devs++
		}
	}
	if e.MaxConcurrentTurns == 0 {
		e.MaxConcurrentTurns = min(16, max(2, devs+1))
		t.setDefault("execution.max_concurrent_turns")
	}
	if e.MaxWritersPerRun == 0 {
		e.MaxWritersPerRun = max(1, devs)
		t.setDefault("execution.max_writers_per_run")
	}
	if len(t.AgentOrder) != len(t.Agents) {
		t.AgentOrder = t.AgentOrder[:0]
		for _, r := range Roles {
			for _, n := range sortedKeys(t.Agents) {
				if a := t.Agents[n]; a != nil && a.Role == r {
					t.AgentOrder = append(t.AgentOrder, n)
				}
			}
		}
		for _, n := range sortedKeys(t.Agents) {
			if !contains(t.AgentOrder, n) {
				t.AgentOrder = append(t.AgentOrder, n)
			}
		}
	}
	for _, j := range t.Automations {
		if j != nil && j.Planner == "" {
			j.Planner = j.Supervisor
		}
	}
	t.defaultMCP()
}

// canonicalRoles reads the old role names (planner, developer) as the
// current ones (supervisor, worker).
func (t *Team) canonicalRoles() {
	for _, a := range t.Agents {
		if a != nil {
			a.Role = CanonicalRole(a.Role)
		}
	}
}

// ApplyEnv applies operator overrides from the environment, which take
// precedence over the file.
func (t *Team) ApplyEnv() {
	if v := os.Getenv("CREW_EXECUTION_MODE"); v != "" {
		t.Execution.Mode = v
		t.Sources["execution.mode"] = "env:CREW_EXECUTION_MODE"
	}
	if v := os.Getenv("CREW_MAX_TOTAL_TURNS"); v != "" {
		if n, err := ParseLimit(v); err == nil && (n > 0 || n.Unlimited()) {
			t.Limits.MaxTotalTurns = n
			t.Sources["limits.max_total_turns"] = "env:CREW_MAX_TOTAL_TURNS"
		}
	}
}

// Override applies a command-line override (highest precedence).
func (t *Team) Override(key, value string) error {
	switch key {
	case "execution.mode":
		t.Execution.Mode = value
	case "data_policy":
		t.DataPolicy = value
	case "workflow.draft_pull_request":
		t.Workflow.DraftPullRequest = value == "true"
		if t.Sources["workflow.apply"] == "default" {
			t.Workflow.Apply = t.defaultApply()
		}
	case "workflow.apply":
		t.Workflow.Apply = value
	case "workflow.approve_plan":
		t.Workflow.ApprovePlan = boolp(value == "true")
	default:
		return fmt.Errorf("unsupported override %q", key)
	}
	t.Sources[key] = "flag"
	return t.Validate()
}

// defaultApply: work that goes to a pull request stays off the operator's
// branch unless they ask for both.
func (t *Team) defaultApply() string {
	if t.Workflow.DraftPullRequest {
		return ApplyOff
	}
	return ApplyAuto
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Validate reports every problem with actionable messages.
func (t *Team) Validate() error {
	var p []string
	add := func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) }

	if t.SchemaVersion != CurrentSchema {
		add("schema_version must be %d (got %d)", CurrentSchema, t.SchemaVersion)
	}
	if t.DataPolicy != PolicyMixed && t.DataPolicy != PolicyLocalOnly {
		add("data_policy must be %q or %q (got %q)", PolicyMixed, PolicyLocalOnly, t.DataPolicy)
	}
	if len(t.Agents) == 0 {
		add("agents: at least one supervisor, worker and reviewer are required")
	}
	roles := map[string]int{}
	for _, name := range t.AgentOrder {
		a := t.Agents[name]
		if a == nil {
			add("agents.%s: empty agent definition", name)
			continue
		}
		where := "agents." + name
		if name == "human" || strings.ContainsAny(name, " \t/\\:") || name == "" {
			add("%s: invalid agent name (reserved or contains whitespace, slashes or colons)", where)
		}
		switch a.Role {
		case RoleSupervisor, RoleWorker, RoleReviewer, RoleResearcher:
			roles[a.Role]++
		case "":
			add("%s.role: required when the agent name is not supervisor, worker, reviewer or researcher", where)
		default:
			add("%s.role: unknown role %q (supervisor, worker, reviewer, researcher)", where, a.Role)
		}
		switch {
		case a.Role != RoleWorker && a.Size != "":
			add("%s.size: only workers have a size", where)
		case a.Role == RoleWorker && a.Size != SizeSmall && a.Size != SizeLarge:
			add("%s.size must be small or large (got %q)", where, a.Size)
		}
		if a.Supervisor != "" {
			s := t.Agents[a.Supervisor]
			switch {
			case a.Role != RoleWorker:
				add("%s.supervisor: only workers belong to a supervisor's group", where)
			case s == nil:
				add("%s.supervisor: no agent named %q", where, a.Supervisor)
			case s.Role != RoleSupervisor:
				add("%s.supervisor: %q is a %s, not a supervisor", where, a.Supervisor, s.Role)
			}
		}
		if !contains(Backends, a.Backend) {
			add("%s.backend: unknown backend %q (supported: %s)", where, a.Backend, strings.Join(Backends, ", "))
		}
		switch a.Permissions {
		case PermPlan, PermDevelop, PermReview, PermResearch:
		default:
			add("%s.permissions: unknown profile %q (plan, develop, review, research)", where, a.Permissions)
		}
		if a.Role == RoleWorker && a.Permissions != PermDevelop {
			add("%s.permissions: the worker role requires the develop profile", where)
		}
		if a.Role != RoleWorker && a.Permissions == PermDevelop {
			add("%s.permissions: only workers may use the develop profile (the only one that edits files)", where)
		}
		if (a.Role == RoleResearcher) != (a.Permissions == PermResearch) && a.Permissions != "" && a.Role != "" {
			add("%s.permissions: the researcher role and the research profile go together", where)
		}
		if strings.HasPrefix(strings.TrimSpace(a.Model), "<") {
			add("%s.model: %q is a placeholder; replace it with an available, qualified model", where, a.Model)
		}
		if a.Model != "" && !strings.HasPrefix(strings.TrimSpace(a.Model), "<") {
			if msg := validateModel(a.Backend, a.Model); msg != "" {
				add("%s.model: %s", where, msg)
			}
		}
		if a.Effort != "" {
			if msg := validateEffort(a.Backend, a.Effort); msg != "" {
				add("%s.effort: %s", where, msg)
			}
		}
		switch a.Backend {
		case BackendGrok:
			if a.Model == "" {
				add("%s.model: required for the grok backend (a tool-capable xAI model)", where)
			}
			if a.APIKeyEnv == "" {
				add("%s.api_key_env: required for the grok backend", where)
			}
		case BackendOllama:
			if a.Model == "" {
				add("%s.model: required for the ollama backend (an installed tool-capable model)", where)
			}
			if _, err := url.Parse(a.Endpoint); err != nil || !strings.HasPrefix(a.Endpoint, "http") {
				add("%s.endpoint: invalid URL %q", where, a.Endpoint)
			}
		case BackendCodeRabbit:
			if a.Role != RoleReviewer {
				add("%s.backend: coderabbit only reviews code; use it for a reviewer agent", where)
			}
			if a.Model != "" {
				add("%s.model: the coderabbit backend does not take a model", where)
			}
			if g, ok := a.Options["gate"]; ok {
				switch g {
				case "critical", "major", "minor", "trivial", "info":
				default:
					add("%s.options.gate must be critical, major, minor, trivial or info (got %v)", where, g)
				}
			}
		case BackendMock:
			switch a.Script {
			case "", "default", "ask-human", "changes-once", "fail-auth", "slow", "report", "lose-session", "answer", "limit-once", "limit-long-once", "limit-unknown-once",
				"parts", "parts-conflict", "research", "escalate", "silent", "fail-inbox", "brief", "release", "followup", "stuck", "sized":
			default:
				add("%s.script: unknown mock script %q", where, a.Script)
			}
		}
		if a.Script != "" && a.Backend != BackendMock {
			add("%s.script: only valid for the mock backend", where)
		}
		if a.APIKeyEnv != "" && a.Backend != BackendGrok {
			add("%s.api_key_env: only used by the grok backend", where)
		}
		if a.MaxTurnMinutes < 0 && !a.MaxTurnMinutes.Unlimited() {
			add("%s.max_turn_minutes must be positive, or unlimited", where)
		}
	}
	for _, r := range []string{RoleSupervisor, RoleWorker, RoleReviewer} {
		if roles[r] == 0 {
			add("agents: a %s agent is required", r)
		}
	}
	if roles[RoleWorker] > 0 {
		for _, n := range t.AgentsByRole(RoleSupervisor) {
			if len(t.WorkersFor(n)) == 0 {
				add("agents.%s: this supervisor has no workers; put a worker in its group (supervisor: %s), or leave a worker with no supervisor so every supervisor shares it", n, n)
			}
		}
	}
	if d := t.Workflow.HumanQuestionAgent; d != "" {
		a := t.Agents[d]
		switch {
		case a == nil:
			add("workflow.human_question_agent: no agent named %q", d)
		case a.Role != RoleSupervisor || a.Permissions != PermPlan:
			add("workflow.human_question_agent: %q must be a supervisor with the plan permission profile", d)
		}
	}
	for _, name := range t.AutomationNames() {
		j := t.Automations[name]
		where := "automations." + name
		switch {
		case name == "" || strings.ContainsAny(name, " \t/\\:"):
			add("%s: invalid job name (no whitespace, slashes or colons)", where)
		case j == nil:
			add("%s: empty job definition", where)
			continue
		}
		if j == nil {
			continue
		}
		if strings.TrimSpace(j.Task) == "" {
			add("%s.task: a task description is required", where)
		}
		if j.IntervalMinutes < 1 || j.IntervalMinutes > MaxIntervalMinutes {
			add("%s.interval_minutes: must be between 1 and %d minutes (got %d)", where, MaxIntervalMinutes, j.IntervalMinutes)
		}
		if j.Supervisor != "" && j.Planner != "" && j.Supervisor != j.Planner {
			add("%s: supervisor (%q) and planner (%q) name the same setting; keep one", where, j.Supervisor, j.Planner)
		}
		if lead := j.Lead(); lead != "" {
			if a := t.Agents[lead]; a == nil || a.Role != RoleSupervisor || a.Permissions != PermPlan {
				add("%s.supervisor: %q is not a supervisor with the plan permission profile", where, lead)
			}
		} else if t.DefaultPlanner() == "" {
			add("%s.supervisor: no supervisor has the plan permission profile to plan this job", where)
		}
	}
	switch t.Workflow.ReviewQuorum {
	case "all", "majority", "any":
	default:
		add("workflow.review_quorum must be all, majority or any (got %q)", t.Workflow.ReviewQuorum)
	}
	switch t.Workflow.Apply {
	case ApplyAuto, ApplyOff:
	default:
		add("workflow.apply must be auto or off (got %q)", t.Workflow.Apply)
	}
	ci := t.Workflow.CI
	switch ci.OnFailure {
	case "ask", "auto", "off":
	default:
		add("workflow.ci.on_failure must be ask, auto or off (got %q)", ci.OnFailure)
	}
	switch ci.CodeRabbit {
	case "off", "wait", "request":
	default:
		add("workflow.ci.coderabbit must be off, wait or request (got %q)", ci.CodeRabbit)
	}
	if (ci.TimeoutMinutes < 1 && !ci.TimeoutMinutes.Unlimited()) || ci.PollSeconds < 1 || (ci.MaxFixAttempts < 0 && !ci.MaxFixAttempts.Unlimited()) {
		add("workflow.ci: timeout_minutes (or unlimited) and poll_seconds must be positive, max_fix_attempts zero or more (or unlimited)")
	}
	e := t.Execution
	if e.Mode != "container" && e.Mode != "local" {
		add("execution.mode must be container or local (got %q)", e.Mode)
	}
	if e.Network != "none" && e.Network != "bridge" {
		add("execution.network must be none or bridge (got %q)", e.Network)
	}
	if e.MaxWritersPerRun < 1 || e.MaxWritersPerRun > 16 {
		add("execution.max_writers_per_run must be between 1 and 16 (workers building at once)")
	}
	if e.MaxConcurrentTurns < 1 || e.MaxConcurrentTurns > 16 {
		add("execution.max_concurrent_turns must be between 1 and 16")
	}
	l := t.Limits
	for _, lim := range []struct {
		key string
		v   Limit
	}{
		{"max_total_turns", l.MaxTotalTurns}, {"max_review_revisions", l.MaxReviewRevisions}, {"max_report_revisions", l.MaxReportRevisions},
		{"max_run_minutes", l.MaxRunMinutes}, {"question_timeout_minutes", l.QuestionTimeoutMinutes}, {"max_turn_minutes", l.MaxTurnMinutes},
		{"max_steps_per_turn", l.MaxStepsPerTurn}, {"max_idle_turns", l.MaxIdleTurns}, {"max_followup_rounds", l.MaxFollowupRounds},
	} {
		if lim.v < 1 && !lim.v.Unlimited() {
			add("limits.%s must be positive, or unlimited for no limit (got %d)", lim.key, lim.v)
		}
	}
	if l.MaxCostUSD < 0 {
		add("limits.max_cost_usd must be positive; leave it out (or write unlimited) for no cost limit")
	}
	if t.Inference.MaxConcurrentPerOllama < 1 {
		add("inference.max_concurrent_requests_per_ollama_endpoint must be at least 1")
	}
	t.validateMCP(add)
	t.validateSkipGlobal(add)
	t.validatePlugins(add)

	if t.DataPolicy == PolicyLocalOnly {
		for _, name := range t.AgentOrder {
			a := t.Agents[name]
			if a == nil {
				continue
			}
			switch a.Backend {
			case BackendOllama:
				if !t.IsApprovedLocalEndpoint(a.Endpoint) {
					add("agents.%s.endpoint: %s is not a loopback address or an approved local endpoint, which local_only requires", name, a.Endpoint)
				}
			case BackendMock:
			default:
				add("agents.%s.backend: %s is a cloud backend, which data_policy local_only forbids", name, a.Backend)
			}
		}
		if t.Workflow.DraftPullRequest {
			add("workflow.draft_pull_request: publication is an external action, which data_policy local_only forbids")
		}
		if e.Network != "none" {
			add("execution.network must be none under data_policy local_only")
		}
		if e.Mode != "container" {
			p = append(p, "execution.mode: local_only requires container execution so network restrictions can be enforced (set CREW_ALLOW_LOCAL_EXEC=1 to accept host execution for testing)")
			if os.Getenv("CREW_ALLOW_LOCAL_EXEC") == "1" {
				p = p[:len(p)-1]
			}
		}
	}
	if len(p) > 0 {
		return &Error{Problems: p}
	}
	return nil
}

var (
	claudeModel = regexp.MustCompile(`^(opus|sonnet|haiku|fable|default|best|opusplan|claude-[a-z0-9.\-]+)(\[1m\])?$`)
	geminiModel = regexp.MustCompile(`^(gemini-[a-z0-9.\-]+|auto|pro|flash|flash-lite)$`)
	grokModel   = regexp.MustCompile(`^grok-[a-z0-9.\-]+$`)
)

// effortLevels lists the reasoning effort values each backend accepts.
var effortLevels = map[string][]string{
	BackendClaude:      {"low", "medium", "high", "xhigh", "max"},
	BackendAntigravity: {"low", "medium", "high", "xhigh", "max"},
	BackendCodex:       {"low", "medium", "high", "xhigh", "max", "ultra"},
}

// EffortOK reports whether a backend takes a reasoning effort level.
func EffortOK(backend, effort string) bool { return validateEffort(backend, effort) == "" }

func validateEffort(backend, effort string) string {
	levels, ok := effortLevels[backend]
	if !ok {
		return fmt.Sprintf("the %s backend does not take a reasoning effort", backend)
	}
	if !contains(levels, effort) {
		return fmt.Sprintf("%q is not a %s effort (%s)", effort, backend, strings.Join(levels, ", "))
	}
	return ""
}

// validateModel checks that a model identifier is plausible for a backend.
func validateModel(backend, model string) string {
	switch backend {
	case BackendClaude:
		if !claudeModel.MatchString(model) {
			return fmt.Sprintf("%q is not a Claude Code model alias or claude-* model name", model)
		}
	case BackendGemini:
		if !geminiModel.MatchString(model) {
			return fmt.Sprintf("%q is not a Gemini model name (gemini-*)", model)
		}
	case BackendGrok:
		if !grokModel.MatchString(model) {
			return fmt.Sprintf("%q is not an xAI model name (grok-*)", model)
		}
	case BackendMock:
		return "the mock backend does not take a model"
	}
	return ""
}

// IsApprovedLocalEndpoint reports whether an inference endpoint is local.
func (t *Team) IsApprovedLocalEndpoint(endpoint string) bool {
	for _, e := range t.Inference.ApprovedLocalEndpoints {
		if strings.TrimRight(e, "/") == strings.TrimRight(endpoint, "/") {
			return true
		}
	}
	return IsLoopback(endpoint)
}

// IsLoopback reports whether the URL's host is a loopback address.
func IsLoopback(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// AgentLocation reports whether an agent's inference runs locally or in a
// cloud service.
func (t *Team) AgentLocation(name string) string {
	a := t.Agents[name]
	if a == nil {
		return "unknown"
	}
	switch a.Backend {
	case BackendMock:
		return "local"
	case BackendOllama:
		if t.IsApprovedLocalEndpoint(a.Endpoint) {
			return "local"
		}
		return "remote"
	}
	return "cloud"
}

// Parallel reports whether the team has several workers. Each then builds
// its part of a plan in its own copy, and approved parts are merged into
// the run branch.
func (t *Team) Parallel() bool { return len(t.AgentsByRole(RoleWorker)) > 1 }

// AgentsByRole returns agent names with the given role (old names allowed)
// in display order.
func (t *Team) AgentsByRole(role string) []string {
	role = CanonicalRole(role)
	var out []string
	for _, n := range t.AgentOrder {
		if a := t.Agents[n]; a != nil && CanonicalRole(a.Role) == role {
			out = append(out, n)
		}
	}
	return out
}

// WorkersFor lists the workers a supervisor can assign work to: its own
// group first, then the shared workers (those with no supervisor). An
// unknown or empty supervisor gets every worker.
func (t *Team) WorkersFor(supervisor string) []string {
	var own, shared []string
	for _, n := range t.AgentsByRole(RoleWorker) {
		switch s := t.Agents[n].Supervisor; {
		case s == "":
			shared = append(shared, n)
		case s == supervisor:
			own = append(own, n)
		}
	}
	if s := t.Agents[supervisor]; s == nil || s.Role != RoleSupervisor {
		return t.AgentsByRole(RoleWorker)
	}
	return append(own, shared...)
}

// WorkerSize is a worker's size; large unless set to small.
func (t *Team) WorkerSize(name string) string {
	if a := t.Agents[name]; a != nil && a.Size == SizeSmall {
		return SizeSmall
	}
	return SizeLarge
}

// Lead is the supervisor that plans the job's runs, under either name.
func (j *Automation) Lead() string {
	if j.Supervisor != "" {
		return j.Supervisor
	}
	return j.Planner
}

// Snapshot returns the canonical JSON and its hash, pinned to a run.
func (t *Team) Snapshot() ([]byte, string, error) {
	b, err := json.Marshal(t)
	if err != nil {
		return nil, "", err
	}
	h := sha256.Sum256(b)
	return b, hex.EncodeToString(h[:]), nil
}

// FromSnapshot restores a pinned configuration. Runs pinned with the old
// role names read them as the new ones.
func FromSnapshot(b []byte) (*Team, error) {
	var t Team
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	if t.Sources == nil {
		t.Sources = map[string]string{}
	}
	t.canonicalRoles()
	return &t, nil
}

// Effective renders the resolved configuration with value sources.
func (t *Team) Effective() string {
	var b strings.Builder
	line := func(key string, val any) {
		src := t.Sources[key]
		if src == "" {
			src = t.globalSource(key)
		}
		if src == "" {
			src = t.pluginSource(key)
		}
		if src == "" {
			src = "file"
		}
		fmt.Fprintf(&b, "  %-52s %-28v (%s)\n", key, fmt.Sprint(val), src)
	}
	b.WriteString("effective configuration (precedence: default < file < env < flag)\n")
	line("schema_version", t.SchemaVersion)
	line("data_policy", t.DataPolicy)
	for _, n := range t.AgentOrder {
		a := t.Agents[n]
		if a == nil {
			continue
		}
		p := "agents." + n
		line(p+".role", a.Role)
		line(p+".backend", a.Backend)
		if a.Model != "" {
			line(p+".model", a.Model)
		}
		if a.Effort != "" {
			line(p+".effort", a.Effort)
		}
		if a.Endpoint != "" {
			line(p+".endpoint", a.Endpoint)
		}
		if a.APIKeyEnv != "" {
			line(p+".api_key_env", a.APIKeyEnv+" (reference only)")
		}
		if a.MaxTurnMinutes != 0 {
			line(p+".max_turn_minutes", a.MaxTurnMinutes)
		}
		line(p+".permissions", a.Permissions)
		if a.Role == RoleWorker {
			line(p+".size", t.WorkerSize(n))
			if a.Supervisor != "" {
				line(p+".supervisor", a.Supervisor)
			}
		}
		fmt.Fprintf(&b, "  %-52s %s\n", p+".location", t.AgentLocation(n))
	}
	line("workflow.approve_plan", *t.Workflow.ApprovePlan)
	line("workflow.answer_questions", *t.Workflow.AnswerQuestions)
	if d := t.Workflow.HumanQuestionAgent; d != "" {
		line("workflow.human_question_agent", d)
	}
	line("workflow.draft_pull_request", t.Workflow.DraftPullRequest)
	if t.Workflow.Apply == "" {
		line("workflow.apply", ApplyOff+" (the run started before workflow.apply existed)")
	} else {
		line("workflow.apply", t.Workflow.Apply)
	}
	line("workflow.approve_publication", *t.Workflow.ApprovePublication)
	line("workflow.require_checks", *t.Workflow.RequireChecks)
	line("workflow.supervisor_check", t.Workflow.Supervising())
	if n := len(t.AgentsByRole(RoleReviewer)); n > 1 {
		line("workflow.review_quorum", fmt.Sprintf("%s (panel of %d reviewers)", t.Workflow.ReviewQuorum, n))
	}
	if len(t.Workflow.Checks) > 0 {
		line("workflow.checks", strings.Join(t.Workflow.Checks, " ; "))
	}
	if t.Workflow.DraftPullRequest {
		ci := t.Workflow.CI
		line("workflow.ci.watch", *ci.Watch)
		if *ci.Watch {
			line("workflow.ci.timeout_minutes", ci.TimeoutMinutes)
			line("workflow.ci.poll_seconds", ci.PollSeconds)
			if len(ci.Required) > 0 {
				line("workflow.ci.required", strings.Join(ci.Required, ", "))
			}
			line("workflow.ci.on_failure", ci.OnFailure)
			line("workflow.ci.max_fix_attempts", ci.MaxFixAttempts)
			line("workflow.ci.coderabbit", ci.CodeRabbit)
		}
	}
	line("execution.mode", t.Execution.Mode)
	line("execution.image", t.Execution.Image)
	line("execution.network", t.Execution.Network)
	line("execution.max_concurrent_turns", t.Execution.MaxConcurrentTurns)
	line("execution.max_writers_per_run", t.Execution.MaxWritersPerRun)
	line("execution.command_timeout_seconds", t.Execution.CommandTimeoutSeconds)
	line("limits.max_total_turns", t.Limits.MaxTotalTurns)
	line("limits.max_review_revisions", t.Limits.MaxReviewRevisions)
	line("limits.max_report_revisions", t.Limits.ReportRevisions())
	line("limits.max_run_minutes", t.Limits.MaxRunMinutes)
	line("limits.question_timeout_minutes", t.Limits.QuestionTimeoutMinutes)
	line("limits.max_turn_minutes", t.Limits.MaxTurnMinutes)
	line("limits.max_steps_per_turn", t.Limits.MaxStepsPerTurn)
	line("limits.max_idle_turns", t.Limits.MaxIdleTurns)
	if t.Workflow.Supervising() {
		line("limits.max_followup_rounds", t.Limits.MaxFollowupRounds)
	}
	if t.Limits.MaxCostUSD > 0 {
		line("limits.max_cost_usd", fmt.Sprintf("%.2f", t.Limits.MaxCostUSD))
	}
	line("inference.max_concurrent_requests_per_ollama_endpoint", t.Inference.MaxConcurrentPerOllama)
	line("publish.remote", t.Publish.Remote)
	t.effectiveMCP(line)
	t.effectivePlugins(line)
	for _, n := range t.AutomationNames() {
		if j := t.Automations[n]; j != nil {
			p := "automations." + n
			line(p+".interval_minutes", j.IntervalMinutes)
			if lead := j.Lead(); lead != "" {
				line(p+".supervisor", lead)
			}
		}
	}
	return b.String()
}

// ErrNotFound is returned when no team file is present.
var ErrNotFound = errors.New("team file not found")
