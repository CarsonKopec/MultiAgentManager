package config

// Any limit can be switched off: a team file sets it to unlimited (or none,
// or no limit), and nothing it would bound ever stops the run.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// NoLimit is the value of a limit that was switched off.
const NoLimit Limit = -1

// Limit is a limit setting: a positive whole number, or NoLimit. Zero means
// it is not set, so the default applies. Team files write NoLimit as
// unlimited; JSON carries it as -1.
type Limit int

// Unlimited reports whether the limit is switched off.
func (l Limit) Unlimited() bool { return l == NoLimit }

// Reached reports whether n has used up the limit.
func (l Limit) Reached(n int) bool { return !l.Unlimited() && n >= int(l) }

// Minutes is the limit as a duration in minutes, or zero when it is off.
func (l Limit) Minutes() time.Duration {
	if l.Unlimited() {
		return 0
	}
	return time.Duration(l) * time.Minute
}

// Plus raises the limit by n; a limit that is off stays off.
func (l Limit) Plus(n int) Limit {
	if l.Unlimited() {
		return l
	}
	return l + Limit(n)
}

func (l Limit) String() string {
	if l.Unlimited() {
		return "unlimited"
	}
	return strconv.Itoa(int(l))
}

// UnmarshalYAML reads a whole number, or a word for no limit.
func (l *Limit) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && IsNoLimit(n.Value) {
		*l = NoLimit
		return nil
	}
	var v int
	if err := n.Decode(&v); err != nil {
		return &yaml.TypeError{Errors: []string{fmt.Sprintf("line %d: cannot use %q as a limit; write a whole number, or unlimited for no limit", n.Line, n.Value)}}
	}
	*l = Limit(v)
	return nil
}

// MarshalYAML writes unlimited for a limit that is off.
func (l Limit) MarshalYAML() (any, error) {
	if l.Unlimited() {
		return "unlimited", nil
	}
	return int(l), nil
}

// UnmarshalJSON reads -1 or "unlimited" for no limit.
func (l *Limit) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		if !IsNoLimit(s) {
			return fmt.Errorf("cannot use %q as a limit", s)
		}
		*l = NoLimit
		return nil
	}
	var v int
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*l = Limit(v)
	return nil
}

// ParseLimit reads a limit as an operator writes it: a whole number, or
// unlimited.
func ParseLimit(s string) (Limit, error) {
	if IsNoLimit(s) {
		return NoLimit, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%q is not a whole number or unlimited", s)
	}
	return Limit(n), nil
}

// IsNoLimit reports whether s is a word for no limit.
func IsNoLimit(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "unlimited", "none", "no limit", "no-limit":
		return true
	}
	return false
}

// Cost is a cost limit in US dollars; zero means there is none. A team file
// may also write unlimited.
type Cost float64

// UnmarshalYAML reads a number, or a word for no limit.
func (c *Cost) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && IsNoLimit(n.Value) {
		*c = 0
		return nil
	}
	var v float64
	if err := n.Decode(&v); err != nil {
		return &yaml.TypeError{Errors: []string{fmt.Sprintf("line %d: cannot use %q as a cost limit; write an amount in dollars, or unlimited for no limit", n.Line, n.Value)}}
	}
	*c = Cost(v)
	return nil
}
