// Package goenv reads the settings of the go command.
package goenv

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
)

// Get returns a setting, such as GOFLAGS, that the go command uses in an
// environment: that of the environment itself, or the one that go env -w has
// stored.
func Get(env []string, name string) string {
	value, file := "", ""
	for _, kv := range env {
		switch k, v, _ := strings.Cut(kv, "="); k {
		case name:
			value = v
		case "GOENV":
			file = v
		}
	}
	if value != "" || file == "off" {
		return value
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
		if v, ok := strings.CutPrefix(line, name+"="); ok {
			value = cmp.Or(value, strings.TrimSpace(v))
		}
	}
	return value
}

// AddFlags returns the setting of GOFLAGS that adds flags to those in use.
func AddFlags(env []string, flags string) string {
	return "GOFLAGS=" + strings.TrimSpace(Get(env, "GOFLAGS")+" "+flags)
}
