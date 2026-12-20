package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luminyra/keel"
)

// Options configures the file tools.
type Options struct {
	// Dir is the directory relative paths resolve against. Empty uses the
	// agent's working directory (keel.Call.Dir), or the process's.
	Dir string
	// Checkpoints, when not nil, keeps the contents of every file Write,
	// Edit and apply_patch change, so that [Checkpoints.Restore] can undo
	// the changes.
	Checkpoints *Checkpoints
}

// baseDir returns the directory relative paths of call resolve against.
func (o Options) baseDir(call *keel.Call) string {
	switch {
	case o.Dir != "":
		return o.Dir
	case call != nil && call.Dir != "":
		return call.Dir
	}
	wd, err := os.Getwd()
	if err != nil {
		return "/"
	}
	return wd
}

// resolve turns a path argument into an absolute, cleaned path. "~/" names
// the home directory.
func (o Options) resolve(call *keel.Call, p string) (string, error) {
	if p == "" {
		return "", errors.New("the path is empty")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[1:])
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(o.baseDir(call), p)
	}
	return filepath.Clean(p), nil
}

// readKey is the keel.State key under which a file's last read is kept.
type readKey string

// readRecord is what the session knows about a file it read.
type readRecord struct {
	mod  time.Time
	size int64
	// full reports that the whole file was read.
	full bool
}

// remember records that path was read, with its current size and time.
func remember(call *keel.Call, path string, info os.FileInfo, full bool) {
	if call == nil || call.State == nil || info == nil {
		return
	}
	call.State.Store(readKey(path), readRecord{mod: info.ModTime(), size: info.Size(), full: full})
}

// recall returns the last read of path, if any. ok is true when the
// session has no state to track reads with, so that tools still work
// outside a session.
func recall(call *keel.Call, path string) (rec readRecord, tracked, ok bool) {
	if call == nil || call.State == nil {
		return readRecord{}, false, true
	}
	v, found := call.State.Load(readKey(path))
	if !found {
		return readRecord{}, true, false
	}
	return v.(readRecord), true, true
}

// changed reports whether the file differs from the read record.
func (r readRecord) changed(info os.FileInfo) bool {
	return !info.ModTime().Equal(r.mod) || info.Size() != r.size
}

// writeAtomic replaces path's content with data through a temporary file
// in the same directory, keeping mode. A symbolic link stays a link: the
// file it leads to is replaced.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".keel-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// scopeOf returns the permission scope of a tool touching one path.
func scopeOf(o Options, call *keel.Call, p string) (keel.Scope, error) {
	abs, err := o.resolve(call, p)
	if err != nil {
		return keel.Scope{}, err
	}
	return keel.Scope{Paths: withReal(call, abs)}, nil
}

// withReal returns abs and, when symbolic links lead elsewhere, the path
// they lead to, so that permission rules and the working directory check
// see where the file really is. A real path inside the working directory
// is given beneath the directory as named, so that links the directory
// itself is reached through do not matter.
func withReal(call *keel.Call, abs string) []string {
	real := realPath(abs)
	if call != nil && call.Dir != "" {
		if rel, err := filepath.Rel(realPath(call.Dir), real); err == nil && filepath.IsLocal(rel) {
			real = filepath.Join(call.Dir, rel)
		}
	}
	if real == abs {
		return []string{abs}
	}
	return []string{abs, real}
}

// realPath resolves the symbolic links in an absolute path, including a
// dangling last one, and keeps the part that does not exist as it is.
// Links directly beneath the root, such as /tmp on macOS, are kept: the
// system made them, and rules name their paths.
func realPath(p string) string {
	for range 40 {
		next, done := realStep(p)
		if done {
			return next
		}
		p = next
	}
	return p
}

// realStep resolves the first symbolic link of p. done reports that p has
// none left.
func realStep(p string) (string, bool) {
	segs := strings.Split(strings.TrimPrefix(filepath.Clean(p), string(filepath.Separator)), string(filepath.Separator))
	cur := string(filepath.Separator)
	for i, seg := range segs {
		if seg == "" {
			continue
		}
		next := filepath.Join(cur, seg)
		info, err := os.Lstat(next)
		if err != nil {
			return filepath.Join(append([]string{next}, segs[i+1:]...)...), true
		}
		if info.Mode()&os.ModeSymlink != 0 && cur != string(filepath.Separator) {
			target, err := os.Readlink(next)
			if err != nil {
				return p, true
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(cur, target)
			}
			return filepath.Join(append([]string{target}, segs[i+1:]...)...), false
		}
		cur = next
	}
	return cur, true
}

// Files returns the file tools: Read, Write, Edit, Glob and Grep.
func Files(o Options) []keel.Tool {
	return []keel.Tool{Read(o), Write(o), Edit(o), Glob(o), Grep(o)}
}
