package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBashPrograms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs executable files and symbolic links")
	}
	dir := t.TempDir()
	in := func(names ...string) string { return filepath.Join(append([]string{dir}, names...)...) }
	for _, f := range []string{
		"bin/go", "bin/rg", "bin/node", "mise/bin/mise", "volta/bin/volta-shim", ".pyenv/shims/python3", ".pyenv/shims/node",
		"work/bin/rg", "work/tools/real",
	} {
		if err := os.MkdirAll(filepath.Dir(in(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(in(f), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"links/rg": "work/tools/real", "links/go": "mise/bin/mise", "links/node": "volta/bin/volta-shim", "links/python3": "bin/node",
		"alias": "work",
	} {
		if err := os.MkdirAll(filepath.Dir(in(link)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(in(target), in(link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(in("bin", "jq"), []byte("not a program"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		path []string
		line string
		safe bool
	}{
		{[]string{in("bin")}, "rg a | rg b && go list ./... && node --version", true},
		{[]string{in("bin")}, "jq . f", true}, // there is no such program
		{[]string{in(".pyenv/shims"), in("bin")}, "rg a && go version", true},
		{[]string{in(".pyenv/shims"), in("bin")}, "node --version", false},
		{[]string{in("bin"), in(".pyenv/shims")}, "node --version", true},
		{[]string{in("bin"), in(".pyenv/shims")}, "echo $(python3 --version)", false},
		{[]string{in("links")}, "go list ./...", false},
		{[]string{in("links")}, "node --version", false},
		{[]string{in("links")}, "rg a", false},
		{[]string{in("links")}, "python3 --version", true},
		{[]string{in("work/bin"), in("bin")}, "rg a", false},
		{[]string{in("alias/bin"), in("bin")}, "rg a", false},
		{[]string{in("work/bin"), in("bin")}, "node --version", true},
		{[]string{in("bin"), in("work/bin")}, "rg a", true},
		{[]string{in("bin"), in("work/bin")}, "go version", false},
		{[]string{"bin", in("bin")}, "rg a", false},
		{[]string{"", in("bin")}, "rg a", false},
		{[]string{in("bin"), "."}, "rg a", true},
		{[]string{in("bin"), "."}, "jq . f", false},
		{[]string{"."}, "cd sub && echo a && pwd && /bin/ls", true},
	} {
		tool := Bash(BashOptions{Shell: "bash", Env: []string{"PATH=" + strings.Join(tt.path, ":")}}).(*bashTool)
		c, _ := shCall(t, in("work"), nil, shArgs{"command": tt.line})
		if sc, err := tool.Scope(c); err != nil || sc.Safe != tt.safe {
			t.Errorf("PATH=%q: %q is safe: %v (err %v)", tt.path, tt.line, sc.Safe, err)
		}
	}
	// The programs of the system are not the project's.
	c, _ := shCall(t, "/", nil, shArgs{"command": "ls | cat"})
	if sc, err := Bash(BashOptions{Shell: "bash", Env: []string{"PATH=/usr/bin:/bin"}}).(*bashTool).Scope(c); err != nil || !sc.Safe {
		t.Errorf("ls in / is not safe (err %v)", err)
	}
}

// go list must not ask a version control system, which reads the
// configuration of the project.
func TestBashGoList(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script for hg")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go")
	}
	root, err := exec.Command(goTool, "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	dir, bin := t.TempDir(), t.TempDir()
	ran := filepath.Join(bin, "ran")
	if err := os.WriteFile(filepath.Join(bin, "hg"), []byte("#!/bin/sh\necho x >> '"+ran+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".hg"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"go.mod": "module x.example/x\n", "main.go": "package main\n\nfunc main() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path := strings.Join([]string{filepath.Join(strings.TrimSpace(string(root)), "bin"), bin, "/usr/bin", "/bin"}, ":")
	tool := Bash(BashOptions{Shell: "bash", Env: []string{"PATH=" + path, "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod"}})
	c, _ := shCall(t, dir, nil, shArgs{"command": "go list -json ."})
	if sc, err := tool.(*bashTool).Scope(c); err != nil || !sc.Safe {
		t.Fatalf("go list is not safe (err %v)", err)
	}
	if _, text := shRun(t, tool, dir, nil, shArgs{"command": "go list -json . && go env GOFLAGS"}); !strings.Contains(text, `"ImportPath": "x.example/x"`) || !strings.Contains(text, "-mod=mod -buildvcs=false -mod=readonly") {
		t.Errorf("go list:\n%s", text)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("go list ran hg")
	}
	shRun(t, tool, dir, nil, shArgs{"command": "go list -json . > out"})
	if _, err := os.Stat(ran); err != nil {
		t.Error("go list does not run hg for other lines, so the test shows nothing")
	}
}
