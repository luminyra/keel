package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/fspath"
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

// realPath resolves the symbolic links in an absolute path. Links directly
// beneath the root, such as /tmp on macOS, are kept: the system made them,
// and rules name their paths.
func realPath(p string) string { return fspath.Real(p, true) }

// refuseUnreadable fails for a tool that would show the content of the file
// at p, or move it where it can be read, although a rule denies reading it.
func refuseUnreadable(o Options, call *keel.Call, p string) error {
	rule := call.ReadRule("")
	if rule == nil {
		return nil
	}
	abs, err := o.resolve(call, p)
	if err != nil {
		return err
	}
	if r, _ := rule(abs); r.Effect == keel.Deny {
		return fmt.Errorf("the permission rules deny reading %s", abs)
	}
	return nil
}

// readFilter tells which files a search may read.
type readFilter struct {
	rule func(string) (keel.Rule, bool)
	// named holds files the call names, which were approved with it.
	named []string
	// asked counts the files left out because rules ask first.
	asked int
	rules []string
}

// newReadFilter returns the filter for a search of root.
func newReadFilter(call *keel.Call, root string, named []string) *readFilter {
	return &readFilter{rule: call.ReadRule(root), named: named}
}

// skip reports whether the search must leave out the file at abs.
func (f *readFilter) skip(abs string) bool {
	if f.rule == nil {
		return false
	}
	r, ok := f.rule(abs)
	if !ok || r.Effect == keel.Ask && slices.Contains(f.named, abs) {
		return false
	}
	if r.Effect == keel.Ask {
		f.asked++
		if s := r.String(); !slices.Contains(f.rules, s) {
			f.rules = append(f.rules, s)
		}
	}
	return true
}

// note tells the model about files left out because of ask rules. Denied
// files go unmentioned. The note goes after the end of a line of results, or
// after a sentence.
func (f *readFilter) note() string {
	if f.asked == 0 {
		return ""
	}
	files, them := "files were", "them"
	if f.asked == 1 {
		files, them = "file was", "it"
	}
	return fmt.Sprintf("\n[%d %s not searched, because reading %s needs approval by the rules %s. To ask for it, search again with the file, or a directory such a rule covers, as the path.]\n",
		f.asked, files, them, strings.Join(f.rules, ", "))
}

// Files returns the file tools: Read, Write, Edit, Glob and Grep.
func Files(o Options) []keel.Tool {
	return []keel.Tool{Read(o), Write(o), Edit(o), Glob(o), Grep(o)}
}
