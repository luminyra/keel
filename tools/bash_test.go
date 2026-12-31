package tools

import (
	"context"
	"encoding/json/v2"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/sandbox"
)

// shCall builds a call with JSON arguments; progress lines are collected
// into the returned function's result.
func shCall(t *testing.T, dir string, state *keel.State, args any) (*keel.Call, func() []string) {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var progress []string
	c := &keel.Call{ID: "c1", Args: b, Dir: dir, State: state, Progress: func(s string) {
		mu.Lock()
		progress = append(progress, s)
		mu.Unlock()
	}}
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(progress)
	}
}

func shRun(t *testing.T, tool keel.Tool, dir string, state *keel.State, args any) (keel.Result, string) {
	t.Helper()
	c, _ := shCall(t, dir, state, args)
	res, err := tool.Run(t.Context(), c)
	if err != nil {
		t.Fatalf("%s: %v", tool.Spec().Name, err)
	}
	var b strings.Builder
	for _, p := range res.Content {
		b.WriteString(p.Text)
	}
	return res, b.String()
}

type shArgs = map[string]any

func TestBashRun(t *testing.T) {
	dir := t.TempDir()
	tool := Bash(BashOptions{Env: []string{"KEEL_TEST=yes"}})
	res, text := shRun(t, tool, dir, nil, shArgs{"command": "echo out; echo err >&2; echo $KEEL_TEST; pwd"})
	d := res.Details.(BashDetails)
	if res.IsError || d.ExitCode != 0 || !strings.Contains(text, "Exit code: 0") || !strings.Contains(text, "out\nerr\nyes\n") {
		t.Errorf("result %v %+v:\n%s", res.IsError, d, text)
	}
	real, _ := filepath.EvalSymlinks(dir)
	if !strings.Contains(text, real) && !strings.Contains(text, dir) {
		t.Errorf("not run in the call's directory:\n%s", text)
	}
	res, text = shRun(t, tool, dir, nil, shArgs{"command": "exit 3"})
	if !res.IsError || res.Details.(BashDetails).ExitCode != 3 || !strings.Contains(text, "(no output)") {
		t.Errorf("exit 3: %v\n%s", res.IsError, text)
	}
	// The options' directory is used when the call has none.
	res, text = shRun(t, Bash(BashOptions{Dir: dir, Shell: "/bin/sh"}), "", nil, shArgs{"command": "pwd"})
	if res.IsError || !strings.Contains(text, filepath.Base(dir)) {
		t.Errorf("options dir:\n%s", text)
	}
	// No directory at all uses the process's.
	if res, _ := shRun(t, tool, "", nil, shArgs{"command": "true"}); res.IsError {
		t.Error("no directory failed")
	}
}

func TestBashArgs(t *testing.T) {
	tool := Bash(BashOptions{})
	for _, args := range []shArgs{
		{"command": " "},
		{"command": "ls", "timeout": -1},
		{"command": "ls", "timeout": 600001},
		{"command": "ls", "bogus": 1},
	} {
		c, _ := shCall(t, "", nil, args)
		if _, err := tool.Run(t.Context(), c); err == nil {
			t.Errorf("%v accepted", args)
		}
		if _, err := tool.(keel.Scoper).Scope(c); err == nil {
			t.Errorf("scope of %v accepted", args)
		}
	}
	c, _ := shCall(t, "", nil, shArgs{"command": "echo 'x"})
	if _, err := tool.(keel.Scoper).Scope(c); err == nil {
		t.Error("unterminated quote scoped")
	}
	if _, err := Bash(BashOptions{Shell: "/nonexistent/shell"}).Run(t.Context(), c); err == nil {
		t.Error("missing shell ran")
	}
}

func TestBashScope(t *testing.T) {
	tool := Bash(BashOptions{}).(keel.Scoper)
	c, _ := shCall(t, "", nil, shArgs{"command": "git status && go test ./..."})
	sc, err := tool.Scope(c)
	if err != nil || sc.Safe || !slices.Equal(sc.Commands, []string{"git status", "go test ./..."}) {
		t.Errorf("scope = %+v, %v", sc, err)
	}
	c, _ = shCall(t, "", nil, shArgs{"command": "ls | wc -l"})
	if sc, _ := tool.Scope(c); !sc.Safe {
		t.Error("ls | wc is not safe")
	}
	c, _ = shCall(t, "", nil, shArgs{"command": "X=1"})
	if sc, _ := tool.Scope(c); len(sc.Commands) != 1 || sc.Safe {
		t.Errorf("assignment-only scope = %+v", sc)
	}
}

func TestBashTimeoutKillsGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	start := time.Now()
	res, text := shRun(t, Bash(BashOptions{}), dir, nil, shArgs{
		"command": "sleep 30 & echo $! > " + pidFile + "; echo started; sleep 30",
		"timeout": 300,
	})
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
	d := res.Details.(BashDetails)
	if !res.IsError || !d.TimedOut || !strings.Contains(text, "timed out") || !strings.Contains(text, "started") {
		t.Errorf("timeout: %+v\n%s", d, text)
	}
	waitGone(t, childPID(t, pidFile))
}

func TestBashAbort(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c, _ := shCall(t, t.TempDir(), nil, shArgs{"command": "echo begun; sleep 30"})
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	res, err := Bash(BashOptions{}).Run(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].Text, "aborted") {
		t.Errorf("abort: %q", res.Content[0].Text)
	}
}

func TestBashTruncation(t *testing.T) {
	dir := t.TempDir()
	// 100000 numbered lines: far more than the limit.
	res, text := shRun(t, Bash(BashOptions{}), dir, nil, shArgs{"command": "seq 1 100000; printf 'é%.0s' 1 2 3"})
	d := res.Details.(BashDetails)
	if !d.Truncated || d.OutputFile == "" {
		t.Fatalf("not truncated: %+v", d)
	}
	t.Cleanup(func() { os.Remove(d.OutputFile) })
	if !strings.Contains(text, d.OutputFile) || !strings.Contains(text, "99999\n100000\n") || strings.Contains(text, "\n5\n") {
		t.Errorf("tail not kept:\n%.300s", text)
	}
	if len(text) > bashMaxChars+500 {
		t.Errorf("result has %d bytes", len(text))
	}
	full, err := os.ReadFile(d.OutputFile)
	if err != nil || !strings.HasPrefix(string(full), "1\n2\n3\n") || !strings.HasSuffix(string(full), "100000\néé\xc3\xa9") {
		t.Errorf("spill file: %v %q…", err, full[:min(20, len(full))])
	}
}

func TestBashOutputBuffer(t *testing.T) {
	var reports []string
	o := &bashOutput{progress: func(s string) { reports = append(reports, s) }}
	o.Write([]byte("one\ntw"))
	o.Write([]byte("o\n"))
	o.last = time.Time{}
	o.Write(append([]byte(strings.Repeat("x", 5000)), '\n'))
	o.Write([]byte("partial"))
	o.flushProgress()
	if len(reports) < 2 || reports[0] != "one\n" || len(reports[len(reports)-2]) != 4096 || reports[len(reports)-1] != "partial" {
		t.Errorf("reports = %d %q", len(reports), reports)
	}
	(&bashOutput{}).flushProgress() // no progress function
	// A tail that starts inside a character is cut to the next one.
	o = &bashOutput{}
	o.Write([]byte(strings.Repeat("a", bashMaxChars)))
	o.Write([]byte("é" + strings.Repeat("b", bashMaxChars-1)))
	text, truncated, file := o.result()
	o.close()
	defer os.Remove(file)
	if !truncated || !strings.HasPrefix(text, "b") || len(text) != bashMaxChars-1 {
		t.Errorf("tail starts with %q, %d bytes", text[:3], len(text))
	}
	// Large writes keep the tail bounded.
	o = &bashOutput{}
	for range 10 {
		o.Write(make([]byte, bashMaxChars))
	}
	if len(o.tail) > 2*bashMaxChars {
		t.Errorf("tail grew to %d", len(o.tail))
	}
	o.close()
	os.Remove(o.spill.Name())
}

func TestBashOutputWithoutNewlines(t *testing.T) {
	var reported int
	o := &bashOutput{progress: func(s string) { reported += len(s) }}
	chunk := []byte(strings.Repeat("#", 1000))
	for range 1000 {
		o.Write(chunk)
		if len(o.partial) > bashProgressMax || len(o.pending) > 2*bashProgressMax {
			t.Fatalf("buffers grew to %d and %d bytes", len(o.partial), len(o.pending))
		}
	}
	o.flushProgress()
	if reported == 0 {
		t.Error("output without newlines was never reported")
	}
}

func TestBashGitHardened(t *testing.T) {
	env := gitConfig([]string{"A=1", "GIT_CONFIG_COUNT=2"}, "safe.bareRepository", "explicit")
	want := []string{"A=1", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_2=safe.bareRepository", "GIT_CONFIG_VALUE_2=explicit", "GIT_CONFIG_COUNT=3"}
	if !slices.Equal(env, want) {
		t.Errorf("env = %q", env)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	_, text := shRun(t, Bash(BashOptions{}), t.TempDir(), nil, shArgs{"command": "git config --get safe.bareRepository"})
	if !strings.Contains(text, "explicit") {
		t.Errorf("git sees:\n%s", text)
	}
}

// Lines that run without approval run no hooks and download nothing.
// Others run as the user would run them.
func TestBashSafeEnv(t *testing.T) {
	for _, v := range []string{"GOPROXY", "GONOPROXY", "GIT_NO_LAZY_FETCH", "RIPGREP_CONFIG_PATH"} {
		t.Setenv(v, "0")
	}
	tool, dir := Bash(BashOptions{}), t.TempDir()
	const print = "printenv GOPROXY; printenv GONOPROXY; printenv GIT_NO_LAZY_FETCH; printenv RIPGREP_CONFIG_PATH; echo end"
	if _, text := shRun(t, tool, dir, nil, shArgs{"command": print}); !strings.Contains(text, "off\nnone\n1\n\nend") {
		t.Errorf("a line that only reads:\n%s", text)
	}
	if _, text := shRun(t, tool, dir, nil, shArgs{"command": print + "; true > f"}); !strings.Contains(text, "0\n0\n0\n0\nend") {
		t.Errorf("another line:\n%s", text)
	}

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "protocol.file.allow=always"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
	}
	sub, repo := filepath.Join(dir, "sub"), filepath.Join(dir, "repo")
	for _, d := range []string{sub, repo} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "file"), []byte("a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(d, "init", "-q")
		git(d, "add", "file")
		git(d, "commit", "-q", "-m", "a")
	}
	git(repo, "submodule", "add", "-q", sub, "module")
	git(repo, "commit", "-q", "-m", "module")
	hooks, ran := filepath.Join(repo, "hooks"), filepath.Join(dir, "ran")
	if err := os.Mkdir(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "post-index-change"), []byte("#!/bin/sh\necho x >> '"+ran+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// touch makes git refresh the index, which runs the hook.
	touch := func() {
		t.Helper()
		_ = os.Remove(ran)
		for i, f := range []string{"file", "module/file"} {
			at := time.Now().Add(-time.Duration(rand.IntN(1e6)+i) * time.Second)
			if err := os.Chtimes(filepath.Join(repo, f), at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, at := range []string{repo, filepath.Join(repo, "module")} {
		git(at, "config", "core.hooksPath", hooks)
		for _, line := range []string{"git status", "git diff", "git describe --always --dirty"} {
			touch()
			shRun(t, tool, repo, nil, shArgs{"command": line})
			if _, err := os.Stat(ran); err == nil {
				t.Errorf("%s ran a hook of %s", line, at)
			}
		}
	}
	touch()
	shRun(t, tool, repo, nil, shArgs{"command": "git status > ../out"})
	if _, err := os.Stat(ran); err != nil {
		t.Error("the hook does not run for other lines, so the test shows nothing")
	}
}

// In some encodings a character takes in the byte behind it.
func TestBashEncoding(t *testing.T) {
	const line = "echo \u932f"
	for _, tt := range []struct {
		all, ctype, lang string
		own              []string
		safe             bool
	}{
		{"", "", "", nil, true},
		{"", "", "en_US.UTF-8", nil, true},
		{"", "UTF-8", "", nil, true},
		{"C", "", "zh_CN.GBK", nil, true},
		{"", "", "C.utf8", nil, true},
		{"", "", "ca_ES.utf8@valencia", nil, true},
		{"", "", "zh_CN.GB18030", nil, false},
		{"", "ja_JP.SJIS", "C", nil, false},
		{"zh_TW.Big5", "C", "C", nil, false},
		{"", "", "zh_CN", nil, false},
		{"", "", "C", []string{"LC_ALL=zh_CN.GBK"}, false},
		{"zh_CN.GBK", "", "", []string{"LC_ALL=C.UTF-8"}, true},
	} {
		t.Setenv("LC_ALL", tt.all)
		t.Setenv("LC_CTYPE", tt.ctype)
		t.Setenv("LANG", tt.lang)
		tool := Bash(BashOptions{Shell: "bash", Env: tt.own}).(*bashTool)
		for command, safe := range map[string]bool{line: tt.safe, "echo a": true} {
			c, _ := shCall(t, t.TempDir(), nil, shArgs{"command": command})
			if sc, err := tool.Scope(c); err != nil || sc.Safe != safe {
				t.Errorf("%+v: %q is safe: %v (err %v)", tt, command, sc.Safe, err)
			}
		}
	}
}

func TestBashProgress(t *testing.T) {
	c, progress := shCall(t, t.TempDir(), nil, shArgs{"command": "echo first; sleep 0.7; echo second"})
	if _, err := Bash(BashOptions{}).Run(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(progress(), "")
	if got != "first\nsecond\n" {
		t.Errorf("progress = %q", got)
	}
}

func TestBashSandbox(t *testing.T) {
	if _, ok := sandbox.Available(); !ok {
		c, _ := shCall(t, t.TempDir(), nil, shArgs{"command": "true"})
		if _, err := Bash(BashOptions{Sandbox: &sandbox.Policy{}}).Run(t.Context(), c); err == nil {
			t.Error("sandboxed run without a sandbox succeeded")
		}
		return
	}
	dir := t.TempDir()
	tool := Bash(BashOptions{Sandbox: &sandbox.Policy{Mode: sandbox.WorkspaceWrite}})
	if res, text := shRun(t, tool, dir, nil, shArgs{"command": "echo ok > f && cat f"}); res.IsError || !strings.Contains(text, "ok") {
		t.Errorf("sandboxed write inside:\n%s", text)
	}
	home, _ := os.UserHomeDir()
	target := filepath.Join(home, ".keel-bash-sandbox-test")
	t.Cleanup(func() { os.Remove(target) })
	res, text := shRun(t, tool, dir, nil, shArgs{"command": "echo bad > " + target})
	if !res.IsError || !res.Details.(BashDetails).SandboxDenied || !strings.Contains(text, "dangerously_disable_sandbox") {
		t.Errorf("sandboxed write outside:\n%s", text)
	}
	// Approved, the call runs outside the sandbox.
	res, text = shRun(t, tool, dir, nil, shArgs{"command": "echo ok > " + target, "dangerously_disable_sandbox": true})
	if d := res.Details.(BashDetails); res.IsError || !d.Unsandboxed {
		t.Errorf("unsandboxed write: %+v\n%s", d, text)
	}
	// A strict sandbox ignores the request.
	strict := Bash(BashOptions{Sandbox: &sandbox.Policy{Mode: sandbox.WorkspaceWrite}, Strict: true})
	res, text = shRun(t, strict, dir, nil, shArgs{"command": "echo bad > " + target, "dangerously_disable_sandbox": true})
	if !res.IsError || !strings.Contains(text, "cannot run outside the sandbox") {
		t.Errorf("strict:\n%s", text)
	}
	// Domains go through the proxy, which Linux reaches through socat.
	if _, err := exec.LookPath("socat"); runtime.GOOS == "linux" && err != nil {
		return
	}
	web := Bash(BashOptions{Sandbox: &sandbox.Policy{Mode: sandbox.WorkspaceWrite, Domains: []string{"bash.test"}}})
	if _, text := shRun(t, web, dir, nil, shArgs{"command": "echo $HTTPS_PROXY"}); !strings.Contains(text, "http://127.0.0.1:") {
		t.Errorf("proxy env:\n%s", text)
	}
}

func TestBashEscapeScope(t *testing.T) {
	box := &sandbox.Policy{Mode: sandbox.WorkspaceWrite}
	escapable := Bash(BashOptions{Sandbox: box})
	if !strings.Contains(string(escapable.Spec().Schema), "dangerously_disable_sandbox") ||
		!strings.Contains(escapable.Spec().Description, "dangerously_disable_sandbox") {
		t.Error("escapable spec lacks the argument")
	}
	for _, o := range []BashOptions{{}, {Sandbox: box, Strict: true}, {Sandbox: &sandbox.Policy{Mode: sandbox.FullAccess}}} {
		if strings.Contains(string(Bash(o).Spec().Schema), "dangerously") {
			t.Errorf("%+v offers the argument", o)
		}
	}
	scope := func(tool keel.Tool, args shArgs) keel.Scope {
		sc, err := tool.(keel.Scoper).Scope(newCall(t, t.TempDir(), nil, args))
		if err != nil {
			t.Fatal(err)
		}
		return sc
	}
	if sc := scope(escapable, shArgs{"command": "ls", "dangerously_disable_sandbox": true}); !sc.Unsandboxed || sc.Safe {
		t.Errorf("escape scope %+v", sc)
	}
	if sc := scope(escapable, shArgs{"command": "ls"}); sc.Unsandboxed || !sc.Safe {
		t.Errorf("plain scope %+v", sc)
	}
	if sc := scope(Bash(BashOptions{}), shArgs{"command": "ls", "dangerously_disable_sandbox": true}); sc.Unsandboxed {
		t.Errorf("no sandbox scope %+v", sc)
	}
	for out, want := range map[string]bool{
		"touch: /x: Operation not permitted":          true,
		"curl: (6) Could not resolve host: x":         true,
		"blocked by the keel sandbox: network access": true,
		"FAIL: TestFoo": false,
	} {
		if sandboxDenied(out) != want {
			t.Errorf("sandboxDenied(%q) != %v", out, want)
		}
	}
}

func TestBashExitCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals")
	}
	res, text := shRun(t, Bash(BashOptions{}), t.TempDir(), nil, shArgs{"command": "kill -9 $$"})
	if d := res.Details.(BashDetails); d.ExitCode != 137 {
		t.Errorf("killed shell: %+v\n%s", d, text)
	}
	if bashDuration(1500*time.Millisecond) != "1.5s" || bashDuration(1234567*time.Nanosecond) != "1ms" {
		t.Error("durations")
	}
}

func TestShellSpecs(t *testing.T) {
	tools := Shell(BashOptions{})
	var names []string
	for _, tool := range tools {
		s := tool.Spec()
		names = append(names, s.Name)
		var schema map[string]any
		if err := json.Unmarshal(s.Schema, &schema); err != nil || s.Description == "" {
			t.Errorf("%s: schema %v", s.Name, err)
		}
	}
	if !slices.Equal(names, []string{"Bash", "BashOutput", "KillShell"}) {
		t.Errorf("names = %q", names)
	}
	if tools[0].Spec().ReadOnly || !tools[1].Spec().ReadOnly || tools[2].Spec().ReadOnly {
		t.Error("read-only flags")
	}
}
