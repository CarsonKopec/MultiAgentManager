// Package runner hosts the coordinator for one run: scheduling, turn
// dispatch to backend adapters, the client socket, reconciliation and
// lifecycle.
package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"

	"crew/internal/execm"
	"crew/internal/ids"
	"crew/internal/rpc"
	"crew/internal/store"
)

// Home returns the crew state directory ($CREW_HOME or ~/.crew).
func Home() string {
	if h := os.Getenv("CREW_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".crew"
	}
	return filepath.Join(home, ".crew")
}

// RunDir returns the directory holding a run's socket, worktree and artifacts.
func RunDir(home, runID string) string { return filepath.Join(home, "runs", runID) }

// OpenStore opens the shared state database.
func OpenStore(home string) (*store.Store, error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	return store.Open(filepath.Join(home, "crew.db"))
}

// ClientToken returns (creating if needed) the run's client token. The file
// is readable only by the operator.
func ClientToken(runDir string) (string, error) {
	p := filepath.Join(runDir, "client.token")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b)), nil
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return "", err
	}
	tok := ids.Token()
	return tok, os.WriteFile(p, []byte(tok), 0o600)
}

// Alive reports whether a runner process for the run is serving.
func Alive(home, runID string) (*rpc.Endpoint, bool) {
	dir := RunDir(home, runID)
	ep, err := rpc.ReadEndpoint(dir)
	if err != nil || ep.PID == 0 || !execm.Alive(ep.PID) {
		return nil, false
	}
	tok, err := ClientToken(dir)
	if err != nil {
		return nil, false
	}
	c, err := rpc.Dial(ep, tok)
	if err != nil {
		return nil, false
	}
	c.Close()
	return ep, true
}

// Connect dials the run's runner as a client.
func Connect(home, runID string) (*rpc.Client, error) {
	dir := RunDir(home, runID)
	ep, err := rpc.ReadEndpoint(dir)
	if err != nil {
		return nil, err
	}
	tok, err := ClientToken(dir)
	if err != nil {
		return nil, err
	}
	var c *rpc.Client
	for i := 0; i < 3; i++ {
		c, err = rpc.Dial(ep, tok)
		if err == nil {
			return c, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil, err
}

func hashStr(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
