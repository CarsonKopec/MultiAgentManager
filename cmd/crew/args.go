package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// Exit codes are documented in the README and stable for CI (Jenkins, etc).
const (
	exitOK        = 0 // run completed / command succeeded
	exitFailure   = 1 // run failed or command error
	exitUsage     = 2 // invalid usage or configuration
	exitInput     = 3 // human input required (questions or approvals pending)
	exitCancelled = 4 // run cancelled
	exitBlocked   = 5 // run blocked by a limit or blocked tasks
)

type exitErr struct {
	code int
	msg  string
}

func (e *exitErr) Error() string { return e.msg }

func usageErr(format string, args ...any) error {
	return &exitErr{code: exitUsage, msg: fmt.Sprintf(format, args...)}
}

// parse accepts flags before or after positional arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if strings.Contains(name, "=") {
				continue
			}
			f := fs.Lookup(name)
			if f == nil {
				return nil, usageErr("unknown flag %s", a)
			}
			if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
				continue
			}
			if i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	if err := fs.Parse(flags); err != nil {
		return nil, usageErr("%v", err)
	}
	return pos, nil
}

func eprintf(format string, args ...any) { fmt.Fprintf(os.Stderr, format, args...) }
