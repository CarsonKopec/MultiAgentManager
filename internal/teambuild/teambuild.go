// Package teambuild makes a team file from a preset and the agents chosen
// for it. It is the team builder behind crew init --preset, crew api's
// team_builder and build_team, and the editors' Build a team pages.
//
// A preset sets how the team spends tokens: which of each AI's models an
// agent gets by default, its reasoning effort, the workflow's checks and the
// run's limits. The builder's user picks how many agents of each kind there
// are, and each one's AI and model; Fill gives the ones left out the
// preset's choices.
package teambuild

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"crew/internal/adapter"
	"crew/internal/config"
)

// Kinds of agent, as the editors' Add agent offers them.
const (
	KindSupervisor = "supervisor"
	KindWorker     = "worker"
	KindSmall      = "worker:small"
	KindReviewer   = "reviewer"
	KindResearcher = "researcher"
)

// Kind is a kind of agent and how many of it a team may have.
type Kind struct {
	ID  string `json:"id"`
	Min int    `json:"min"`
	Max int    `json:"max"`
}

// Kinds lists the kinds in the order a team file lists its agents.
var Kinds = []Kind{
	{KindSupervisor, 1, 3},
	{KindWorker, 1, 6},
	{KindSmall, 0, 4},
	{KindReviewer, 1, 4},
	{KindResearcher, 0, 2},
}

func kindOf(id string) (Kind, bool) {
	i := slices.IndexFunc(Kinds, func(k Kind) bool { return k.ID == id })
	if i < 0 {
		return Kind{}, false
	}
	return Kinds[i], true
}

// part is the team part a kind plays, as models' Fit names them.
func part(kind string) string {
	if kind == KindSmall {
		return adapter.FitSmall
	}
	return kind
}

// Backends lists the AIs the builder offers, in the order it offers them.
var Backends = []string{
	config.BackendClaude, config.BackendCodex, config.BackendGemini, config.BackendAntigravity,
	config.BackendGrok, config.BackendOllama, config.BackendCodeRabbit,
}

// Offers reports whether an agent of a kind can run on a backend: CodeRabbit
// only reviews.
func Offers(backend, kind string) bool {
	if backend == config.BackendCodeRabbit {
		return kind == KindReviewer
	}
	return slices.Contains(Backends, backend)
}

// How a preset picks a model for a team part from a backend's models.
type pickRule int

const (
	pickCheapest  pickRule = iota // the cheapest model, whatever the part
	pickFitLean                   // the cheapest model that suits the part (with no prices: one no stronger than the part needs)
	pickFitStrong                 // the backend's default if it suits the part, else the strongest that does
)

// Preset is one way to build a team.
type Preset struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	About string `json:"about"`
	// Backend is the AI each agent starts on.
	Backend string `json:"backend"`
	// Backends, when set, are the only AIs the preset allows.
	Backends []string `json:"backends,omitempty"`
	// Counts is how many agents of each kind the team starts with.
	Counts map[string]int `json:"counts"`

	pick   pickRule
	effort string // each agent's reasoning effort, where its backend takes one
	body   func(b *writer, agents []named)
}

// Presets lists the builder's presets.
var Presets = []Preset{
	{
		ID: "lowest-tokens", Title: "Lowest token usage",
		About:   "The cheapest model of each AI, low reasoning effort, one round of review and tight turn limits.",
		Backend: config.BackendClaude,
		Counts:  map[string]int{KindSupervisor: 1, KindWorker: 1, KindReviewer: 1},
		pick:    pickCheapest, effort: "low",
		body: func(b *writer, agents []named) {
			b.workflow(false, "")
			b.execution()
			b.limits(40, 1, 45, 0)
		},
	},
	{
		ID: "balanced", Title: "Balanced",
		About:   "A strong supervisor and reviewer, mid-size workers, and small helpers on the cheapest model.",
		Backend: config.BackendClaude,
		Counts:  map[string]int{KindSupervisor: 1, KindWorker: 2, KindSmall: 1, KindReviewer: 1},
		pick:    pickFitLean,
		body: func(b *writer, agents []named) {
			b.workflow(true, "")
			b.execution()
			b.limits(100, 3, 120, 2)
		},
	},
	{
		ID: "best-quality", Title: "Best quality",
		About:   "Each AI's strongest model for its role at high effort, a review panel, more review rounds and the supervisor's final check.",
		Backend: config.BackendClaude,
		Counts:  map[string]int{KindSupervisor: 1, KindWorker: 2, KindReviewer: 2},
		pick:    pickFitStrong, effort: "high",
		body: func(b *writer, agents []named) {
			quorum := ""
			if count(agents, KindReviewer) > 1 {
				quorum = "all"
			}
			b.workflow(true, quorum)
			b.execution()
			b.limits(200, 5, 240, 3)
		},
	},
	{
		ID: "local-only", Title: "Local only",
		About:    "Ollama models on this machine: nothing leaves it, no tokens are billed, and runs happen in a container with no network.",
		Backend:  config.BackendOllama,
		Backends: []string{config.BackendOllama},
		Counts:   map[string]int{KindSupervisor: 1, KindWorker: 1, KindReviewer: 1},
		pick:     pickFitLean,
		body: func(b *writer, agents []named) {
			b.line("workflow:")
			b.kv(1, "approve_plan", "true", "you approve (and may edit) each plan")
			b.kv(1, "supervisor_check", "true", "the supervisor checks the combined result before the run ends")
			b.kv(1, "draft_pull_request", "false", "publication is forbidden under local_only")
			b.blank()
			b.line("execution:")
			b.kv(1, "mode", "container", "local_only needs a container, so the network can be shut off")
			b.kv(1, "network", "none", "")
			b.kv(1, "max_concurrent_turns", "2", "local models share this machine")
			b.kv(1, "max_writers_per_run", "1", "")
			b.blank()
			b.line("inference:")
			b.kv(1, "max_concurrent_requests_per_ollama_endpoint", "1", "")
			b.blank()
			b.limits(100, 3, 180, 2)
		},
	},
}

// Find returns the preset with an ID.
func Find(id string) (Preset, bool) {
	i := slices.IndexFunc(Presets, func(p Preset) bool { return p.ID == id })
	if i < 0 {
		return Preset{}, false
	}
	return Presets[i], true
}

// IDs lists the presets' IDs.
func IDs() []string {
	out := make([]string, len(Presets))
	for i, p := range Presets {
		out[i] = p.ID
	}
	return out
}

// Allows reports whether the preset lets an agent run on a backend.
func (p Preset) Allows(backend string) bool {
	return len(p.Backends) == 0 || slices.Contains(p.Backends, backend)
}

// Effort is the reasoning effort the preset gives an agent on a backend,
// "" for the backend's own default.
func (p Preset) Effort(backend string) string {
	if p.effort != "" && config.EffortOK(backend, p.effort) {
		return p.effort
	}
	return ""
}

// Catalog is each backend's models, as far as they are known.
type Catalog map[string][]adapter.Model

// Model is the model the preset gives an agent of a kind on a backend, from
// the backend's models; "" leaves the backend's own default (or, for a
// backend that needs a model and lists none, leaves the choice to the user).
func (p Preset) Model(backend, kind string, cat Catalog) string {
	if backend == config.BackendCodeRabbit {
		return ""
	}
	var usable []adapter.Model
	for _, m := range cat[backend] {
		if m.Tools == nil || *m.Tools {
			usable = append(usable, m)
		}
	}
	if len(usable) == 0 {
		return ""
	}
	fit := part(kind)
	var suits []adapter.Model
	for _, m := range usable {
		if slices.Contains(m.Fit, fit) {
			suits = append(suits, m)
		}
	}
	def := slices.IndexFunc(usable, func(m adapter.Model) bool { return m.Default })
	switch p.pick {
	case pickCheapest:
		if m, ok := cheapest(usable); ok {
			return m.ID
		}
		// No prices (local models): the smallest suited to small work.
		smalls := slices.DeleteFunc(slices.Clone(usable), func(m adapter.Model) bool { return !slices.Contains(m.Fit, adapter.FitSmall) })
		if len(smalls) > 0 {
			return smalls[0].ID
		}
	case pickFitStrong:
		if def >= 0 && slices.Contains(usable[def].Fit, fit) {
			return usable[def].ID
		}
		if m, ok := dearest(suits); ok {
			return m.ID
		}
	}
	// pickFitLean, and what the others fall back to.
	if m, ok := cheapest(suits); ok {
		return m.ID
	}
	if p.pick == pickFitLean {
		// No prices: a model also made for a bigger part is the dearer one.
		for _, m := range suits {
			if topLevel(m.Fit) <= level(fit) {
				return m.ID
			}
		}
	}
	// Lists name their strongest models first.
	if len(suits) > 0 {
		return suits[0].ID
	}
	if def >= 0 {
		return usable[def].ID
	}
	if needsModel(backend) {
		return usable[0].ID
	}
	return ""
}

func price(m adapter.Model) float64 { return m.PriceIn + m.PriceOut }

// level is how much a part asks of a model: small work, building or
// investigating, or planning and reviewing.
func level(fit string) int {
	switch fit {
	case adapter.FitSmall:
		return 0
	case adapter.FitSupervisor, adapter.FitReviewer:
		return 2
	}
	return 1
}

// topLevel is the biggest part a model is made for.
func topLevel(fits []string) int {
	top := -1
	for _, f := range fits {
		top = max(top, level(f))
	}
	return top
}

// cheapest is the lowest-priced of the models with a price.
func cheapest(ms []adapter.Model) (adapter.Model, bool) {
	var best adapter.Model
	ok := false
	for _, m := range ms {
		if price(m) > 0 && (!ok || price(m) < price(best)) {
			best, ok = m, true
		}
	}
	return best, ok
}

// dearest is the highest-priced of the models with a price.
func dearest(ms []adapter.Model) (adapter.Model, bool) {
	var best adapter.Model
	ok := false
	for _, m := range ms {
		if price(m) > 0 && (!ok || price(m) > price(best)) {
			best, ok = m, true
		}
	}
	return best, ok
}

// needsModel reports whether a backend's agents must name a model.
func needsModel(backend string) bool {
	return backend == config.BackendGrok || backend == config.BackendOllama
}

// Defaults is the model the preset gives each kind of agent on each backend
// it allows, for an editor to fill its choices in: backend → kind → model.
func (p Preset) Defaults(cat Catalog) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, b := range Backends {
		if !p.Allows(b) {
			continue
		}
		out[b] = map[string]string{}
		for _, k := range Kinds {
			if Offers(b, k.ID) {
				out[b][k.ID] = p.Model(b, k.ID, cat)
			}
		}
	}
	return out
}

// Agent is one agent of a team to build.
type Agent struct {
	// Name is the agent's name in the team file; Build names those without
	// one after their kind.
	Name    string `json:"name,omitempty"`
	Kind    string `json:"kind"`
	Backend string `json:"backend,omitempty"`
	Model   string `json:"model,omitempty"`
}

// Spec is a team to build: a preset and its agents.
type Spec struct {
	Preset string  `json:"preset"`
	Agents []Agent `json:"agents,omitempty"`
	// Exact takes the agents' models as they are: an empty one is the AI's
	// own default rather than the preset's choice. The builder page sends
	// every model it shows, so it builds exactly what it shows.
	Exact bool `json:"exact,omitempty"`
}

// Fill completes a spec from its preset: with no agents, the preset's own;
// an agent without a backend gets the preset's, and one without a model the
// preset's model for it.
func Fill(s Spec, cat Catalog) (Spec, error) {
	p, ok := Find(s.Preset)
	if !ok {
		return s, fmt.Errorf("unknown preset %q (%s)", s.Preset, strings.Join(IDs(), ", "))
	}
	out := Spec{Preset: s.Preset, Agents: slices.Clone(s.Agents), Exact: s.Exact}
	if len(out.Agents) == 0 {
		for _, k := range Kinds {
			for range p.Counts[k.ID] {
				out.Agents = append(out.Agents, Agent{Kind: k.ID})
			}
		}
	}
	for i := range out.Agents {
		a := &out.Agents[i]
		if a.Backend == "" {
			a.Backend = p.Backend
			if !Offers(a.Backend, a.Kind) {
				a.Backend = config.BackendClaude
			}
		}
		if a.Model == "" && !s.Exact {
			a.Model = p.Model(a.Backend, a.Kind, cat)
		}
	}
	return out, nil
}

// named is an agent with its name settled.
type named struct {
	Agent
	name string
}

func count(agents []named, kind string) int {
	n := 0
	for _, a := range agents {
		if a.Kind == kind {
			n++
		}
	}
	return n
}

// ErrNeedsModel is in the problem Build reports for an agent on a backend
// that needs a model, when none is chosen or listed.
const ErrNeedsModel = "needs a model for each agent"

var agentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// baseName is what an agent of a kind is called: helper for a small worker.
func baseName(kind string) string {
	if kind == KindSmall {
		return "helper"
	}
	return kind
}

// check settles the agents' order and names, and says what is wrong with
// the spec, all at once.
func check(p Preset, agents []Agent) ([]named, error) {
	var problems, unlisted []string
	counts := map[string]int{}
	for i, a := range agents {
		k, ok := kindOf(a.Kind)
		if !ok {
			problems = append(problems, fmt.Sprintf("agent %d: unknown kind %q", i+1, a.Kind))
			continue
		}
		counts[k.ID]++
		switch {
		case !slices.Contains(Backends, a.Backend):
			problems = append(problems, fmt.Sprintf("agent %d: unknown AI %q (%s)", i+1, a.Backend, strings.Join(Backends, ", ")))
		case !Offers(a.Backend, a.Kind):
			problems = append(problems, fmt.Sprintf("agent %d: %s only reviews code, so it can only be a reviewer", i+1, a.Backend))
		case !p.Allows(a.Backend):
			problems = append(problems, fmt.Sprintf("agent %d: the %s preset uses only %s", i+1, p.Title, strings.Join(p.Backends, ", ")))
		case a.Model == "" && needsModel(a.Backend) && !slices.Contains(unlisted, a.Backend):
			unlisted = append(unlisted, a.Backend)
		}
		if a.Name != "" && !agentName.MatchString(a.Name) {
			problems = append(problems, fmt.Sprintf("agent %d: %q is not a valid name (letters, digits, . _ -)", i+1, a.Name))
		}
	}
	for _, b := range unlisted {
		problems = append(problems, fmt.Sprintf("%s %s: no %s model is listed on this machine", b, ErrNeedsModel, b))
	}
	for _, k := range Kinds {
		if n := counts[k.ID]; n < k.Min || n > k.Max {
			problems = append(problems, fmt.Sprintf("%d %s agents: a team has %d to %d", n, k.ID, k.Min, k.Max))
		}
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	// In kind order; an unnamed agent gets its kind's name, numbered when the
	// team has more than one of the kind or the name is taken.
	used := map[string]bool{}
	for _, a := range agents {
		if a.Name == "" {
			continue
		}
		if used[a.Name] {
			return nil, fmt.Errorf("two agents are named %s", a.Name)
		}
		used[a.Name] = true
	}
	var out []named
	for _, k := range Kinds {
		n := 0
		for _, a := range agents {
			if a.Kind != k.ID {
				continue
			}
			name := a.Name
			if name == "" {
				for {
					n++
					name = baseName(k.ID)
					if counts[k.ID] > 1 || n > 1 {
						name = fmt.Sprintf("%s-%d", name, n)
					}
					if !used[name] {
						break
					}
				}
				used[name] = true
			}
			out = append(out, named{a, name})
		}
	}
	return out, nil
}

// Build writes the team file for a spec, with comments, and checks that
// crew accepts it. Fill the spec first.
func Build(s Spec) ([]byte, error) {
	p, ok := Find(s.Preset)
	if !ok {
		return nil, fmt.Errorf("unknown preset %q (%s)", s.Preset, strings.Join(IDs(), ", "))
	}
	agents, err := check(p, s.Agents)
	if err != nil {
		return nil, err
	}
	b := &writer{}
	b.line("# crew team configuration (schema v1), made with the team builder.")
	b.comment("Preset: " + p.Title + ". " + p.About)
	b.comment("Change any of it here or on the team settings page; check it with crew doctor.")
	b.line("schema_version: 1")
	if p.ID == "local-only" {
		b.kv(0, "data_policy", "local_only", "nothing leaves this machine")
	}
	b.blank()
	b.line("agents:")
	for _, a := range agents {
		role, size := a.Kind, ""
		if a.Kind == KindWorker {
			size = "large"
		}
		if a.Kind == KindSmall {
			role, size = KindWorker, "small"
		}
		b.line("  " + a.name + ":" + pad(len(a.name)+3, roleNote(a.Kind)))
		b.kv(2, "role", role, "")
		b.kv(2, "backend", a.Backend, "")
		if a.Model != "" {
			b.kv(2, "model", scalar(a.Model), "")
		}
		if e := p.Effort(a.Backend); e != "" {
			b.kv(2, "effort", e, "")
		}
		if size != "" {
			b.kv(2, "size", size, "")
		}
	}
	b.blank()
	p.body(b, agents)
	out := []byte(b.String())
	if _, err := config.Parse(out, "team.yaml"); err != nil {
		var ce *config.Error
		if errors.As(err, &ce) {
			return out, fmt.Errorf("the team would not be valid: %s", strings.Join(ce.Problems, "; "))
		}
		return out, err
	}
	return out, nil
}

func roleNote(kind string) string {
	switch kind {
	case KindSupervisor:
		return "plans each request, splits it between workers, checks the result"
	case KindWorker:
		return "builds the core of the work"
	case KindSmall:
		return "takes contained parts: tests, docs, small fixes"
	case KindReviewer:
		return "reviews each part before it is merged"
	case KindResearcher:
		return "investigates when asked; never edits"
	}
	return ""
}

// writer builds a team file line by line, lining comments up.
type writer struct{ strings.Builder }

const commentCol = 30

func pad(used int, comment string) string {
	if comment == "" {
		return ""
	}
	return strings.Repeat(" ", max(1, commentCol-used)) + "# " + comment
}

func (w *writer) line(s string) { w.WriteString(s + "\n") }
func (w *writer) blank()        { w.WriteString("\n") }

// comment writes text as comment lines of at most 80 characters.
func (w *writer) comment(text string) {
	line := "#"
	for _, word := range strings.Fields(text) {
		if len(line)+1+len(word) > 80 && line != "#" {
			w.line(line)
			line = "#"
		}
		line += " " + word
	}
	w.line(line)
}

func (w *writer) kv(indent int, key, value, comment string) {
	s := strings.Repeat("  ", indent) + key + ": " + value
	w.line(s + pad(len(s), comment))
}

func (w *writer) workflow(supervisorCheck bool, quorum string) {
	w.line("workflow:")
	w.kv(1, "approve_plan", "true", "you approve (and may edit) each plan")
	if supervisorCheck {
		w.kv(1, "supervisor_check", "true", "the supervisor checks the combined result before the run ends")
	} else {
		w.kv(1, "supervisor_check", "false", "true: the supervisor checks the combined result (more tokens)")
	}
	if quorum != "" {
		w.kv(1, "review_quorum", quorum, "every reviewer must approve")
	}
	w.kv(1, "draft_pull_request", "false", "set true to push the branch and open a draft PR")
	w.kv(1, "approve_publication", "true", "")
	w.line("  # checks: [\"go test ./...\"]  # run by the coordinator on every candidate")
	w.blank()
}

func (w *writer) execution() {
	w.line("execution:")
	w.kv(1, "mode", "local", "container (recommended) or local")
	w.blank()
}

func (w *writer) limits(turns, revisions, minutes, followups int) {
	w.line("limits:")
	w.kv(1, "max_total_turns", fmt.Sprint(turns), "")
	w.kv(1, "max_review_revisions", fmt.Sprint(revisions), "")
	w.kv(1, "max_run_minutes", fmt.Sprint(minutes), "")
	w.kv(1, "question_timeout_minutes", "30", "")
	if followups > 0 {
		w.kv(1, "max_followup_rounds", fmt.Sprint(followups), "how often the supervisor's check can send work back")
	}
}

var plainScalar = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._/-]*$`)

// scalar writes a value YAML reads back as the same string: plain when it
// can be, else double-quoted.
func scalar(s string) string {
	switch strings.ToLower(s) {
	case "true", "false", "yes", "no", "on", "off", "null", "y", "n":
		return fmt.Sprintf("%q", s)
	}
	if plainScalar.MatchString(s) {
		return s
	}
	return fmt.Sprintf("%q", s)
}
