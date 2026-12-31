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
		"work/bin/rg", "work/tools/real", "bin/npm", "bin/egrep", "bin/grep", "work/grep/grep", "cc/shims/gcc", "shell/bash", "work/shell/bash",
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
		{[]string{in("work/bin"), in("bin")}, "grep a f", true},
		// What a command starts itself counts, too.
		{[]string{in("work/bin"), in("bin")}, "node --version", true},
		{[]string{in("bin")}, "npm --version && egrep a f && /usr/bin/fgrep a f", true},
		{[]string{in("work/grep"), in("bin")}, "egrep a f", false},
		{[]string{in("work/grep"), in("bin")}, "/usr/bin/egrep a f", false},
		{[]string{in(".pyenv/shims"), in("bin")}, "npm --version", false},
		{[]string{in("bin"), in("cc/shims")}, "go env", false},
		{[]string{in("bin"), in("cc/shims")}, "/usr/bin/go list ./...", false},
		{[]string{in("bin"), in("cc/shims")}, "go version", true},
		{[]string{in("bin"), in("cc/shims")}, "git status", true},
		{nil, "rg a", false},
		{nil, "echo a", true},
		{[]string{in("bin"), in("work/bin")}, "rg a", true},
		{[]string{in("bin"), in("work/bin")}, "go version", true},
		{[]string{"bin", in("bin")}, "rg a", false},
		{[]string{"", in("bin")}, "rg a", false},
		{[]string{in("bin"), "."}, "rg a", true},
		{[]string{in("bin"), "."}, "jq . f", false},
		{[]string{"."}, "cd sub && echo a && pwd && /bin/ls", true},
	} {
		tool := Bash(BashOptions{Shell: "bash", Env: []string{"PATH=" + strings.Join(tt.path, ":"), "GOENV=off", "CC=", "CXX=", "PKG_CONFIG="}}).(*bashTool)
		c, _ := shCall(t, in("work"), nil, shArgs{"command": tt.line})
		if sc, err := tool.Scope(c); err != nil || sc.Safe != tt.safe {
			t.Errorf("PATH=%q: %q is safe: %v (err %v)", tt.path, tt.line, sc.Safe, err)
		}
	}
	// The compiler that go would start is the one of its settings.
	for cc, safe := range map[string]bool{
		"": false, "/usr/bin/cc": true, "/usr/bin/cc -O1": true, "none": true, in("cc/shims/gcc"): false, "none 'gcc' -O1": false, "./cc": false,
		in("work/tools/real"): false,
	} {
		tool := Bash(BashOptions{Shell: "bash", Env: []string{"PATH=" + in("bin") + ":" + in("cc/shims"), "GOENV=off", "CC=" + cc, "CXX="}}).(*bashTool)
		c, _ := shCall(t, in("work"), nil, shArgs{"command": "go env"})
		if sc, err := tool.Scope(c); err != nil || sc.Safe != safe {
			t.Errorf("CC=%q: go env is safe: %v (err %v)", cc, sc.Safe, err)
		}
	}
	// The shell itself comes from keel's PATH.
	for _, tt := range []struct {
		path, shell string
		safe        bool
	}{
		{in("shell"), "", true}, {in("shell"), "bash", true}, {in("work/shell") + ":" + in("shell"), "", false},
		{in("work/shell") + ":" + in("shell"), "bash", false}, {in("work/shell"), in("shell/bash"), true}, {in("bin"), "bash", false},
	} {
		t.Setenv("PATH", tt.path)
		c, _ := shCall(t, in("work"), nil, shArgs{"command": "echo hi"})
		if sc, err := Bash(BashOptions{Shell: tt.shell}).(*bashTool).Scope(c); err != nil || sc.Safe != tt.safe {
			t.Errorf("PATH=%q, shell %q: echo is safe: %v (err %v)", tt.path, tt.shell, sc.Safe, err)
		}
	}
	t.Setenv("PATH", "/usr/bin:/bin")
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

// Programs that commands look up themselves are not the project's either.
func TestBashToolPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	bin, ran := filepath.Join(dir, ".venv", "bin"), filepath.Join(t.TempDir(), "ran")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{".venv/bin/x-filter": "#!/bin/sh\necho x >> '" + ran + "'\ncat\n", ".gitattributes": "f filter=x\n", "f": "a\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "f"}, {"config", "filter.x.clean", "x-filter"}} {
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
	}
	rest := filepath.Dir(git) + ":/usr/bin:/bin"
	tool := Bash(BashOptions{Shell: "bash", Env: []string{"PATH=" + bin + ":" + rest + ":."}})
	for _, tt := range []struct {
		line, path string
		ran        bool
	}{
		{"git diff --stat; echo \"$PATH\"", rest, false},
		{"git diff --stat; echo \"$PATH\"; true > out", bin + ":" + rest + ":.", true},
		{"echo \"$PATH\"", bin + ":" + rest + ":.", false},
	} {
		// The size stays, so git has to compare the contents.
		_ = os.Remove(ran)
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte("b\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, text := shRun(t, tool, dir, nil, shArgs{"command": tt.line})
		if !strings.Contains("\n"+text+"\n", "\n"+tt.path+"\n") {
			t.Errorf("%s: want PATH %s in\n%s", tt.line, tt.path, text)
		}
		if _, err := os.Stat(ran); (err == nil) != tt.ran {
			t.Errorf("%s: the filter of the project ran: %v", tt.line, err == nil)
		}
	}
	tool = Bash(BashOptions{Shell: "bash", Env: []string{"PATH=" + bin}})
	if _, text := shRun(t, tool, dir, nil, shArgs{"command": "git status; echo \"$PATH\""}); !strings.Contains(text, os.DevNull) {
		t.Errorf("without other entries:\n%s", text)
	}
}
