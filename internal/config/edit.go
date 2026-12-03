package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Change sets one value in a team file. Path names the keys from the top,
// for example ["limits", "max_review_revisions"]. A nil Value (or an empty
// map) removes the key, so the default applies again. A map of plain values,
// such as an MCP server's env, replaces the whole section.
type Change struct {
	Path  []string `json:"path"`
	Value any      `json:"value"`
}

// Edit applies changes to a team file's text. It rewrites only the lines
// that hold the changed values, so comments, blank lines and the rest of the
// formatting stay as they were. Values are scalars, lists of scalars or maps
// of scalars and lists.
func Edit(data []byte, changes []Change) ([]byte, error) {
	crlf := strings.Contains(string(data), "\r\n")
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	for _, ch := range changes {
		if len(ch.Path) == 0 {
			return nil, errors.New("a change needs a path")
		}
		value := ch.Value
		if m, ok := mapValue(value); ok && len(m) == 0 {
			value = nil
		}
		var err error
		if text, err = editOne(text, ch.Path, value); err != nil {
			return nil, fmt.Errorf("%s: %w", strings.Join(ch.Path, "."), err)
		}
	}
	if crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	return []byte(text), nil
}

func editOne(text string, path []string, value any) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return "", fmt.Errorf("the file is not valid YAML: %w", err)
	}
	lines := strings.Split(text, "\n")
	if len(doc.Content) == 0 {
		if value == nil {
			return text, nil
		}
		add, err := nested(path, value, 0)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(text, "\n") + strings.Repeat("\n", min(1, len(strings.TrimSpace(text)))) + strings.Join(add, "\n") + "\n", nil
	}
	mapping := doc.Content[0]
	if mapping.Kind != yaml.MappingNode {
		return "", errors.New("the file is not a YAML mapping")
	}
	var parentKey *yaml.Node
	for i, k := range path {
		if mapping.Style&yaml.FlowStyle != 0 {
			return "", fmt.Errorf("%s is written in flow style ({...}); edit it by hand or rewrite it as a block", strings.Join(path[:i], "."))
		}
		kn, vn := lookup(mapping, k)
		if kn == nil {
			if value == nil {
				return text, nil
			}
			return insert(lines, mapping, parentKey, path[i:], value)
		}
		if i == len(path)-1 {
			if value == nil {
				return remove(lines, kn, vn), nil
			}
			return replace(lines, kn, vn, value)
		}
		switch {
		case vn.Kind == yaml.MappingNode:
			mapping, parentKey = vn, kn
		case vn.Kind == yaml.ScalarNode && vn.Tag == "!!null" && vn.Value == "":
			// An empty section ("ci:"): the new keys go under it.
			if value == nil {
				return text, nil
			}
			add, err := nested(path[i+1:], value, kn.Column-1+2)
			if err != nil {
				return "", err
			}
			return splice(lines, kn.Line, kn.Line, add), nil
		default:
			return "", fmt.Errorf("%s is not a section", strings.Join(path[:i+1], "."))
		}
	}
	return text, nil
}

func lookup(m *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i], m.Content[i+1]
		}
	}
	return nil, nil
}

// lastLine is the last line (1-based) a node's text occupies.
func lastLine(n *yaml.Node) int {
	last := n.Line
	if n.Kind == yaml.ScalarNode && (n.Style&(yaml.LiteralStyle|yaml.FoldedStyle)) != 0 {
		last += strings.Count(strings.TrimRight(n.Value, "\n"), "\n") + 1
	}
	for _, c := range n.Content {
		last = max(last, lastLine(c))
	}
	return last
}

// splice replaces lines [from, to) (0-based) with add.
func splice(lines []string, from, to int, add []string) string {
	out := append([]string{}, lines[:from]...)
	out = append(out, add...)
	out = append(out, lines[to:]...)
	return strings.Join(out, "\n")
}

func remove(lines []string, kn, vn *yaml.Node) string {
	return splice(lines, kn.Line-1, lastLine(vn), nil)
}

func replace(lines []string, kn, vn *yaml.Node, value any) (string, error) {
	if m, ok := mapValue(value); ok {
		indent := kn.Column - 1
		body, err := entries(m, indent+2)
		if err != nil {
			return "", err
		}
		return splice(lines, kn.Line-1, lastLine(vn), append([]string{strings.Repeat(" ", indent) + kn.Value + ":"}, body...)), nil
	}
	v, err := inline(value)
	if err != nil {
		return "", err
	}
	single := vn.Kind == yaml.ScalarNode && vn.Line == kn.Line && (vn.Style&(yaml.LiteralStyle|yaml.FoldedStyle)) == 0
	if !single {
		// A block list or a multi-line value becomes one line.
		indent := strings.Repeat(" ", kn.Column-1)
		return splice(lines, kn.Line-1, lastLine(vn), []string{indent + kn.Value + ": " + v}), nil
	}
	line := []rune(lines[vn.Line-1])
	start := min(vn.Column-1, len(line))
	end := len(line)
	comment := vn.LineComment
	if comment == "" {
		comment = kn.LineComment
	}
	if comment != "" {
		if i := strings.LastIndex(string(line), comment); i >= 0 {
			end = len([]rune(string(line)[:i]))
		}
	}
	tail := ""
	if comment != "" && end < len(line) {
		tail = " " + string(line[end:])
	}
	lines[vn.Line-1] = string(line[:start]) + v + tail
	return strings.Join(lines, "\n"), nil
}

// insert adds a key (and any missing sections above it) at the end of a
// section.
func insert(lines []string, mapping, parentKey *yaml.Node, path []string, value any) (string, error) {
	indent := 0
	switch {
	case len(mapping.Content) > 0:
		indent = mapping.Content[0].Column - 1
	case parentKey != nil:
		indent = parentKey.Column - 1 + 2
	}
	add, err := nested(path, value, indent)
	if err != nil {
		return "", err
	}
	at := 0
	switch {
	case len(mapping.Content) > 0:
		at = lastLine(mapping)
	case parentKey != nil:
		at = parentKey.Line
	}
	return splice(lines, at, at, add), nil
}

// nested renders path: value as indented block lines.
func nested(path []string, value any, indent int) ([]string, error) {
	var out []string
	for i, k := range path[:len(path)-1] {
		out = append(out, strings.Repeat(" ", indent+2*i)+k+":")
	}
	pad := strings.Repeat(" ", indent+2*(len(path)-1))
	last := path[len(path)-1]
	if m, ok := mapValue(value); ok {
		body, err := entries(m, indent+2*len(path))
		if err != nil {
			return nil, err
		}
		return append(append(out, pad+last+":"), body...), nil
	}
	v, err := inline(value)
	if err != nil {
		return nil, err
	}
	return append(out, pad+last+": "+v), nil
}

// mapValue reports whether a value is a map, as JSON decodes one.
func mapValue(value any) (map[string]any, bool) {
	switch v := value.(type) {
	case map[string]any:
		return v, true
	case map[string]string:
		m := make(map[string]any, len(v))
		for k, x := range v {
			m[k] = x
		}
		return m, true
	}
	return nil, false
}

// entries renders a map's entries as block lines, in key order.
func entries(m map[string]any, indent int) ([]string, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pad := strings.Repeat(" ", indent)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if k == "" {
			return nil, errors.New("a key cannot be empty")
		}
		ks, err := scalar(k)
		if err != nil {
			return nil, err
		}
		if m[k] == nil {
			continue
		}
		v, err := inline(m[k])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out = append(out, pad+ks+": "+v)
	}
	return out, nil
}

// inline renders a scalar, or a list of scalars in flow style.
func inline(value any) (string, error) {
	switch v := value.(type) {
	case []any:
		items := make([]string, 0, len(v))
		for _, x := range v {
			s, err := scalar(x)
			if err != nil {
				return "", err
			}
			items = append(items, s)
		}
		return "[" + strings.Join(items, ", ") + "]", nil
	case []string:
		items := make([]any, len(v))
		for i, s := range v {
			items[i] = s
		}
		return inline(items)
	}
	return scalar(value)
}

func scalar(value any) (string, error) {
	switch v := value.(type) {
	case map[string]any, []any:
		return "", errors.New("only plain values and lists of them can be set")
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1e15 {
			value = int64(v)
		}
	case string:
		if strings.ContainsAny(v, "\n\r") {
			b, _ := json.Marshal(v) // a JSON string is a valid double-quoted YAML scalar
			return string(b), nil
		}
	}
	b, err := yaml.Marshal(value)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if strings.Contains(s, "\n") {
		return "", fmt.Errorf("cannot write %v on one line", value)
	}
	return s, nil
}
