// Package tools defines the agent tool catalog shared by the MCP interface
// and the managed agent loop, plus permission profiles and argument
// validation.
package tools

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Capability is a coarse permission granted by a profile.
type Capability string

const (
	CapMessage Capability = "message"
	CapRead    Capability = "read"
	CapPlan    Capability = "plan"
	CapWrite   Capability = "write"
	CapExec    Capability = "exec"
	CapSubmit  Capability = "submit"
	CapCheck   Capability = "check"
	CapReview  Capability = "review"
	// CapResearch answers research requests (submit_findings).
	CapResearch Capability = "research"
)

// Profiles map permission profiles to concrete capabilities.
var Profiles = map[string][]Capability{
	"plan":    {CapMessage, CapRead, CapPlan},
	"develop": {CapMessage, CapRead, CapWrite, CapExec, CapSubmit, CapCheck},
	"review":  {CapMessage, CapRead, CapCheck, CapReview},
	// research reads and reports; it never writes or runs commands.
	"research": {CapMessage, CapRead, CapResearch},
}

// Allowed reports whether a profile grants a capability.
func Allowed(profile string, c Capability) bool {
	for _, x := range Profiles[profile] {
		if x == c {
			return true
		}
	}
	return false
}

// Def describes one tool.
type Def struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"inputSchema"`
	Cap         Capability      `json:"-"`
	Mutating    bool            `json:"-"`
	// ManagedOnly tools are workspace tools that CLI backends replace with
	// their own native file tools.
	ManagedOnly bool `json:"-"`
}

// Result is what a tool returns to the model.
type Result struct {
	Text    string `json:"text"`
	IsError bool   `json:"is_error,omitempty"`
	// Images follow the text; only backends whose models see images in
	// tool results get any (see coord.Caller.Images).
	Images []Image `json:"images,omitempty"`
}

// Image is an image a tool returned, base64-encoded.
type Image struct {
	MIMEType string `json:"mime_type"`
	Data     string `json:"data"`
}

func Errorf(format string, args ...any) Result {
	return Result{Text: fmt.Sprintf(format, args...), IsError: true}
}

func OK(format string, args ...any) Result {
	return Result{Text: fmt.Sprintf(format, args...)}
}

func s(v string) json.RawMessage { return json.RawMessage(v) }

// Catalog is every tool known to the runner.
// partSchema is one part of a plan or follow-up: what it builds, and the
// size of worker (or the worker) that should build it.
const partSchema = `{"type":"object","properties":{"title":{"type":"string","maxLength":200},"description":{"type":"string","maxLength":8000,"description":"What this part builds, its files, and how it fits the others"},"size":{"type":"string","enum":["small","large"],"description":"small: contained work (tests, documentation, a small fix); large: core development. A small worker that gets stuck hands the part to a large worker."},"worker":{"type":"string","description":"Optional: the worker that should build this part, when one fits it better"}},"required":["title","description"],"additionalProperties":false}`

var Catalog = []Def{
	// --- communication (coordinator handlers) ---
	{Name: "send_message", Cap: CapMessage, Description: "Send an update to a teammate or the human. Delivery is queued; you keep working. Ownership of the task does not change.",
		Schema: s(`{"type":"object","properties":{"to":{"type":"string","description":"Agent name or 'human'"},"task_id":{"type":"string","description":"Task the message belongs to (defaults to your current task)"},"text":{"type":"string","maxLength":32768}},"required":["to","text"],"additionalProperties":false}`)},
	{Name: "ask", Cap: CapMessage, Description: "Ask a teammate or the human a specific question. Returns a question_id at once. If you cannot make progress without the answer, end your turn: you will be resumed with the reply.",
		Schema: s(`{"type":"object","properties":{"to":{"type":"string","description":"Agent name or 'human'"},"task_id":{"type":"string"},"question":{"type":"string","maxLength":16384}},"required":["to","question"],"additionalProperties":false}`)},
	{Name: "reply", Cap: CapMessage, Description: "Answer an open question addressed to you, by its question_id.",
		Schema: s(`{"type":"object","properties":{"question_id":{"type":"string"},"text":{"type":"string","maxLength":32768}},"required":["question_id","text"],"additionalProperties":false}`)},
	{Name: "escalate", Cap: CapMessage, Description: "Return a question the operator delegated to you back to the human, with the reason you cannot decide it. Use it for choices that need credentials, spending, legal or irreversible decisions, or information you do not have. Works once per question.",
		Schema: s(`{"type":"object","properties":{"question_id":{"type":"string"},"reason":{"type":"string","maxLength":8192}},"required":["question_id","reason"],"additionalProperties":false}`)},
	{Name: "handoff", Cap: CapMessage, Description: "Transfer ownership of a task you own to another agent whose permissions allow the work. The coordinator validates and records the new assignment atomically.",
		Schema: s(`{"type":"object","properties":{"to":{"type":"string"},"task_id":{"type":"string"},"summary":{"type":"string","maxLength":16384},"artifacts":{"type":"array","items":{"type":"string"}}},"required":["to","task_id","summary"],"additionalProperties":false}`)},
	{Name: "get_inbox", Cap: CapMessage, Description: "Retrieve messages addressed to you after a cursor, in stable order. Pass the next_cursor from the previous call.",
		Schema: s(`{"type":"object","properties":{"cursor":{"type":"integer","minimum":0}},"additionalProperties":false}`)},
	{Name: "get_task", Cap: CapMessage, Description: "Return the current task, approved plan, acceptance criteria, review findings, and workspace revision.",
		Schema: s(`{"type":"object","properties":{"task_id":{"type":"string"}},"additionalProperties":false}`)},
	{Name: "read_document", Cap: CapMessage, Description: "Read a document attached to the run, a task or a message: a spec or note the human operator referenced with @path, or the researcher's findings (research/...). Without a name, lists the documents.",
		Schema: s(`{"type":"object","properties":{"name":{"type":"string","description":"Document name as listed, e.g. docs/spec.md"},"offset":{"type":"integer","minimum":1,"description":"1-based first line"},"limit":{"type":"integer","minimum":1,"maximum":4000}},"additionalProperties":false}`)},
	{Name: "request_research", Cap: CapMessage, Description: "Ask the team's researcher to investigate something you need to know: how the code or a dependency works, what documentation or the web says, what an error means. Returns a question_id at once. If you need the findings to continue, end your turn: you will be resumed with them. The findings are saved as a document the whole team can read.",
		Schema: s(`{"type":"object","properties":{"topic":{"type":"string","maxLength":200,"description":"A short title for the research"},"question":{"type":"string","maxLength":16384,"description":"What to find out, why it matters, and what you already know"},"task_id":{"type":"string","description":"Task the research is for (defaults to your current task)"}},"required":["topic","question"],"additionalProperties":false}`)},
	{Name: "report_blocked", Cap: CapMessage, Description: "Declare that your task cannot proceed (missing capability, dependency, or decision). The human is notified.",
		Schema: s(`{"type":"object","properties":{"task_id":{"type":"string"},"reason":{"type":"string","maxLength":8192}},"required":["reason"],"additionalProperties":false}`)},

	// --- workflow ---
	{Name: "submit_plan", Cap: CapPlan, Mutating: true, Description: "Submit the implementation plan and acceptance criteria for approval. Call once when planning is complete. With several workers, split the work into parts: each part is built by one worker at the same time, reviewed and merged on its own.",
		Schema: s(`{"type":"object","properties":{"request":{"type":"string","maxLength":4000,"description":"In a session: what the human asked for, in a sentence or two. It starts a new request."},"summary":{"type":"string","maxLength":2000},"plan":{"type":"string","description":"Markdown plan: approach, files to change, risks","maxLength":65536},"acceptance_criteria":{"type":"array","items":{"type":"string"},"minItems":1},"parts":{"type":"array","maxItems":12,"description":"Only when the team has several workers: independent parts of the plan, one worker each, built in parallel. Give parts that touch different files, so they merge cleanly. Omit for work one worker should do.","items":` + partSchema + `}},"required":["summary","plan","acceptance_criteria"],"additionalProperties":false}`)},
	{Name: "open_pull_request", Cap: CapPlan, Mutating: true, Description: "In a session, when the human asks for it: push the session's reviewed work and open its draft pull request, or update the one already open. The human approves it first when the team says so.",
		Schema: s(`{"type":"object","properties":{},"additionalProperties":false}`)},
	{Name: "accept_work", Cap: CapPlan, Mutating: true, Description: "Accept the combined result of your plan's parts after checking it. Only valid during a check task. The run then finishes or publishes as configured.",
		Schema: s(`{"type":"object","properties":{"summary":{"type":"string","maxLength":4000,"description":"What you checked and why the work is complete"}},"required":["summary"],"additionalProperties":false}`)},
	{Name: "request_followup", Cap: CapPlan, Mutating: true, Description: "Send the work your check found missing back to the workers: one part per piece of work, built, reviewed and merged like the plan's parts, then checked again. Only valid during a check task, and only while follow-up rounds are left.",
		Schema: s(`{"type":"object","properties":{"summary":{"type":"string","maxLength":4000,"description":"What the check found missing or broken"},"parts":{"type":"array","minItems":1,"maxItems":12,"items":` + partSchema + `}},"required":["summary","parts"],"additionalProperties":false}`)},
	{Name: "submit_answer", Cap: CapPlan, Mutating: true, Description: "Answer the request yourself instead of planning, when it is a question (information, an explanation, analysis, a review or advice) that needs no repository changes. A reviewer checks the answer once; their findings are added to it as notes. Call once, instead of submit_plan.",
		Schema: s(`{"type":"object","properties":{"summary":{"type":"string","maxLength":2000,"description":"One-paragraph summary of the answer"},"answer":{"type":"string","maxLength":131072,"description":"The complete answer in Markdown"}},"required":["summary","answer"],"additionalProperties":false}`)},
	{Name: "submit_findings", Cap: CapResearch, Mutating: true, Description: "Answer a research request (an open question addressed to you) with your findings. They are saved as a document the whole team can read (research/<n>-<topic>.md), and the asker is resumed with them.",
		Schema: s(`{"type":"object","properties":{"question_id":{"type":"string"},"summary":{"type":"string","maxLength":2000,"description":"The answer in a few sentences"},"findings":{"type":"string","maxLength":131072,"description":"The full findings in Markdown: what you found and where (file paths, URLs), what you could not confirm, and how sure you are"}},"required":["question_id","summary","findings"],"additionalProperties":false}`)},
	{Name: "submit_for_review", Cap: CapSubmit, Mutating: true, Description: "Record the current workspace changes as a candidate commit and request review. Call when the implementation meets the acceptance criteria and your checks pass.",
		Schema: s(`{"type":"object","properties":{"summary":{"type":"string","maxLength":8192,"description":"What changed and how it satisfies each criterion"}},"required":["summary"],"additionalProperties":false}`)},
	{Name: "submit_report", Cap: CapSubmit, Mutating: true, Description: "Deliver a written report (an answer, analysis, review or advice) as the result of the task when the approved plan needs no repository changes. The workspace must have no changes. The report is reviewed like a candidate revision.",
		Schema: s(`{"type":"object","properties":{"summary":{"type":"string","maxLength":2000,"description":"One-paragraph summary of the report"},"report":{"type":"string","maxLength":131072,"description":"The complete report in Markdown"}},"required":["summary","report"],"additionalProperties":false}`)},
	{Name: "run_check", Cap: CapCheck, Mutating: true, Description: "Run a check command (tests, build, lint) against the current candidate revision in disposable execution storage. The result is recorded and bound to that exact revision.",
		Schema: s(`{"type":"object","properties":{"command":{"type":"string","maxLength":4096},"timeout_seconds":{"type":"integer","minimum":1,"maximum":3600}},"required":["command"],"additionalProperties":false}`)},
	{Name: "submit_review", Cap: CapReview, Mutating: true, Description: "Record your review verdict for the candidate revision. 'approve' requires at least one passing check recorded on that revision.",
		Schema: s(`{"type":"object","properties":{"verdict":{"type":"string","enum":["approve","changes_requested"]},"summary":{"type":"string","maxLength":8192},"findings":{"type":"array","items":{"type":"object","properties":{"severity":{"type":"string","enum":["blocker","major","minor","nit"]},"file":{"type":"string"},"line":{"type":"integer"},"text":{"type":"string"}},"required":["severity","text"]}}},"required":["verdict","summary"],"additionalProperties":false}`)},

	// --- execution ---
	{Name: "run_command", Cap: CapExec, Mutating: true, Description: "Run a bounded shell command in your workspace through the execution manager (container when configured). Output is truncated to the configured limit.",
		Schema: s(`{"type":"object","properties":{"command":{"type":"string","maxLength":4096},"timeout_seconds":{"type":"integer","minimum":1,"maximum":3600}},"required":["command"],"additionalProperties":false}`)},

	// --- workspace (managed loop only) ---
	{Name: "read_file", Cap: CapRead, ManagedOnly: true, Description: "Read a text file in the workspace. Paths are relative to the workspace root.",
		Schema: s(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer","minimum":1,"description":"1-based first line"},"limit":{"type":"integer","minimum":1,"maximum":4000}},"required":["path"],"additionalProperties":false}`)},
	{Name: "list_files", Cap: CapRead, ManagedOnly: true, Description: "List files under a directory (recursive, git-aware, bounded).",
		Schema: s(`{"type":"object","properties":{"path":{"type":"string","description":"Directory relative to the workspace root; default '.'"},"max":{"type":"integer","minimum":1,"maximum":2000}},"additionalProperties":false}`)},
	{Name: "search_files", Cap: CapRead, ManagedOnly: true, Description: "Search file contents with a regular expression (git grep).",
		Schema: s(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string"},"max":{"type":"integer","minimum":1,"maximum":500}},"required":["pattern"],"additionalProperties":false}`)},
	{Name: "write_file", Cap: CapWrite, Mutating: true, ManagedOnly: true, Description: "Create or overwrite a file with the given content.",
		Schema: s(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string","maxLength":1048576}},"required":["path","content"],"additionalProperties":false}`)},
	{Name: "edit_file", Cap: CapWrite, Mutating: true, ManagedOnly: true, Description: "Replace an exact, unique occurrence of old_string with new_string in a file.",
		Schema: s(`{"type":"object","properties":{"path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"}},"required":["path","old_string","new_string"],"additionalProperties":false}`)},
	{Name: "apply_patch", Cap: CapWrite, Mutating: true, ManagedOnly: true, Description: "Apply a unified diff (git apply) to the workspace.",
		Schema: s(`{"type":"object","properties":{"patch":{"type":"string","maxLength":1048576}},"required":["patch"],"additionalProperties":false}`)},
	{Name: "git_status", Cap: CapRead, ManagedOnly: true, Description: "Show uncommitted changes in the workspace (git status --short).",
		Schema: s(`{"type":"object","properties":{},"additionalProperties":false}`)},
	{Name: "git_diff", Cap: CapRead, ManagedOnly: true, Description: "Show the workspace diff against the run's base commit (or a given ref).",
		Schema: s(`{"type":"object","properties":{"ref":{"type":"string"},"path":{"type":"string"}},"additionalProperties":false}`)},
}

// PermissionPromptTool is exposed only to Claude Code via
// --permission-prompt-tool so its native permission requests reach policy.
var PermissionPromptTool = Def{
	Name:        "permission_prompt",
	Description: "Internal: decides Claude Code permission requests according to crew policy.",
	Schema:      s(`{"type":"object","properties":{"tool_name":{"type":"string"},"input":{"type":"object"},"tool_use_id":{"type":"string"}},"required":["tool_name"]}`),
	Cap:         CapMessage,
}

var byName = func() map[string]Def {
	m := map[string]Def{}
	for _, d := range Catalog {
		m[d.Name] = d
	}
	m[PermissionPromptTool.Name] = PermissionPromptTool
	return m
}()

// Lookup returns a tool definition by name.
func Lookup(name string) (Def, bool) {
	d, ok := byName[name]
	return d, ok
}

// For returns the tools a profile may use. managed selects the managed-loop
// catalog (with workspace tools); otherwise ManagedOnly tools are omitted.
func For(profile string, managed bool) []Def {
	var out []Def
	for _, d := range Catalog {
		if d.ManagedOnly && !managed {
			continue
		}
		if Allowed(profile, d.Cap) {
			out = append(out, d)
		}
	}
	return out
}

// Validate checks arguments against a tool's JSON schema subset: object
// type, required properties, additionalProperties false, primitive types,
// enums, string maxLength, integer bounds and array item types.
func Validate(def Def, raw json.RawMessage) (map[string]any, error) {
	var schema map[string]any
	if err := json.Unmarshal(def.Schema, &schema); err != nil {
		return nil, fmt.Errorf("invalid schema for %s: %w", def.Name, err)
	}
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "" || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	var args map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&args); err != nil {
		return nil, fmt.Errorf("arguments must be a JSON object: %v", err)
	}
	if args == nil {
		args = map[string]any{}
	}
	if err := validateValue("", schema, args); err != nil {
		return nil, err
	}
	return args, nil
}

func validateValue(path string, schema map[string]any, v any) error {
	name := path
	if name == "" {
		name = "arguments"
	}
	typ, _ := schema["type"].(string)
	switch typ {
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", name)
		}
		props, _ := schema["properties"].(map[string]any)
		if req, ok := schema["required"].([]any); ok {
			for _, r := range req {
				key := r.(string)
				if _, present := obj[key]; !present {
					return fmt.Errorf("missing required field %q", join(path, key))
				}
			}
		}
		if ap, ok := schema["additionalProperties"].(bool); ok && !ap {
			for k := range obj {
				if _, known := props[k]; !known {
					return fmt.Errorf("unknown field %q", join(path, k))
				}
			}
		}
		for k, sub := range props {
			if val, present := obj[k]; present && val != nil {
				if err := validateValue(join(path, k), sub.(map[string]any), val); err != nil {
					return err
				}
			}
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s must be a string", name)
		}
		if ml, ok := schema["maxLength"].(float64); ok && len(str) > int(ml) {
			return fmt.Errorf("%s exceeds %d characters", name, int(ml))
		}
		if enum, ok := schema["enum"].([]any); ok {
			found := false
			for _, e := range enum {
				if e == str {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("%s must be one of %v", name, enum)
			}
		}
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			return fmt.Errorf("%s must be an integer", name)
		}
		i, err := n.Int64()
		if err != nil {
			return fmt.Errorf("%s must be an integer", name)
		}
		if min, ok := schema["minimum"].(float64); ok && float64(i) < min {
			return fmt.Errorf("%s must be >= %v", name, min)
		}
		if max, ok := schema["maximum"].(float64); ok && float64(i) > max {
			return fmt.Errorf("%s must be <= %v", name, max)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s must be a boolean", name)
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s must be an array", name)
		}
		if mi, ok := schema["minItems"].(float64); ok && len(arr) < int(mi) {
			return fmt.Errorf("%s needs at least %d item(s)", name, int(mi))
		}
		if items, ok := schema["items"].(map[string]any); ok {
			for i, it := range arr {
				if err := validateValue(fmt.Sprintf("%s[%d]", name, i), items, it); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func join(a, b string) string {
	if a == "" {
		return b
	}
	return a + "." + b
}

// Str reads a string argument.
func Str(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return v
}

// Int reads an integer argument with a default.
func Int(args map[string]any, key string, def int) int {
	if n, ok := args[key].(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return def
}

// Strs reads a string array argument.
func Strs(args map[string]any, key string) []string {
	arr, _ := args[key].([]any)
	var out []string
	for _, a := range arr {
		if s, ok := a.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
