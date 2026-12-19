// MCP servers for every project: crew's global.yaml, which every team gets
// when it is loaded for a run (see config.Global), and the API that the
// settings editors read and change it through.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"crew/internal/config"
	"crew/internal/keys"
)

// loadGlobal reads the servers for every project on this computer.
func loadGlobal() (*config.Global, error) {
	path, err := config.GlobalPath()
	if err != nil {
		return &config.Global{}, nil
	}
	g, err := config.LoadGlobal(path)
	if err != nil {
		return nil, globalErr(path, err)
	}
	return g, nil
}

// globalErr says which file has the problems: they are not the team file's.
func globalErr(path string, err error) error {
	var ce *config.Error
	if errors.As(err, &ce) {
		return fmt.Errorf("the MCP servers for every project (%s) have problems:\n  - %s", path, strings.Join(ce.Problems, "\n  - "))
	}
	return fmt.Errorf("the MCP servers for every project (%s): %w", path, err)
}

// addGlobal gives a team the servers for every project that it uses.
func addGlobal(t *config.Team) error {
	g, err := loadGlobal()
	if err != nil {
		return err
	}
	t.AddGlobal(g)
	return nil
}

// globalUse is what a team's settings page shows of the servers for every
// project.
type globalUse struct {
	Path    string                       `json:"path"`
	Exists  bool                         `json:"exists"`
	Servers map[string]*config.MCPServer `json:"servers"`
	// Unused says why the team goes without a server; a server it uses is
	// absent.
	Unused  map[string]string `json:"unused,omitempty"`
	Problem string            `json:"problem,omitempty"`
}

func globalFor(t *config.Team) *globalUse {
	path, err := config.GlobalPath()
	if err != nil {
		return nil
	}
	out := &globalUse{Path: path, Servers: map[string]*config.MCPServer{}}
	if _, err := os.Stat(path); err == nil {
		out.Exists = true
	}
	g, err := config.LoadGlobal(path)
	if err != nil {
		out.Problem = globalErr(path, err).Error()
		return out
	}
	out.Servers = g.MCPServers
	for name, why := range t.GlobalUse(g) {
		if why != "" {
			if out.Unused == nil {
				out.Unused = map[string]string{}
			}
			out.Unused[name] = why
		}
	}
	return out
}

// globalHeader starts a new global.yaml.
const globalHeader = `# MCP servers every project's team can use, as in a team file's mcp_servers.
# A team's own server of the same name replaces one of these, and a team
# leaves some or all out with skip_global_mcp_servers: [name] (or [*]).
# Edit them in the app (a project's Team settings, Tools, Edit servers for
# every project) or here; runs started afterwards get them.
# plugins lists the plugin folders installed on this computer (crew plugins
# add <folder>); a team uses one only once it enables it (crew plugins enable).
`

// readGlobalTools describes global.yaml for a settings editor, as readTeam
// describes a team file: Team holds only the servers.
func readGlobalTools() (*teamInfo, error) {
	path, err := config.GlobalPath()
	if err != nil {
		return nil, err
	}
	info := &teamInfo{Path: path, Choices: teamChoices(), Valid: true}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		info.Exists = true
		sum := sha256.Sum256(data)
		info.Hash = hex.EncodeToString(sum[:])
	}
	g, perr := config.ParseGlobal(data, path)
	var ce *config.Error
	if errors.As(perr, &ce) {
		info.Valid, info.Problems = false, ce.Problems
	} else if perr != nil {
		info.Valid, info.Problems = false, []string{perr.Error()}
	}
	info.Team = &config.Team{MCPServers: g.MCPServers}
	why := map[string]string{}
	for name, s := range g.MCPServers {
		if s == nil {
			continue
		}
		for _, ref := range s.EnvRefs() {
			if _, ok := why[ref]; !ok {
				why[ref] = fmt.Sprintf("needed by the %s MCP server (every project)", name)
			}
		}
	}
	env := &keyListResult{Keychain: keys.Keychain(), Team: path}
	list, err := keys.List(why)
	if err != nil {
		env.Problem = err.Error()
	}
	env.Keys = list
	info.Env = env
	return info, nil
}

func (s *apiServer) globalTools(json.RawMessage) (any, error) { return readGlobalTools() }

// setGlobalTools applies changes to global.yaml, making it if need be. The
// result must check out; otherwise nothing is written.
func (s *apiServer) setGlobalTools(params json.RawMessage) (any, error) {
	var p teamParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid params: %w", err)
	}
	if len(p.Changes) == 0 {
		return nil, errors.New("set_global_tools needs changes")
	}
	path, err := config.GlobalPath()
	if err != nil {
		return nil, err
	}
	teamWrite.Lock()
	defer teamWrite.Unlock()
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if p.IfHash != "" {
			return nil, fmt.Errorf("%s was removed since it was read; reload the settings", filepath.Base(path))
		}
		data = []byte(globalHeader)
	case err != nil:
		return nil, err
	case p.IfHash != "":
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != p.IfHash {
			return nil, fmt.Errorf("%s changed on disk since it was read; reload the settings", filepath.Base(path))
		}
	}
	out, err := config.Edit(data, p.Changes)
	if err != nil {
		return nil, err
	}
	if _, err := config.ParseGlobal(out, path); err != nil {
		return nil, globalErr(path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	tmp := path + ".crew-tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	return readGlobalTools()
}
