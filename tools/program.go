package tools

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/luminyra/keel/internal/fspath"
	"github.com/luminyra/keel/internal/shell"
)

// shBuiltins are the commands among those that only read which every shell
// has built in, so that no file is run for them.
var shBuiltins = []string{"cd", "echo", "false", "printf", "pwd", "test", "true", "type", "wait"}

// shOwnPrograms reports whether the shell, run in dir, takes all commands of
// a line from programs that the project does not choose. A project could put
// its own under a familiar name in PATH, or name the program in a file such
// as mise.toml or .tool-versions, by which a version manager's stand-in picks
// what to run.
func shOwnPrograms(l shell.Line, dir string, env []string) bool {
	path := ""
	for _, kv := range env {
		if k, v, _ := strings.Cut(kv, "="); k == "PATH" {
			path = v
		}
	}
	dirs := filepath.SplitList(path)
	dir, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	// foreign reports whether programs in d can be the project's. Those of
	// the system are not, even if the project is the root directory.
	foreign := func(d string) bool {
		return !filepath.IsAbs(d) || !slices.Contains(shSystemDirs, d+"/") && fspath.Within(d, []string{dir})
	}
	return !slices.ContainsFunc(l.Commands, func(c shell.Command) bool {
		name := c.Words[0]
		if strings.Contains(name, "/") || slices.Contains(shBuiltins, name) {
			return false
		}
		// go itself looks in PATH for the toolchain that go.mod names, and
		// for a C compiler.
		if name == "go" && slices.ContainsFunc(dirs, foreign) {
			return true
		}
		for _, d := range dirs {
			if !filepath.IsAbs(d) {
				return true
			}
			file, err := exec.LookPath(filepath.Join(d, name))
			if err != nil {
				continue
			}
			real, err := filepath.EvalSymlinks(file)
			return err != nil || foreign(d) || foreign(filepath.Dir(real)) || shShim(file) || shShim(real)
		}
		return false // there is none to run
	})
}

// shShim reports whether a program is the stand-in of a version manager, such
// as mise, asdf, pyenv, rbenv or volta.
func shShim(file string) bool {
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(file)), ".exe")
	return strings.EqualFold(filepath.Base(filepath.Dir(file)), "shims") || slices.Contains([]string{"mise", "asdf", "volta-shim"}, base)
}
