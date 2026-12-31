package tools

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/luminyra/keel/internal/goenv"
	"github.com/luminyra/keel/internal/program"
	"github.com/luminyra/keel/internal/shell"
)

// shBuiltins are the commands among those that only read which every shell
// has built in, so that no file is run for them.
var shBuiltins = []string{"cd", "echo", "false", "printf", "pwd", "test", "true", "type", "wait"}

// shStarts are the programs that commands start by a name of their own, as
// far as they depend on no configuration. egrep and fgrep are scripts on
// some systems.
var shStarts = map[string][]string{"egrep": {"grep"}, "fgrep": {"grep"}, "npm": {"node"}}

// shOwnPrograms reports whether the shell, run in dir, takes all commands of
// a line from programs that the project does not choose. A project could put
// its own under a familiar name in PATH, or name the program in a file such
// as mise.toml or .tool-versions, by which a version manager's stand-in picks
// what to run.
func shOwnPrograms(l shell.Line, dir string, env []string) bool {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	path := ""
	for _, kv := range env {
		if k, v, _ := strings.Cut(kv, "="); k == "PATH" {
			path = v
		}
	}
	p := shPath{filepath.SplitList(path), []string{dir}}
	// Whatever a program that starts others looks up, it finds none of the
	// project's.
	clean := !slices.ContainsFunc(p.dirs, func(d string) bool { return program.DirIn(d, p.roots) })
	return !slices.ContainsFunc(l.Commands, func(c shell.Command) bool {
		name := filepath.Base(c.Words[0])
		if slices.Contains(shBuiltins, name) && name == c.Words[0] {
			return false
		}
		starts := shStarts[name]
		if name == "go" && len(c.Words) > 1 && c.Words[1] != "version" {
			starts = shCompilers(env)
		}
		_, tool := shVersionArgs[name] // with go, git and npm
		return len(p.dirs) == 0 || (tool || starts != nil) && !clean ||
			!p.own(c.Words[0]) || slices.ContainsFunc(starts, func(s string) bool { return !p.own(s) })
	})
}

// shCompilers returns the programs that go list, doc and env may start,
// besides those of Go itself.
func shCompilers(env []string) []string {
	names := []string{"pkg-config"}
	for name, usual := range map[string][]string{"CC": {"cc", "gcc", "clang"}, "CXX": {"c++", "g++", "clang++"}, "PKG_CONFIG": nil} {
		// The value may have arguments, or be a wrapper and the compiler.
		set := strings.FieldsFunc(goenv.Get(env, name), func(r rune) bool { return strings.ContainsRune(" \t\"'", r) })
		if len(set) == 0 {
			set = usual // which one depends on how Go was built
		}
		names = append(names, slices.DeleteFunc(set, func(s string) bool { return strings.HasPrefix(s, "-") })...)
	}
	return names
}

// shPath is where a shell looks for programs.
type shPath struct{ dirs, roots []string }

// own reports whether a program is not of the project's choice, or there is
// none.
func (p shPath) own(name string) bool {
	if strings.Contains(name, "/") {
		return filepath.IsAbs(name) && p.fine(name)
	}
	for _, d := range p.dirs {
		if !filepath.IsAbs(d) {
			return false
		}
		if file, err := exec.LookPath(filepath.Join(d, name)); err == nil {
			return p.fine(file)
		}
	}
	return true
}

// fine is own for a file.
func (p shPath) fine(file string) bool {
	if _, err := exec.LookPath(file); err != nil {
		return true
	}
	real, in := program.In(file, p.roots)
	return !in && !shShim(file) && !shShim(real)
}

// shShim reports whether a program is the stand-in of a version manager, such
// as mise, asdf, pyenv, rbenv or volta.
func shShim(file string) bool {
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(file)), ".exe")
	return strings.EqualFold(filepath.Base(filepath.Dir(file)), "shims") || slices.Contains([]string{"mise", "asdf", "volta-shim"}, base)
}
