package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/fspath"
	"github.com/luminyra/keel/sandbox"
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
	// Sandbox is the sandbox of the shell tools, if they have one. The file
	// tools do not run in it, but Edit, Write and apply_patch refuse to
	// change what its DenyRead lists: commands could read the temporary
	// copy, and on Linux a file replaced while a command runs.
	Sandbox *sandbox.Policy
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

// scopeOf returns the permission scope of a tool touching one path.
func scopeOf(o Options, call *keel.Call, p string) (keel.Scope, error) {
	abs, err := o.resolve(call, p)
	if err != nil {
		return keel.Scope{}, err
	}
	return keel.Scope{Paths: withReal(call, abs)}, nil
}

// withReal returns abs and, when symbolic links lead elsewhere, the path
// they lead to, and that of the last link if others lead to it, so that permission rules and the working directory check
// see where the file really is. A real path inside the working directory
// is given beneath the directory as named, so that links the directory
// itself is reached through do not matter. It pins abs for the call.
func withReal(call *keel.Call, abs string) []string {
	at := locate(abs)
	if call != nil && call.State != nil {
		call.State.Store(pinKey{call.ID, abs}, at)
	}
	return scoped(call, abs, at)
}

func scoped(call *keel.Call, abs string, at pin) []string {
	paths := []string{abs}
	dir := filepath.Dir(abs)
	link := filepath.Join(familiar(dir, filepath.Dir(at.link)), filepath.Base(abs))
	for _, x := range [][2]string{{at.real, familiar(abs, at.real)}, {at.link, link}} {
		p, shown := x[0], x[1]
		if call != nil && call.Dir != "" {
			if rel, err := filepath.Rel(fspath.Canonical(call.Dir), p); err == nil && filepath.IsLocal(rel) {
				shown = filepath.Join(call.Dir, rel)
			}
		}
		if !slices.Contains(paths, shown) {
			paths = append(paths, shown)
		}
	}
	return paths
}

// familiar returns the path real, to which p leads, by the names people use
// for directories beneath the root that are links, such as /tmp for
// /private/tmp on macOS: the system made them, and rules name their paths.
// It goes by the text of real alone. Looking at the disk again could show
// another file.
func familiar(p, real string) string {
	for _, l := range topLinks() {
		rest, ok := beneath(real, l.target)
		if _, as := beneath(p, l.target); !ok || as {
			continue
		}
		if _, given := beneath(p, l.name); given || strings.HasPrefix(l.target, "/private/") {
			return l.name + rest
		}
	}
	return real
}

// beneath returns what path has after the directory dir.
func beneath(path, dir string) (rest string, ok bool) {
	rest, ok = strings.CutPrefix(path, dir)
	return rest, ok && (rest == "" || rest[0] == filepath.Separator)
}

type topLink struct{ name, target string }

// topLinks returns the symbolic links in the root directory, which only
// the system's administrator can change.
var topLinks = sync.OnceValue(func() (out []topLink) {
	entries, _ := os.ReadDir("/")
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			name := "/" + e.Name()
			out = append(out, topLink{name, fspath.Canonical(name)})
		}
	}
	return out
})

// scopeOfEdit is scopeOf for a tool that changes the file at p, with create
// only if it does not exist.
func scopeOfEdit(o Options, call *keel.Call, p string, create bool) (keel.Scope, error) {
	sc, err := scopeOf(o, call, p)
	if err == nil {
		err = refuseEdit(o, call, sc.Paths[0], create)
	}
	return sc, err
}

// refuseEdit fails when a rule denies reading the file at abs, as the
// result, or an error, would tell what is in it. The error is the same if
// there is no such file, unless the tool would create it. It also fails for
// files that the sandbox hides from commands.
func refuseEdit(o Options, call *keel.Call, abs string, create bool) error {
	at, _ := pinned(call, abs)
	if _, err := os.Lstat(at.real); !create || !errors.Is(err, os.ErrNotExist) {
		if err := readable(call, abs, at.real); err != nil {
			return err
		}
	}
	if o.Sandbox == nil {
		return nil
	}
	for _, p := range []string{at.real, at.link} {
		hidden, err := o.Sandbox.Hides(o.baseDir(call), p)
		if err != nil {
			return err
		}
		if hidden {
			return fmt.Errorf("the sandbox's deny_read covers %s, so keel does not change it", abs)
		}
	}
	return nil
}

// readFilter tells which files a search may read.
type readFilter struct {
	rule func(string) (keel.Rule, bool)
	// named holds files the call names, which were approved with it.
	named []string
	// linked reports that the root was named by a path with links beyond
	// those to the working directory, for which other rules may hold.
	linked bool
	// asked counts the files left out because rules ask first.
	asked int
	rules []string
}

// newReadFilter returns the filter for a search of root.
func newReadFilter(call *keel.Call, root string, named []string) *readFilter {
	at, _ := pinned(call, root)
	f := &readFilter{rule: call.ReadRule(root), named: named}
	f.linked = f.rule != nil && (len(named) > 0 || len(scoped(call, root, at)) > 1)
	return f
}

// skip reports whether the search must leave out the file at one of the
// paths, the first being the one to show.
func (f *readFilter) skip(paths ...string) bool {
	if f.rule == nil {
		return false
	}
	var asks keel.Rule
	for _, p := range paths {
		switch r, _ := f.rule(p); {
		case r.Effect == keel.Deny:
			return true
		case r.Effect == keel.Ask && !slices.Contains(f.named, paths[0]):
			asks = r
		}
	}
	if asks.Effect == "" {
		return false
	}
	f.asked++
	if s := asks.String(); !slices.Contains(f.rules, s) {
		f.rules = append(f.rules, s)
	}
	return true
}

// skipFile is skip for a file of a tree.
func (f *readFilter) skipFile(t *treeFile) bool {
	if f.rule == nil {
		return false
	}
	if f.linked {
		return f.skip(t.path, t.real)
	}
	return f.skip(t.real)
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
