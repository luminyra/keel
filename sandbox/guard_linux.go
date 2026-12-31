package sandbox

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"weak"

	"github.com/luminyra/keel/internal/fspath"
)

// bwrap mounts a protected directory read-only, for which it must exist: one
// that is missing gets an empty placeholder until the last command that needs
// it has ended. All that use one, in any process, hold a shared lock on it.

// guard is what one command needs of placeholders.
type guard struct {
	places     []place
	info, tell *os.File // the pipe on which bwrap tells its child
}

type place struct {
	path string
	dir  *os.File
}

// guards are those of commands that were not released yet.
var guards sync.Map // weak.Pointer[exec.Cmd] to *guard

// newGuard makes the directories exist that are to be mounted read-only.
func newGuard(paths []string) (g *guard, err error) {
	g = &guard{}
	defer func() {
		if err != nil {
			g.release()
			g = nil
		}
	}()
	for _, p := range paths {
		f, err := hold(p)
		if err != nil {
			return g, err
		}
		if f != nil {
			g.places = append(g.places, place{p, f})
		}
	}
	if g.info, g.tell, err = os.Pipe(); err != nil {
		return g, fmt.Errorf("sandbox: %w", err)
	}
	return g, nil
}

// hold returns the locked placeholder at path, which it makes if nothing is
// there, or nil if there is something else.
func hold(path string) (*os.File, error) {
	fail := func(err error) error {
		return fmt.Errorf("sandbox: cannot keep commands from creating %s: %w", path, err)
	}
	for {
		err := syscall.Mkdir(path, fspath.PlaceholderMode)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			if errors.Is(err, syscall.EROFS) || errors.Is(err, fs.ErrPermission) && !ownsParent(path) {
				return nil, nil // the command cannot create it either
			}
			return nil, fail(err)
		}
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue // another command has just ended
		case err != nil:
			return nil, fail(err)
		case info.Mode()&os.ModeSymlink != 0:
			return nil, fail(errors.New("it is a symbolic link that they could replace"))
		case !placeholder(info):
			return nil, nil
		}
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fail(err)
		}
		// Where locks do not work, no one gets the lock to remove it.
		_ = flock(f, syscall.LOCK_SH)
		mine, err := f.Stat()
		if now, lerr := os.Lstat(path); err == nil && lerr == nil && os.SameFile(mine, now) {
			return f, nil
		}
		f.Close() // it was removed before the lock was there
	}
}

func placeholder(info fs.FileInfo) bool { return info.IsDir() && info.Mode()&os.ModeSticky != 0 }

// env returns what the placeholders change for commands in dir. go build
// takes the repository's state from git where it finds a .git directory, and
// fails if git says that there is none.
func (g *guard) env(dir string) []string {
	found := false
	for d := resolve(dir); ; d = filepath.Dir(d) {
		if info, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			if !placeholder(info) {
				return nil // git finds this one
			}
			found = true
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	if !found {
		return nil
	}
	return []string{"GOFLAGS=" + strings.TrimSpace(goFlags()+" -buildvcs=false")}
}

// goFlags returns the GOFLAGS that the go command would use: those of the
// environment, or those that go env -w has set.
func goFlags() string {
	if v := os.Getenv("GOFLAGS"); v != "" {
		return v
	}
	file := os.Getenv("GOENV")
	if file == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		file = filepath.Join(dir, "go", "env")
	}
	if file == "off" {
		return ""
	}
	b, _ := os.ReadFile(file)
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "GOFLAGS="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func ownsParent(path string) bool {
	info, err := os.Stat(path[:strings.LastIndexByte(path, '/')+1])
	if err != nil {
		return true
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(st.Uid) == os.Geteuid()
}

func flock(f *os.File, how int) error {
	for {
		if err := syscall.Flock(int(f.Fd()), how); err != syscall.EINTR {
			return err
		}
	}
}

// attach has cmd tell its child, and releases g when cmd is no longer used.
func (g *guard) attach(cmd *exec.Cmd) {
	cmd.ExtraFiles = []*os.File{g.tell} // descriptor 3, see bwrapArgv
	key := weak.Make(cmd)
	guards.Store(key, g)
	runtime.AddCleanup(cmd, func(key weak.Pointer[exec.Cmd]) { go releaseGuard(key) }, key)
}

func releaseGuard(key weak.Pointer[exec.Cmd]) {
	if g, ok := guards.LoadAndDelete(key); ok {
		g.(*guard).release()
	}
}

func release(cmd *exec.Cmd) { releaseGuard(weak.Make(cmd)) }

// release removes the placeholders that no other command needs, once all
// processes of this one are gone.
func (g *guard) release() {
	gone := true
	if g.info != nil {
		_ = g.tell.Close()
		gone = g.ended()
		_ = g.info.Close()
	}
	for _, p := range g.places {
		// Others that hold the lock remove it. One with content, such as
		// that of a git init outside the sandbox, stays.
		if gone && flock(p.dir, syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			_ = syscall.Rmdir(p.path)
		}
		_ = p.dir.Close()
	}
}

// ended waits until the PID namespace of the command is gone. Its first
// process ends after all others, which are killed when bwrap ends.
func (g *guard) ended() bool {
	_ = g.info.SetReadDeadline(time.Now().Add(time.Second))
	b, err := io.ReadAll(g.info)
	if err != nil {
		return false // bwrap has not told, so it still runs
	}
	if len(b) == 0 {
		return true // it did not start the command
	}
	var info struct {
		PID int `json:"child-pid"`
	}
	if json.Unmarshal(b, &info) != nil || info.PID <= 0 {
		return false
	}
	for wait := time.Millisecond; wait < 2*time.Second; wait *= 2 {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", info.PID))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return true
		}
		state := string(stat[bytes.LastIndexByte(stat, ')')+1:])
		if strings.HasPrefix(state, " Z") || strings.HasPrefix(state, " X") {
			return true
		}
		time.Sleep(wait)
	}
	return false
}
