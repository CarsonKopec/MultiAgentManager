package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
)

// printEnvFlag makes the app print its environment and exit. The app runs
// itself with it inside the login shell to learn the environment a terminal
// would have (see loadShellEnv).
const printEnvFlag = "--crew-print-env"

// printEnv writes the environment as JSON between two markers, so lines a
// shell's startup files print around it are ignored.
func printEnv(marker string) {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		for i := 1; i < len(kv); i++ {
			if kv[i] == '=' {
				env[kv[:i]] = kv[i+1:]
				break
			}
		}
	}
	b, _ := json.Marshal(env)
	fmt.Printf("%s%s%s", marker, b, marker)
}

// parseEnvOutput finds the JSON printEnv wrote between markers.
func parseEnvOutput(out []byte, marker string) (map[string]string, error) {
	m := []byte(marker)
	i := bytes.Index(out, m)
	if i < 0 {
		return nil, fmt.Errorf("no environment in the shell's output")
	}
	rest := out[i+len(m):]
	j := bytes.Index(rest, m)
	if j < 0 {
		return nil, fmt.Errorf("the shell's output was cut short")
	}
	env := map[string]string{}
	if err := json.Unmarshal(rest[:j], &env); err != nil {
		return nil, err
	}
	return env, nil
}

// shellOnly are variables that describe the probing shell itself, not the
// user's environment.
var shellOnly = map[string]bool{"_": true, "SHLVL": true, "PWD": true, "OLDPWD": true, "CREW_DESKTOP_PROBE": true}
