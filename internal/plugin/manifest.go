// Package plugin loads crew add-ons. A plugin is a folder with a
// crew-plugin.yaml manifest that offers teams MCP servers (with the tool
// policy they run under), Agent Skill files for some kinds of agent, the
// settings those need, and a command that checks the add-on's health.
//
// Plugins are installed on a computer (crew's global.yaml lists their
// folders) and enabled per team (the team file's plugins section). Neither
// step lets a plugin grant itself anything: its servers join a team only
// when the team file enables it, under the policy its manifest shows, which
// the team file may only tighten.
package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"crew/internal/config"
)

// ManifestFile is the name of the manifest at the top of a plugin folder.
const ManifestFile = "crew-plugin.yaml"

// SchemaVersion is the only manifest format this crew reads.
const SchemaVersion = 1

// Setting types.
const (
	TypePath    = "path"    // a file or folder; relative paths are resolved
	TypeCommand = "command" // a program, by name on PATH or by path
	TypeString  = "string"  // any other text
	// TypeSecret names the environment variable that holds a secret. The
	// secret itself never goes in a team file or a log.
	TypeSecret = "secret"
)

// SettingTypes lists the setting types, in display order.
var SettingTypes = []string{TypePath, TypeCommand, TypeString, TypeSecret}

// Manifest is a plugin's crew-plugin.yaml.
type Manifest struct {
	SchemaVersion int    `yaml:"schema_version" json:"schema_version"`
	ID            string `yaml:"id" json:"id"`
	Name          string `yaml:"name" json:"name"`
	Version       string `yaml:"version" json:"version"`
	Description   string `yaml:"description,omitempty" json:"description,omitempty"`
	// Docs is a file in the plugin folder that explains it.
	Docs       string                       `yaml:"docs,omitempty" json:"docs,omitempty"`
	Settings   map[string]*Setting          `yaml:"settings,omitempty" json:"settings,omitempty"`
	Doctor     *Command                     `yaml:"doctor,omitempty" json:"doctor,omitempty"`
	Skills     []*SkillFile                 `yaml:"skills,omitempty" json:"skills,omitempty"`
	MCPServers map[string]*config.MCPServer `yaml:"mcp_servers,omitempty" json:"mcp_servers,omitempty"`

	// Dir is the folder that holds the manifest, absolute.
	Dir string `yaml:"-" json:"dir"`
	// SettingOrder lists the settings in the order the manifest gives them.
	SettingOrder []string `yaml:"-" json:"setting_order"`
}

// Setting is one value a team gives the plugin.
type Setting struct {
	Label string `yaml:"label" json:"label"`
	Type  string `yaml:"type" json:"type"`
	// Default may use ${plugin_dir} and ${ENV_VAR}. A secret's default is
	// the name of an environment variable.
	Default     string `yaml:"default,omitempty" json:"default,omitempty"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// Command is a program the plugin runs: its health check.
type Command struct {
	Command string            `yaml:"command" json:"command"`
	Args    []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	// TimeoutSeconds bounds the run (default 60).
	TimeoutSeconds int `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`
}

// SkillFile is an Agent Skill the plugin gives some kinds of agent.
type SkillFile struct {
	// Path is relative to the plugin folder.
	Path string `yaml:"path" json:"path"`
	// Agents are roles (supervisor, researcher, worker, reviewer); empty
	// gives the skill to every agent.
	Agents []string `yaml:"agents,omitempty" json:"agents,omitempty"`
}

// DefaultDoctorTimeout bounds a doctor command that sets no timeout.
const DefaultDoctorTimeout = 60

// MaxSkillBytes bounds one skill file.
const MaxSkillBytes = 512 << 10

// Error lists every problem with a manifest, so they can be fixed at once.
type Error struct {
	Path     string
	Problems []string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s is not a valid crew plugin manifest:\n  - %s", e.Path, strings.Join(e.Problems, "\n  - "))
}

// Load reads and checks the manifest in a plugin folder.
func Load(dir string) (*Manifest, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	abs = filepath.Clean(abs)
	st, err := os.Stat(abs)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("%s does not exist", abs)
	case err != nil:
		return nil, err
	case !st.IsDir():
		return nil, fmt.Errorf("%s is a file; give the plugin's folder, the one that holds %s", abs, ManifestFile)
	}
	path := filepath.Join(abs, ManifestFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s has no %s; a plugin folder holds its manifest at the top", abs, ManifestFile)
	}
	if err != nil {
		return nil, err
	}
	return Parse(data, abs)
}

// Parse decodes and checks a manifest; dir is the folder that holds it.
// Unknown fields are refused.
func Parse(data []byte, dir string) (*Manifest, error) {
	path := filepath.Join(dir, ManifestFile)
	m := &Manifest{Dir: dir}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(m); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &Error{Path: path, Problems: []string{"the file is empty"}}
		}
		return nil, &Error{Path: path, Problems: []string{cleanYAMLError(err)}}
	}
	m.Dir = dir
	m.SettingOrder = settingOrder(data, m.Settings)
	if p := m.check(); len(p) > 0 {
		return m, &Error{Path: path, Problems: p}
	}
	return m, nil
}

func cleanYAMLError(err error) string {
	s := strings.TrimPrefix(err.Error(), "yaml: ")
	s = strings.ReplaceAll(s, "unmarshal errors:\n  ", "")
	s = strings.ReplaceAll(s, "in type plugin.", "in ")
	s = strings.ReplaceAll(s, "in type config.", "in ")
	return s
}

// settingOrder recovers the order of the settings in the file.
func settingOrder(data []byte, settings map[string]*Setting) []string {
	var out []string
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) == nil && len(doc.Content) > 0 {
		root := doc.Content[0]
		for i := 0; i+1 < len(root.Content); i += 2 {
			if root.Content[i].Value == "settings" {
				s := root.Content[i+1]
				for j := 0; j+1 < len(s.Content); j += 2 {
					out = append(out, s.Content[j].Value)
				}
			}
		}
	}
	if len(out) != len(settings) {
		out = out[:0]
		for k := range settings {
			out = append(out, k)
		}
		sort.Strings(out)
	}
	return out
}

var (
	version     = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	placeholder = regexp.MustCompile(`\$\{([^{}]*)\}`)
	// secretEnv is what a secret setting holds: an environment variable
	// name in capitals, which a pasted secret seldom is.
	secretEnv = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
)

// check lists every problem with the manifest.
func (m *Manifest) check() []string {
	var p []string
	add := func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) }
	if m.SchemaVersion != SchemaVersion {
		add("schema_version must be %d (got %d); this crew reads version %d manifests", SchemaVersion, m.SchemaVersion, SchemaVersion)
	}
	switch {
	case m.ID == "":
		add("id: required, such as my-tool (lowercase letters, digits and hyphens)")
	case !config.ValidPluginID(m.ID):
		add("id: %q is not a plugin id: 1-32 lowercase letters, digits or hyphens, starting with a letter, and not \"crew\"", m.ID)
	}
	if strings.TrimSpace(m.Name) == "" {
		add("name: required (the name people see)")
	}
	switch {
	case m.Version == "":
		add("version: required, such as 1.0.0")
	case !version.MatchString(m.Version):
		add("version: %q is not a version such as 1.2.0", m.Version)
	}
	if m.Docs != "" {
		if _, err := m.file("docs", m.Docs); err != nil {
			add("%v", err)
		}
	}
	for _, k := range m.SettingOrder {
		s := m.Settings[k]
		where := "settings." + k
		if !config.ValidSettingName(k) {
			add("%s: setting names are lowercase letters, digits and _, starting with a letter (at most 32)", where)
		}
		if s == nil {
			add("%s: empty setting; give at least its label and type", where)
			continue
		}
		if strings.TrimSpace(s.Label) == "" {
			add("%s.label: required (what the setting is called on the Plugins page)", where)
		}
		switch s.Type {
		case TypePath, TypeCommand, TypeString:
			p = append(p, m.checkRefs(where+".default", s.Default, false)...)
		case TypeSecret:
			if s.Default != "" && !secretEnv.MatchString(strings.TrimSuffix(strings.TrimPrefix(s.Default, "${"), "}")) {
				add("%s.default: a secret setting's default is the name of the environment variable that holds the secret, in capitals (such as MY_TOOL_TOKEN), never a secret", where)
			}
		case "":
			add("%s.type: required (%s)", where, strings.Join(SettingTypes, ", "))
		default:
			add("%s.type: %q is not a setting type (%s)", where, s.Type, strings.Join(SettingTypes, ", "))
		}
	}
	if d := m.Doctor; d != nil {
		if strings.TrimSpace(d.Command) == "" {
			add("doctor.command: required (the program that checks the plugin's health)")
		}
		p = append(p, m.checkRefs("doctor.command", d.Command, true)...)
		for i, a := range d.Args {
			p = append(p, m.checkRefs(fmt.Sprintf("doctor.args[%d]", i), a, true)...)
		}
		for _, k := range sortedKeys(d.Env) {
			if !config.IsEnvName(k) {
				add("doctor.env: %q is not a valid environment variable name", k)
			}
			p = append(p, m.checkRefs("doctor.env."+k, d.Env[k], true)...)
		}
		if d.TimeoutSeconds < 0 || d.TimeoutSeconds > 600 {
			add("doctor.timeout_seconds must be between 1 and 600")
		}
	}
	seen := map[string]bool{}
	for i, s := range m.Skills {
		where := fmt.Sprintf("skills[%d]", i)
		if s == nil || s.Path == "" {
			add("%s.path: required (an Agent Skill file in the plugin folder, such as skills/my-skill/SKILL.md)", where)
			continue
		}
		if seen[filepath.ToSlash(filepath.Clean(s.Path))] {
			add("%s.path: %s is listed twice", where, s.Path)
		}
		seen[filepath.ToSlash(filepath.Clean(s.Path))] = true
		if _, err := m.skillText(s.Path); err != nil {
			add("%s.path: %v", where, err)
		}
		s.Agents = m.checkRoles(where+".agents", s.Agents, &p)
	}
	samples := map[string]*config.MCPServer{}
	for _, name := range sortedKeys(m.MCPServers) {
		s := m.MCPServers[name]
		where := "mcp_servers." + name
		if s == nil {
			add("%s: empty server definition", where)
			continue
		}
		for field, v := range serverStrings(s) {
			p = append(p, m.checkRefs(where+"."+field, v, true)...)
		}
		s.Agents = m.checkRoles(where+".agents", s.Agents, &p)
		samples[name] = m.substituteServer(s, m.sampleValues())
	}
	// The servers otherwise follow the rules of a team's own servers.
	p = append(p, config.CheckManifestServers(samples)...)
	if len(m.MCPServers) == 0 && len(m.Skills) == 0 {
		add("the plugin offers nothing: give it mcp_servers, skills or both")
	}
	return p
}

// checkRefs checks the placeholders in a value. Settings may refer only to
// the plugin folder and the environment, not to other settings.
func (m *Manifest) checkRefs(where, v string, settings bool) []string {
	var p []string
	for _, ref := range placeholder.FindAllStringSubmatch(v, -1) {
		inner := ref[1]
		switch key, isSetting := strings.CutPrefix(inner, "settings."); {
		case inner == "plugin_dir":
		case isSetting && !settings:
			p = append(p, fmt.Sprintf("%s: a setting's default cannot use another setting (${%s})", where, inner))
		case isSetting && m.Settings[key] == nil:
			p = append(p, fmt.Sprintf("%s: ${%s} names no setting of this plugin%s", where, inner, m.settingList()))
		case isSetting:
		case config.IsEnvName(inner):
		default:
			p = append(p, fmt.Sprintf("%s: ${%s} is not a placeholder crew knows: use ${plugin_dir}, ${settings.<key>} or ${ENV_VAR}", where, inner))
		}
	}
	return p
}

func (m *Manifest) settingList() string {
	if len(m.SettingOrder) == 0 {
		return " (it has no settings)"
	}
	return " (it has " + strings.Join(m.SettingOrder, ", ") + ")"
}

// checkRoles checks a list of agent kinds: a manifest knows the roles, not a
// team's agent names. Old role names are read as the current ones.
func (m *Manifest) checkRoles(where string, roles []string, p *[]string) []string {
	var out []string
	for _, r := range roles {
		c := config.CanonicalRole(r)
		if !slicesContains(config.Roles, c) {
			*p = append(*p, fmt.Sprintf("%s: %q is not a role (%s); a plugin cannot know a team's agent names", where, r, strings.Join(config.Roles, ", ")))
			continue
		}
		out = append(out, c)
	}
	return out
}

// file resolves a path inside the plugin folder and checks that it exists.
func (m *Manifest) file(field, rel string) (string, error) {
	if filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) || strings.HasPrefix(rel, "~") {
		return "", fmt.Errorf("%s: %q must be a path inside the plugin folder, relative to it", field, rel)
	}
	abs := filepath.Join(m.Dir, filepath.FromSlash(rel))
	if r, err := filepath.Rel(m.Dir, abs); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s: %q leaves the plugin folder", field, rel)
	}
	st, err := os.Stat(abs)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("%s: %s does not exist in %s", field, rel, m.Dir)
	case err != nil:
		return "", fmt.Errorf("%s: %v", field, err)
	case st.IsDir():
		return "", fmt.Errorf("%s: %s is a folder, not a file", field, rel)
	}
	return abs, nil
}

// skillText reads a skill file.
func (m *Manifest) skillText(rel string) (string, error) {
	abs, err := m.file("", rel)
	if err != nil {
		return "", errors.New(strings.TrimPrefix(err.Error(), ": "))
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if st.Size() > MaxSkillBytes {
		return "", fmt.Errorf("%s is larger than %d KB", rel, MaxSkillBytes>>10)
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	if !isText(b) {
		return "", fmt.Errorf("%s is not a text file", rel)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

// Limits on the files that come with a skill.
const (
	MaxSkillFiles      = 100
	MaxSkillFilesBytes = 4 << 20
)

// SkillFiles lists the files that come with a skill, relative to the plugin
// folder: an Agent Skill is a folder, and when the manifest names its
// SKILL.md, the other text files in that folder and below it (references,
// examples) go with it, to be read when the skill refers to them. Hidden
// files and folders, files that are not text or are larger than
// MaxSkillBytes, and anything past MaxSkillFiles files or
// MaxSkillFilesBytes in all are left out. A skill file with another name,
// or a SKILL.md at the top of the plugin folder, comes alone.
func (m *Manifest) SkillFiles(rel string) []string {
	abs, err := m.file("", rel)
	if err != nil || !strings.EqualFold(filepath.Base(abs), "SKILL.md") {
		return nil
	}
	dir := filepath.Dir(abs)
	if dir == m.Dir {
		return nil
	}
	var out []string
	total := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case p == dir:
			return nil
		case strings.HasPrefix(d.Name(), "."):
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case d.IsDir(), !d.Type().IsRegular(), p == abs:
			return nil
		case len(out) >= MaxSkillFiles:
			return filepath.SkipAll
		}
		info, err := d.Info()
		if err != nil || info.Size() > MaxSkillBytes || total+int(info.Size()) > MaxSkillFilesBytes {
			return nil
		}
		r, err := filepath.Rel(m.Dir, p)
		if err != nil {
			return nil
		}
		if b, err := os.ReadFile(p); err != nil || !isText(b) {
			return nil
		}
		total += int(info.Size())
		out = append(out, filepath.ToSlash(r))
		return nil
	})
	return out
}

// DocsPath is the absolute path of the plugin's docs ("" without any).
func (m *Manifest) DocsPath() string {
	if m.Docs == "" {
		return ""
	}
	p, err := m.file("docs", m.Docs)
	if err != nil {
		return ""
	}
	return p
}

// sampleValues stands in for a team's settings when the manifest is checked
// on its own: defaults where there are some, a plausible value otherwise.
func (m *Manifest) sampleValues() Values {
	v := Values{}
	for _, k := range m.SettingOrder {
		s := m.Settings[k]
		if s == nil {
			continue
		}
		switch d := m.expandDir(s.Default); {
		case s.Type == TypeSecret && d != "":
			v[k] = "${" + strings.TrimSuffix(strings.TrimPrefix(d, "${"), "}") + "}"
		case s.Type == TypeSecret:
			v[k] = "${CREW_PLUGIN_SECRET}"
		case d != "":
			v[k] = d
		case s.Type == TypePath:
			v[k] = m.Dir
		case s.Type == TypeCommand:
			v[k] = "plugin-command"
		default:
			v[k] = "value"
		}
	}
	return v
}

// serverStrings lists the fields of a server that may hold placeholders.
func serverStrings(s *config.MCPServer) map[string]string {
	out := map[string]string{"command": s.Command, "url": s.URL}
	for i, a := range s.Args {
		out[fmt.Sprintf("args[%d]", i)] = a
	}
	for k, v := range s.Env {
		out["env."+k] = v
	}
	for k, v := range s.Headers {
		out["headers."+k] = v
	}
	if b := s.BasicAuth; b != nil {
		out["basic_auth.user"] = b.User
		out["basic_auth.password"] = b.Password
	}
	return out
}

func isText(b []byte) bool {
	head := b
	if len(head) > 8192 {
		head = head[:8192]
	}
	return !bytes.ContainsRune(head, 0) && validUTF8(b)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
