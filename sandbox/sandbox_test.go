package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func stub(t *testing.T, os_ string, look func(string) (string, error), seatbelt string) {
	t.Helper()
	og, ol, os2, ot, op := goos, lookPath, seatbeltPath, tempDir, probe
	t.Cleanup(func() { goos, lookPath, seatbeltPath, tempDir, probe = og, ol, os2, ot, op })
	goos, lookPath, seatbeltPath = os_, look, seatbelt
	probe = func(string) bool { return true }
}

func noBwrap(string) (string, error) { return "", exec.ErrNotFound }

func fakeBwrap(string) (string, error) { return "/usr/bin/bwrap", nil }

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": ReadOnly, "read-only": ReadOnly, "workspace-write": WorkspaceWrite, "full-access": FullAccess} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseMode("yolo"); err == nil {
		t.Error("ParseMode(yolo) succeeded")
	}
}

func TestAvailable(t *testing.T) {
	stub(t, "linux", fakeBwrap, "")
	if name, ok := Available(); !ok || name != "bubblewrap" {
		t.Errorf("linux with bwrap: %q %v", name, ok)
	}
	probe = func(string) bool { return false }
	if _, ok := Available(); ok {
		t.Error("linux with a broken bwrap is available")
	}
	stub(t, "linux", noBwrap, "")
	if _, ok := Available(); ok {
		t.Error("linux without bwrap is available")
	}
	stub(t, "darwin", noBwrap, filepath.Join(t.TempDir(), "missing"))
	if _, ok := Available(); ok {
		t.Error("darwin without sandbox-exec is available")
	}
	exe, _ := os.Executable()
	stub(t, "darwin", noBwrap, exe)
	if name, ok := Available(); !ok || name != "seatbelt" {
		t.Errorf("darwin: %q %v", name, ok)
	}
	stub(t, "windows", fakeBwrap, exe)
	if _, ok := Available(); ok {
		t.Error("windows is available")
	}
}

func TestCommandErrors(t *testing.T) {
	ctx := t.Context()
	if _, err := Command(ctx, Policy{}, ".", nil); err == nil {
		t.Error("empty argv accepted")
	}
	if _, err := Command(ctx, Policy{Mode: "bogus"}, ".", []string{"true"}); err == nil {
		t.Error("bogus mode accepted")
	}
	stub(t, "plan9", noBwrap, "")
	if _, err := Command(ctx, Policy{}, ".", []string{"true"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("unavailable: %v", err)
	}
	cmd, err := Command(ctx, Policy{Mode: FullAccess}, ".", []string{"echo", "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cmd.Args, []string{"echo", "hi"}) || !filepath.IsAbs(cmd.Dir) {
		t.Errorf("full access: %q in %q", cmd.Args, cmd.Dir)
	}
}

func TestCommandLinux(t *testing.T) {
	stub(t, "linux", fakeBwrap, "")
	dir := t.TempDir()
	for _, d := range []string{".git", ".keel"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tempDir = func() string { return dir + "/tmpdir" }
	cmd, err := Command(t.Context(), Policy{Mode: WorkspaceWrite, Writable: []string{dir}}, dir, []string{"sh", "-c", "true"})
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(cmd.Args, " ")
	real := resolve(dir)
	for _, want := range []string{
		"/usr/bin/bwrap --new-session --die-with-parent --ro-bind / / --dev /dev --proc /proc",
		"--bind " + real + " " + real,
		"--ro-bind " + real + "/.git " + real + "/.git",
		"--ro-bind " + real + "/.keel " + real + "/.keel",
		"--bind " + dir + "/tmpdir " + dir + "/tmpdir",
		"--unshare-net", "--cap-drop ALL", "--unshare-pid",
		"--chdir " + dir + " -- sh -c true",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("argv lacks %q:\n%s", want, args)
		}
	}
	if strings.Count(args, "--bind "+real+" ") != 1 {
		t.Errorf("duplicate root:\n%s", args)
	}
	ro := bwrapArgv("bwrap", Policy{Network: true}, "/w", []string{"x"}, nil)
	if s := strings.Join(ro, " "); !strings.Contains(s, "--tmpfs /tmp") || strings.Contains(s, "--unshare-net") || strings.Contains(s, "--bind ") {
		t.Errorf("read-only with network: %s", s)
	}
}

func TestCommandDarwinArgv(t *testing.T) {
	exe, _ := os.Executable()
	stub(t, "darwin", noBwrap, exe)
	dir := t.TempDir()
	cmd, err := Command(t.Context(), Policy{Mode: WorkspaceWrite, Network: true}, dir, []string{"ls"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Args[0] != exe || cmd.Args[1] != "-p" || cmd.Args[len(cmd.Args)-2] != "--" || cmd.Args[len(cmd.Args)-1] != "ls" {
		t.Errorf("argv: %q", cmd.Args)
	}
	profile := cmd.Args[2]
	for _, want := range []string{"(deny default)", "WRITABLE_ROOT_0_GIT", "WRITABLE_ROOT_0_KEEL", "TEMP_ROOT_0", "(allow network-outbound)"} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile lacks %q", want)
		}
	}
	if !slices.Contains(cmd.Args, "WRITABLE_ROOT_0="+resolve(dir)) {
		t.Errorf("no root parameter: %q", cmd.Args)
	}
	profile, params := seatbeltProfile(Policy{}, dir, 0)
	if strings.Contains(profile, "file-write* (") || strings.Contains(profile, "network-outbound") || len(params) != 0 {
		t.Errorf("read-only profile allows too much:\n%s %q", profile, params)
	}
}

func TestProbeBwrap(t *testing.T) {
	if probeBwrap("/nonexistent/bwrap") || probeBwrap("/nonexistent/bwrap") {
		t.Error("missing bwrap probed as working")
	}
	if _, cached := probeSeen["/nonexistent/bwrap"]; !cached {
		t.Error("probe not cached")
	}
}

func TestResolve(t *testing.T) {
	if got := resolve("/definitely/not/here"); got != "/definitely/not/here" {
		t.Errorf("resolve missing = %q", got)
	}
}

// TestSeatbelt runs real commands under sandbox-exec.
// Writable paths are found like those of DenyRead.
func TestWritablePaths(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	got, _ := roots(Policy{Mode: WorkspaceWrite, Writable: []string{"sub", "~/.npm", "/abs"}}, dir)
	want := []string{resolve(dir), filepath.Join(dir, "sub"), filepath.Join(home, ".npm"), "/abs"}
	if !slices.Equal(got, want) {
		t.Errorf("roots = %q, want %q", got, want)
	}
}

func TestSeatbelt(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if _, ok := Available(); !ok {
		t.Skip("sandbox-exec missing")
	}
	ws := t.TempDir()
	outside := t.TempDir()
	run := func(p Policy, script string) (string, error) {
		cmd, err := Command(t.Context(), p, ws, []string{"/bin/sh", "-c", script})
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	ww := Policy{Mode: WorkspaceWrite}
	if out, err := run(ww, "echo ok > inside && cat inside && echo quiet > /dev/null"); err != nil || strings.TrimSpace(out) != "ok" {
		t.Errorf("write inside: %q %v", out, err)
	}
	// The home directory is outside the workspace and the temp roots.
	home, _ := os.UserHomeDir()
	target := filepath.Join(home, ".keel-sandbox-test")
	t.Cleanup(func() { os.Remove(target) })
	if out, err := run(ww, "echo bad > "+target); err == nil {
		t.Errorf("write outside succeeded: %q", out)
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("file outside the workspace was created")
	}
	if out, err := run(ww, "mkdir .git"); err == nil {
		t.Errorf(".git was writable: %q", out)
	}
	if out, err := run(ww, "mkdir .keel"); err == nil {
		t.Errorf(".keel was writable: %q", out)
	}
	// Neither a link nor what it leads to can be changed.
	if err := os.Mkdir(filepath.Join(ws, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(ws, ".git")); err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{"rm .git", "echo x > .git/config", "echo x > real/config", "mv real other"} {
		if out, err := run(ww, script); err == nil {
			t.Errorf("%s succeeded: %q", script, out)
		}
	}
	if out, err := run(Policy{}, "echo bad > inside2"); err == nil {
		t.Errorf("read-only allowed a write: %q", out)
	}
	if out, err := run(Policy{}, "cat "+filepath.Join(ws, "inside")); err != nil || strings.TrimSpace(out) != "ok" {
		t.Errorf("read-only read: %q %v", out, err)
	}
	if out, err := run(Policy{Mode: WorkspaceWrite, Writable: []string{outside}}, "echo ok > "+filepath.Join(outside, "f")); err != nil {
		t.Errorf("extra writable root: %q %v", out, err)
	}
}

// The sandbox is set up by programs that run outside it, which must not be
// the agent's.
func TestHelperInWorkspace(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"bwrap", "socat"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, own := range []string{"bwrap", "socat"} {
		stub(t, "linux", func(name string) (string, error) {
			if name == own {
				return filepath.Join(dir, name), nil
			}
			return "/usr/bin/" + name, nil
		}, "")
		probe = func(path string) bool {
			if path != "/usr/bin/bwrap" {
				t.Errorf("%s ran", path)
			}
			return true
		}
		for _, mode := range []Mode{ReadOnly, WorkspaceWrite} {
			_, err := Command(t.Context(), Policy{Mode: mode, Domains: []string{"example.com"}}, dir, []string{"true"})
			if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, own)) {
				t.Errorf("%s of the workspace in mode %s: %v", own, mode, err)
			}
		}
	}
}
