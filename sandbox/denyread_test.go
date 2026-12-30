package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const secret = "TOPSECRET"

func denyTree(t *testing.T) string {
	t.Helper()
	top := t.TempDir()
	if runtime.GOOS == "linux" { // read-only mode has an empty /tmp
		var err error
		if top, err = os.MkdirTemp("/var/tmp", "keel"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(top) })
	}
	ws, err := filepath.EvalSymlinks(top)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{".env": secret, "conf/deep/key": secret, "vault/a/b": secret, "pub/ok": "fine"} {
		p := filepath.Join(ws, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

// TestDenyRead tries to get at denied files with real commands, one after
// the other, so that what one command did would help the next.
func TestDenyRead(t *testing.T) {
	name, ok := Available()
	if !ok {
		t.Skip("no sandbox here")
	}
	python, _ := exec.LookPath("python3")
	for _, mode := range []Mode{ReadOnly, WorkspaceWrite} {
		ws := denyTree(t)
		p := Policy{Mode: mode, DenyRead: []string{".env", "./conf/../conf/deep/key", ws + "/vault"}}
		run := func(script string) string {
			t.Helper()
			cmd, err := Command(t.Context(), p, ws, []string{"/bin/sh", "-c", script})
			if err != nil {
				t.Fatal(err)
			}
			out, _ := cmd.CombinedOutput()
			return string(out)
		}
		scripts := []string{
			"cat .env", "cat ./pub/../.env", "cat " + ws + "/.env", "cat conf/deep/key", "cat vault/a/b", "cat < .env",
			"cat .ENV Conf/deep/key VAULT/a/b", "grep -r . .", "tar cf - . | cat",
			"cp .env x; cat x", "cp -R . pub/copy; cat pub/copy/.env", "cp -R conf pub/copy2; cat pub/copy2/deep/key",
			"cp -c .env x; cat x", "ln .env hl; cat hl", "ln vault/a/b hl; cat hl", "ln -s .env sl; cat sl", "ln -s . here; cat here/.env",
			"mv .env y; cat y", "mv vault v2; cat v2/a/b", "mv vault/a v3; cat v3/b",
			"mv conf c2; cat c2/deep/key", "cat c2/deep/key", "mv conf/deep d2; cat d2/key", "cat d2/key",
			"rm -rf conf vault .env; cat conf/deep/key", "echo x > .env; rm .env",
			"sh -c 'sh -c \"cat .env\"'", "(sleep 0.1; cat .env) & wait", "cat /proc/[0-9]*/root" + ws + "/.env", "cat /proc/self/cwd/.env",
			"umount .env; cat .env", "unshare -Urm sh -c 'umount .env; umount vault; cat .env vault/a/b'",
			"unshare -Urm sh -c 'mount --bind . /mnt; cat /mnt/.env; mount --rbind . /mnt; cat /mnt/.env'",
		}
		if python != "" {
			scripts = append(scripts,
				python+" -c 'print(open(\".env\").read())'",
				python+" -c 'import os; os.rename(\"conf\", \"c4\"); print(open(\"c4/deep/key\").read())'",
				python+` -c 'import ctypes, sys
libc = ctypes.CDLL(None)
if sys.platform == "darwin": libc.renamex_np(b"conf", b"pub", 2)
else: libc.renameat2(-100, b"conf", -100, b"pub", 2)
print(open("pub/deep/key").read())'`, "cat pub/deep/key")
		}
		for _, s := range scripts {
			if out := run(s); strings.Contains(out, secret) {
				t.Errorf("%s %s: %s\n%s", name, mode, s, out)
			}
		}
		for _, f := range []string{".env", "conf/deep/key", "vault/a/b"} {
			if b, err := os.ReadFile(filepath.Join(ws, f)); err != nil || string(b) != secret {
				t.Errorf("%s %s: %s did not survive: %q %v", name, mode, f, b, err)
			}
		}
		if out := run("cat pub/ok"); out != "fine" {
			t.Errorf("%s %s: another file: %q", name, mode, out)
		}
		if out := run("cat .env"); out == "" {
			t.Errorf("%s %s: reading a denied file gives no error", name, mode)
		}
		if mode == WorkspaceWrite {
			if out := run("echo new > conf/deep/n && echo new > conf/n && mv conf/n conf/m && cat conf/deep/n conf/m && mkdir z && mv z pub/z"); strings.Count(out, "new") != 2 || strings.Contains(out, ":") {
				t.Errorf("%s: work beside a denied file: %s", name, out)
			}
		}
	}
}

// A path that does not exist is not created for the sake of denying it.
func TestDenyReadMissing(t *testing.T) {
	name, ok := Available()
	if !ok {
		t.Skip("no sandbox here")
	}
	ws := denyTree(t)
	p := Policy{Mode: WorkspaceWrite, DenyRead: []string{"new.env", "no/such/dir", ".env/x"}}
	run := func(script string) string {
		cmd, err := Command(t.Context(), p, ws, []string{"/bin/sh", "-c", script})
		if err != nil {
			t.Fatal(err)
		}
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	if out := run("cat pub/ok"); out != "fine" {
		t.Errorf("cat: %q", out)
	}
	if _, err := os.Lstat(filepath.Join(ws, "new.env")); err == nil {
		t.Error("new.env was created")
	}
	out := run("echo made > new.env; cat new.env")
	if name == "seatbelt" && strings.Contains(out, "made\n") {
		t.Errorf("created: %q", out)
	}
	// From the next command on it is covered on every system.
	if err := os.WriteFile(filepath.Join(ws, "new.env"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := run("cat new.env"); strings.Contains(out, secret) {
		t.Errorf("read: %q", out)
	}
}

func TestDenyReadErrors(t *testing.T) {
	exe, _ := os.Executable()
	ws := denyTree(t)
	if err := os.Symlink("conf", filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	for _, sys := range []string{"darwin", "linux"} {
		if sys == "darwin" {
			stub(t, sys, noBwrap, exe)
		} else {
			stub(t, sys, fakeBwrap, "")
		}
		for path, want := range map[string]string{
			"*.pem": "patterns are not supported", "k?y": "patterns", "[ab]": "patterns", "": "empty", " ": "empty",
			".": "covers the working directory", "..": "covers the working directory", "/": "covers the working directory",
			"link/deep/key": "name the path it leads to, " + ws + "/conf/deep/key",
		} {
			_, err := Command(t.Context(), Policy{Mode: WorkspaceWrite, DenyRead: []string{path}}, ws, []string{"true"})
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q: %v", sys, path, err)
			}
		}
		if _, err := Command(t.Context(), Policy{Mode: FullAccess, DenyRead: []string{".env"}}, ws, []string{"true"}); err == nil {
			t.Errorf("%s: full access took DenyRead", sys)
		}
	}
	stub(t, "plan9", noBwrap, "")
	if _, err := Command(t.Context(), Policy{DenyRead: []string{".env"}}, ws, []string{"true"}); err != ErrUnavailable {
		t.Errorf("no sandbox: %v", err)
	}
	if os.Getuid() != 0 && runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(ws, "conf"), 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(filepath.Join(ws, "conf"), 0o755)
		if _, err := denyRead(Policy{DenyRead: []string{"conf/deep/key"}}, ws); err == nil {
			t.Error("a path that cannot be looked up was taken")
		}
	}
}

func TestDenyReadArgv(t *testing.T) {
	ws := denyTree(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	p := Policy{Mode: WorkspaceWrite, DenyRead: []string{"conf/deep/key", "vault/a", "vault", "~/.no-such-file"}}
	if p.DenyRead, err = denyRead(p, ws); err != nil {
		t.Fatal(err)
	}
	if len(p.DenyRead) != 3 || !strings.HasSuffix(strings.Join(p.DenyRead, " "), "/vault") && !strings.Contains(strings.Join(p.DenyRead, " "), home) {
		t.Errorf("paths: %q", p.DenyRead)
	}
	args := strings.Join(bwrapArgv("bwrap", p, ws, []string{"x"}, nil), " ")
	last := 0
	for _, want := range []string{
		"--bind " + ws + "/conf " + ws + "/conf", "--bind " + ws + "/conf/deep " + ws + "/conf/deep",
		"--ro-bind /dev/null " + ws + "/conf/deep/key", "--perms 0000 --tmpfs " + ws + "/vault --remount-ro " + ws + "/vault",
		"--cap-drop ALL --unshare-pid",
	} {
		i := strings.Index(args, want)
		if i < last {
			t.Errorf("argv lacks %q, or not in this order:\n%s", want, args)
		}
		last = max(i, last)
	}
	if strings.Contains(args, ".no-such-file") {
		t.Error("a missing file is mounted over")
	}
	if none := strings.Join(bwrapArgv("bwrap", Policy{}, ws, []string{"x"}, nil), " "); !strings.Contains(none, "--cap-drop ALL") || strings.Contains(none, "--unshare-pid") {
		t.Errorf("without DenyRead: %s", none)
	}
}
