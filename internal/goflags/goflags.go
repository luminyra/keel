// Package goflags reads the flags that the go command takes from its
// configuration, so that some can be added to them.
package goflags

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
)

// Get returns the GOFLAGS that the go command uses in an environment: those
// of the environment itself, or those that go env -w has set.
func Get(env []string) string {
	flags, file := "", ""
	for _, kv := range env {
		switch k, v, _ := strings.Cut(kv, "="); k {
		case "GOFLAGS":
			flags = v
		case "GOENV":
			file = v
		}
	}
	if flags != "" || file == "off" {
		return flags
	}
	if file == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		file = filepath.Join(dir, "go", "env")
	}
	b, _ := os.ReadFile(file)
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "GOFLAGS="); ok {
			flags = cmp.Or(flags, strings.TrimSpace(v))
		}
	}
	return flags
}

// Add returns the setting of GOFLAGS that adds flags to those of [Get].
func Add(env []string, flags string) string {
	return "GOFLAGS=" + strings.TrimSpace(Get(env)+" "+flags)
}
