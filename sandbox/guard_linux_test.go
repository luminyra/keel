package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// guardRun returns a function that runs a script in the sandbox, in a
// directory beneath a git repository.
func guardRun(t *testing.T) (ws string, run func(script string) (string, error)) {
	t.Helper()
	if _, ok := Available(); !ok {
		t.Skip("no sandbox here")
	}
	ws = filepath.Join(denyTree(t), "pub")
	return ws, func(script string) (string, error) {
		t.Helper()
		cmd, err := Command(t.Context(), Policy{Mode: WorkspaceWrite}, ws, []string{"/bin/sh", "-c", script})
		if err != nil {
			t.Error(err)
			return "", err
		}
		defer Release(cmd)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

func names(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return strings.Join(out, " ")
}

// Commands cannot make the protected directories where they are missing, and
// nothing of that stays behind.
func TestGuardMissing(t *testing.T) {
	ws, run := guardRun(t)
	if out, err := run("echo ok > inside && cat inside"); err != nil || out != "ok\n" {
		t.Fatalf("write inside: %q %v", out, err)
	}
	for _, d := range protectedDirs {
		for _, script := range []string{
			"mkdir -p " + d + "/hooks", "echo x > " + d + "/config", "echo x > " + d, "rmdir " + d + " && mkdir " + d + " && echo x > " + d + "/config",
			"mkdir n && echo x > n/config && mv -T n " + d, "mv " + d + " y && mkdir " + d, "ln -sfn inside " + d + " && rm " + d,
			"chmod 755 " + d + " && echo x > " + d + "/config", "umount " + d + " && echo x > " + d + "/config",
			"unshare -Urm sh -c 'umount " + d + " && echo x > " + d + "/config'", "echo x > ../pub/" + d + "/config",
		} {
			if out, err := run(script); err == nil {
				t.Errorf("%s succeeded: %q", script, out)
			}
			if _, err := os.Lstat(filepath.Join(ws, d)); err == nil {
				t.Fatalf("%s: %s is there afterwards", script, d)
			}
			_ = os.RemoveAll(filepath.Join(ws, "n"))
		}
	}
	if got := names(t, ws); got != "inside ok" {
		t.Errorf("left behind: %s", got)
	}
}

// A process that a command leaves behind does not get to make them later.
func TestGuardLeftover(t *testing.T) {
	ws, run := guardRun(t)
	for range 10 {
		if _, err := run("(setsid sh -c 'while :; do mkdir .git .keel; echo x > .git/config; done' >/dev/null 2>&1 &); sleep 0.02"); err != nil {
			t.Fatal(err)
		}
		if got := names(t, ws); got != "ok" {
			t.Fatalf("left behind: %s", got)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := names(t, ws); got != "ok" {
		t.Errorf("made later: %s", got)
	}
}

// The end of one command does not open the directories to another.
func TestGuardConcurrent(t *testing.T) {
	ws, run := guardRun(t)
	stop := filepath.Join(ws, "stop")
	var wg sync.WaitGroup
	wg.Go(func() {
		if out, err := run("while ! [ -e stop ]; do mkdir .git && echo x > .git/config && exit 1; mkdir .keel && exit 1; done 2>/dev/null; exit 0"); err != nil {
			t.Errorf("made a directory: %q %v", out, err)
		}
	})
	for range 4 {
		wg.Go(func() {
			for range 15 {
				if out, err := run("mkdir .git || mkdir .keel"); err == nil {
					t.Errorf("made a directory: %q", out)
				}
			}
		})
	}
	time.Sleep(time.Second)
	if err := os.WriteFile(stop, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if got := names(t, ws); got != "ok stop" {
		t.Errorf("left behind: %s", got)
	}
}

func TestGuardExisting(t *testing.T) {
	ws, run := guardRun(t)
	git := filepath.Join(ws, ".git")
	// An empty directory of the user stays, and so does what someone puts in
	// a placeholder; one that a killed program left goes.
	if err := os.Mkdir(git, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := run("true"); err != nil || names(t, ws) != ".git ok" {
		t.Errorf("existing: %v, %s", err, names(t, ws))
	}
	if err := os.Chmod(git, 0o755|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if _, err := run("true"); err != nil || names(t, ws) != "ok" {
		t.Errorf("abandoned: %v, %s", err, names(t, ws))
	}
	cmd, err := Command(t.Context(), Policy{Mode: WorkspaceWrite}, ws, []string{"sh", "-c", "echo; exec sleep 10"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Killed while it starts, it may leave .keel to the next command.
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(git, "HEAD"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	Release(cmd)
	Release(cmd)
	if names(t, ws) != ".git ok" || names(t, git) != "HEAD" {
		t.Errorf("with content: %s", names(t, ws))
	}
	// One that did not start.
	if err := os.RemoveAll(git); err != nil {
		t.Fatal(err)
	}
	if cmd, err = Command(t.Context(), Policy{Mode: WorkspaceWrite}, ws, []string{"true"}); err != nil {
		t.Fatal(err)
	}
	Release(cmd)
	if names(t, ws) != "ok" {
		t.Errorf("not started: %s", names(t, ws))
	}
	// A link can be replaced, so it does not do.
	if err := os.Symlink("ok", git); err != nil {
		t.Fatal(err)
	}
	if _, err := Command(t.Context(), Policy{Mode: WorkspaceWrite}, ws, []string{"true"}); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("link: %v", err)
	}
	if names(t, ws) != ".git ok" {
		t.Errorf("after the error: %s", names(t, ws))
	}
	// Reading alone needs none of this.
	cmd, err = Command(t.Context(), Policy{}, ws, []string{"cat", "ok"})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "fine" {
		t.Errorf("read-only: %q %v", out, err)
	}
}

// git goes on to the repository above.
func TestGuardGit(t *testing.T) {
	ws, run := guardRun(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	top := filepath.Dir(ws)
	if out, err := exec.Command("git", "init", "-q", top).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if out, err := run("git rev-parse --show-toplevel"); err != nil || strings.TrimSpace(out) != top {
		t.Errorf("top: %q %v, want %s", out, err, top)
	}
}

// go build works without a repository, whose state it would record, and keeps
// the flags that the user has set.
func TestGuardGoBuild(t *testing.T) {
	ws, run := guardRun(t)
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not installed")
	}
	for name, text := range map[string]string{"go.mod": "module x.example/x\n", "main.go": "package main\n\nfunc main() {}\n"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const build = "GOCACHE=$PWD/cache GOWORK=off go build -o x . && echo \"$GOFLAGS\""
	config := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(config, []byte("GOPROXY=off\nGOFLAGS=-tags=b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ flags, config, want string }{
		{"", "off", "-buildvcs=false"}, {"-tags=a", config, "-tags=a -buildvcs=false"}, {"", config, "-tags=b -buildvcs=false"},
	} {
		t.Setenv("GOFLAGS", tt.flags)
		t.Setenv("GOENV", tt.config)
		if out, err := run(build); err != nil || strings.TrimSpace(out) != tt.want {
			t.Errorf("without a repository: %q %v, want %q", out, err, tt.want)
		}
	}
	// The repository above still counts.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	if out, err := exec.Command("git", "init", "-q", filepath.Dir(ws)).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if out, err := run("echo \"$GOFLAGS\""); err != nil || strings.TrimSpace(out) != "" {
		t.Errorf("with a repository: %q %v", out, err)
	}
}
