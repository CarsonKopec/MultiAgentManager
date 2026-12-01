package tools

import (
	"testing"
)

func TestProfilesMapToTools(t *testing.T) {
	has := func(defs []Def, name string) bool {
		for _, d := range defs {
			if d.Name == name {
				return true
			}
		}
		return false
	}
	plan := For("plan", true)
	if !has(plan, "submit_plan") || has(plan, "write_file") || has(plan, "run_command") || has(plan, "submit_review") {
		t.Fatal("plan profile is wrong")
	}
	dev := For("develop", true)
	if !has(dev, "write_file") || !has(dev, "run_command") || !has(dev, "submit_for_review") || has(dev, "submit_plan") {
		t.Fatal("develop profile is wrong")
	}
	rev := For("review", true)
	if !has(rev, "submit_review") || !has(rev, "run_check") || has(rev, "write_file") || has(rev, "run_command") {
		t.Fatal("review profile is wrong")
	}
	if has(For("develop", false), "write_file") {
		t.Fatal("CLI backends use native file tools, not write_file")
	}
}

func TestValidate(t *testing.T) {
	d, _ := Lookup("submit_review")
	cases := []struct {
		args string
		ok   bool
	}{
		{`{"verdict":"approve","summary":"ok"}`, true},
		{`{"verdict":"maybe","summary":"ok"}`, false},
		{`{"summary":"ok"}`, false},
		{`{"verdict":"approve","summary":"ok","extra":1}`, false},
		{`{"verdict":"approve","summary":"ok","findings":[{"severity":"nit","text":"x"}]}`, true},
		{`{"verdict":"approve","summary":"ok","findings":[{"severity":"nit"}]}`, false},
		{`not json`, false},
		{`[1,2]`, false},
	}
	for _, c := range cases {
		_, err := Validate(d, []byte(c.args))
		if (err == nil) != c.ok {
			t.Errorf("%s: ok=%v err=%v", c.args, c.ok, err)
		}
	}
	rc, _ := Lookup("run_command")
	if _, err := Validate(rc, []byte(`{"command":"ls","timeout_seconds":0}`)); err == nil {
		t.Error("minimum not enforced")
	}
	if _, err := Validate(rc, []byte(`{"command":"ls","timeout_seconds":1.5}`)); err == nil {
		t.Error("integer type not enforced")
	}
}
