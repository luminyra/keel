// Package sandbox runs commands under the operating system's sandbox, so
// that a command an agent runs can read the machine but write only to its
// workspace, and reach the network only when allowed: not at all, only
// the domains a filtering proxy lets through, or fully.
//
// On macOS it uses Seatbelt through /usr/bin/sandbox-exec with a
// deny-by-default profile modeled on the one Codex ships. On Linux it uses
// bubblewrap (bwrap), which must be on PATH. Elsewhere, and where neither is
// installed, [Command] fails with [ErrUnavailable] unless the policy grants
// full access.
//
// A sandbox limits what a command can do to the machine; it does not make a
// command's output trustworthy. Reads are not restricted: keep secrets out of
// reach some other way, for example by running the agent as its own user or
// in a container.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// Mode is how much a sandboxed command may write.
type Mode string

// The sandbox modes.
const (
	// ReadOnly allows reading everywhere and writing nowhere except to
	// /dev/null and terminals. It is the zero Policy's mode.
	ReadOnly Mode = "read-only"
	// WorkspaceWrite also allows writing beneath the working directory,
	// the extra writable roots and the temporary directories. The .git
	// and .keel directories directly beneath a writable root stay
	// read-only: hooks, git configuration and keel's project configuration
	// would otherwise let a command run programs outside the sandbox later.
	WorkspaceWrite Mode = "workspace-write"
	// FullAccess runs the command without a sandbox.
	FullAccess Mode = "full-access"
)

// ParseMode checks a mode name. The empty string is [ReadOnly].
func ParseMode(s string) (Mode, error) {
	switch m := Mode(s); m {
	case ReadOnly, WorkspaceWrite, FullAccess:
		return m, nil
	case "":
		return ReadOnly, nil
	}
	return "", fmt.Errorf("sandbox: unknown mode %q", s)
}

// Policy says what a sandboxed command may do.
type Policy struct {
	// Mode is how much the command may write. Empty is [ReadOnly].
	Mode Mode
	// Writable lists further directories the command may write to in
	// [WorkspaceWrite] mode.
	Writable []string
	// Network allows network access.
	Network bool
	// Domains, when Network is false, lets commands reach these hosts
	// through a filtering HTTP proxy that keel runs: exact names, or
	// "*.example.com" for the names beneath example.com. Commands find the
	// proxy in HTTP_PROXY, HTTPS_PROXY and ALL_PROXY, so only clients that
	// honor them get through; everything else stays offline. On Linux the
	// proxy is reached through socat, which must be on PATH.
	Domains []string
}

// ErrUnavailable is returned by [Command] when the system has no sandbox
// mechanism keel supports.
var ErrUnavailable = errors.New("sandbox: no sandbox mechanism on this system (needs macOS sandbox-exec or Linux bwrap)")

// Hooks for tests.
var (
	goos         = runtime.GOOS
	lookPath     = exec.LookPath
	seatbeltPath = "/usr/bin/sandbox-exec"
	tempDir      = os.TempDir
	probe        = probeBwrap
)

var (
	probeMu   sync.Mutex
	probeSeen = map[string]bool{}
)

// probeBwrap reports whether bwrap at path can create a sandbox here; it
// cannot where unprivileged user namespaces are disabled. The answer is
// cached per path.
func probeBwrap(path string) bool {
	probeMu.Lock()
	defer probeMu.Unlock()
	ok, seen := probeSeen[path]
	if !seen {
		ok = exec.Command(path, "--ro-bind", "/", "/", "--dev", "/dev", "--", "true").Run() == nil
		probeSeen[path] = ok
	}
	return ok
}

// Available reports the sandbox mechanism of this system: "seatbelt" on
// macOS, "bubblewrap" on Linux with a bwrap that works, which needs
// unprivileged user namespaces or a setuid bwrap.
func Available() (name string, ok bool) {
	switch goos {
	case "darwin":
		if _, err := os.Stat(seatbeltPath); err == nil {
			return "seatbelt", true
		}
	case "linux":
		if path, err := lookPath("bwrap"); err == nil && probe(path) {
			return "bubblewrap", true
		}
	}
	return "", false
}

// Command returns a command that runs argv in dir under policy p. Like
// [exec.CommandContext], the command is killed when ctx is done; callers may
// replace its Cancel function, for example to kill a process group.
func Command(ctx context.Context, p Policy, dir string, argv []string) (*exec.Cmd, error) {
	if len(argv) == 0 {
		return nil, errors.New("sandbox: empty command")
	}
	mode, err := ParseMode(string(p.Mode))
	if err != nil {
		return nil, err
	}
	p.Mode = mode
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("sandbox: working directory: %w", err)
	}
	full := argv
	var env []string
	if mode != FullAccess {
		name, ok := Available()
		if !ok {
			return nil, ErrUnavailable
		}
		var px *proxy
		if !p.Network && len(p.Domains) > 0 {
			if px, err = proxyFor(p.Domains); err != nil {
				return nil, err
			}
		}
		switch name {
		case "seatbelt":
			port := 0
			if px != nil {
				port = px.port()
				env = proxyEnv(port)
			}
			full = seatbeltArgv(p, abs, argv, port)
		default:
			bwrap, _ := lookPath("bwrap")
			var br *bridge
			if px != nil {
				socat, err := lookPath("socat")
				if err != nil {
					return nil, errNoBridge
				}
				br = &bridge{socat: socat, sock: px.sock}
				env = proxyEnv(proxyPort)
			}
			full = bwrapArgv(bwrap, p, abs, argv, br)
		}
	}
	cmd := exec.CommandContext(ctx, full[0], full[1:]...)
	cmd.Dir = abs
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd, nil
}

// bridge carries TCP connections to the proxy port inside a Linux sandbox
// to the proxy's Unix socket outside it.
type bridge struct {
	socat string
	sock  string
}

// resolve returns the absolute, symlink-free form of a path, or its cleaned
// absolute form when it does not exist.
func resolve(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

// roots returns the writable roots of p: the workspace roots, whose
// protected directories stay read-only, and the temporary directories.
func roots(p Policy, dir string) (workspace, temp []string) {
	if p.Mode != WorkspaceWrite {
		return nil, nil
	}
	add := func(list []string, d string) []string {
		d = resolve(d)
		if d == "" || slices.Contains(workspace, d) || slices.Contains(temp, d) {
			return list
		}
		return append(list, d)
	}
	workspace = add(workspace, dir)
	for _, w := range p.Writable {
		workspace = add(workspace, w)
	}
	temp = add(temp, tempDir())
	temp = add(temp, "/tmp")
	return workspace, temp
}

// protectedDirs stay read-only beneath every workspace root.
var protectedDirs = []string{".git", ".keel"}

// seatbeltBase is the start of every Seatbelt profile: deny by default,
// allow processes, reading and the devices shells need.
const seatbeltBase = `(version 1)
(deny default)
(allow process-exec)
(allow process-fork)
(allow signal (target same-sandbox))
(allow process-info* (target same-sandbox))
(allow sysctl-read)
(allow file-read*)
(allow file-write-data file-ioctl
  (require-all (literal "/dev/null") (vnode-type CHARACTER-DEVICE)))
(allow file-read* file-write* file-ioctl (literal "/dev/ptmx") (literal "/dev/tty"))
(allow pseudo-tty)
(allow file-ioctl (regex #"^/dev/ttys[0-9]+"))
(allow mach-lookup
  (global-name "com.apple.system.opendirectoryd.libinfo")
  (global-name "com.apple.PowerManagement.control"))
(allow ipc-posix-sem)
(allow user-preference-read)
`

// seatbeltNetwork is added when the policy allows the network.
const seatbeltNetwork = `(allow network-outbound)
(allow network-inbound)
(allow system-socket)
(allow mach-lookup
  (global-name "com.apple.bsd.dirhelper")
  (global-name "com.apple.system.opendirectoryd.membership")
  (global-name "com.apple.SecurityServer")
  (global-name "com.apple.networkd")
  (global-name "com.apple.ocspd")
  (global-name "com.apple.trustd.agent")
  (global-name "com.apple.dnssd.service")
  (global-name "com.apple.SystemConfiguration.DNSConfiguration")
  (global-name "com.apple.SystemConfiguration.configd"))
`

// seatbeltProfile returns the profile for p and the -D parameters that
// carry its paths. A nonzero proxyPort allows connections to the
// filtering proxy on that loopback port and nothing else on the network.
func seatbeltProfile(p Policy, dir string, proxyPort int) (profile string, params []string) {
	var b strings.Builder
	b.WriteString(seatbeltBase)
	workspace, temp := roots(p, dir)
	for i, root := range workspace {
		key := fmt.Sprintf("WRITABLE_ROOT_%d", i)
		params = append(params, key+"="+root)
		fmt.Fprintf(&b, "(allow file-write* (subpath (param %q)))\n", key)
	}
	for i, root := range temp {
		key := fmt.Sprintf("TEMP_ROOT_%d", i)
		params = append(params, key+"="+root)
		fmt.Fprintf(&b, "(allow file-write* (subpath (param %q)))\n", key)
	}
	if p.Network {
		b.WriteString(seatbeltNetwork)
	} else if proxyPort > 0 {
		fmt.Fprintf(&b, "(allow network-outbound (remote ip \"localhost:%d\"))\n", proxyPort)
	}
	// The last matching rule wins, so these denials hold even when a
	// workspace lies inside a temporary directory.
	for i, root := range workspace {
		for _, name := range protectedDirs {
			key := fmt.Sprintf("WRITABLE_ROOT_%d_%s", i, strings.ToUpper(name[1:]))
			params = append(params, key+"="+filepath.Join(root, name))
			fmt.Fprintf(&b, "(deny file-write* (subpath (param %q)))\n", key)
		}
	}
	return b.String(), params
}

func seatbeltArgv(p Policy, dir string, argv []string, proxyPort int) []string {
	profile, params := seatbeltProfile(p, dir, proxyPort)
	out := []string{seatbeltPath, "-p", profile}
	for _, d := range params {
		out = append(out, "-D", d)
	}
	return append(append(out, "--"), argv...)
}

// bridgeScript starts socat as the proxy inside the sandbox's network
// namespace, waits until it listens, and runs the command. $1 is socat,
// $2 the proxy's Unix socket; the command follows.
const bridgeScript = `socat=$1 sock=$2; shift 2
"$socat" TCP-LISTEN:%[1]d,bind=127.0.0.1,fork,reuseaddr UNIX-CONNECT:"$sock" </dev/null >/dev/null 2>&1 &
i=0
while [ $i -lt 200 ] && ! "$socat" -u OPEN:/dev/null TCP:127.0.0.1:%[1]d 2>/dev/null; do i=$((i+1)); sleep 0.01; done
exec "$@"`

func bwrapArgv(bwrap string, p Policy, dir string, argv []string, br *bridge) []string {
	out := []string{bwrap, "--new-session", "--die-with-parent", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc"}
	workspace, temp := roots(p, dir)
	if len(temp) == 0 {
		out = append(out, "--tmpfs", "/tmp")
	}
	for _, root := range append(slices.Clone(temp), workspace...) {
		out = append(out, "--bind", root, root)
	}
	for _, root := range workspace {
		for _, name := range protectedDirs {
			d := filepath.Join(root, name)
			if _, err := os.Stat(d); err == nil {
				out = append(out, "--ro-bind", d, d)
			}
		}
	}
	if !p.Network {
		out = append(out, "--unshare-net")
	}
	if br != nil && !p.Network {
		// A PID namespace ends the bridge with the command.
		out = append(out, "--unshare-pid", "--bind", br.sock, br.sock, "--chdir", dir, "--",
			"/bin/sh", "-c", fmt.Sprintf(bridgeScript, proxyPort), "keel-sandbox", br.socat, br.sock)
		return append(out, argv...)
	}
	out = append(out, "--chdir", dir, "--")
	return append(out, argv...)
}
