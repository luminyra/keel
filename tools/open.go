package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/fspath"
)

// The permission rules are checked for the paths a tool reports in Scope.
// Until it runs, a command in the background may turn a symbolic link on
// the way elsewhere. Scope therefore notes where each path leads, and the
// tools use a file only if the one they opened is there.

// pinKey is the keel.State key of where a call's path leads.
type pinKey struct{ call, path string }

// pin is where a path leads.
type pin struct {
	// real is the file, link the path itself without following a link that
	// it is.
	real, link string
}

func locate(abs string) pin {
	link := abs
	if dir := filepath.Dir(abs); dir != abs {
		link = filepath.Join(fspath.Canonical(dir), filepath.Base(abs))
	}
	// Both follow from one look at the directory.
	return pin{real: fspath.Canonical(link), link: link}
}

// pinned returns where abs led when the call's Scope looked. checked is
// false when it did not, as in calls approved in another process; abs is
// then looked up now.
func pinned(call *keel.Call, abs string) (at pin, checked bool) {
	if call != nil && call.State != nil {
		if v, ok := call.State.Load(pinKey{call.ID, abs}); ok {
			return v.(pin), true
		}
	}
	return locate(abs), false
}

func movedError(p string) error {
	return fmt.Errorf("%s leads to another file than when the call was checked. Try again", p)
}

// open opens the file or directory at abs for reading, if it is the one
// that was checked. The errors are those of [os.Open].
func open(call *keel.Call, abs string) (*os.File, os.FileInfo, error) {
	at, checked := pinned(call, abs)
	f, err := fspath.Open(abs)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !fspath.IsAt(f, at.real) {
		err = movedError(abs)
	}
	if err == nil && !checked {
		err = readable(call, abs, at.real)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// readable fails when a rule denies reading one of the paths.
func readable(call *keel.Call, paths ...string) error {
	if call == nil {
		return nil
	}
	rule := call.ReadRule("")
	if rule == nil {
		return nil
	}
	for _, p := range paths {
		if r, _ := rule(p); r.Effect == keel.Deny {
			return fmt.Errorf("the permission rules deny reading %s", paths[0])
		}
	}
	return nil
}

// readAll returns the content of the open file f.
func readAll(f *os.File, info os.FileInfo) ([]byte, error) {
	b := make([]byte, 0, info.Size()+1)
	for {
		n, err := f.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if err == io.EOF {
			return b, nil
		}
		if err != nil {
			return nil, err
		}
		if len(b) == cap(b) {
			b = append(b, 0)[:len(b)]
		}
	}
}

// openDir opens the directory at dir, a path that [fspath.Canonical]
// returned, to change files in it.
func openDir(dir string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	f, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, err
	}
	defer f.Close()
	if !fspath.IsAt(f, dir) {
		root.Close()
		return nil, movedError(dir)
	}
	return root, nil
}

// writeAtomic replaces the content of the file at path with data through a
// temporary file in the same directory. path is one that [fspath.Canonical]
// returned, so a symbolic link stays a link.
func writeAtomic(path string, data []byte, mode os.FileMode) (os.FileInfo, error) {
	root, err := openDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := "." + filepath.Base(path) + ".keel-" + rand.Text()[:10]
	tmp, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	defer root.Remove(name)
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	var info os.FileInfo
	if err == nil {
		info, err = tmp.Stat()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return nil, err
	}
	return info, root.Rename(name, filepath.Base(path))
}

// remove deletes the file at path, whose directory is one that
// [fspath.Canonical] returned. Of a symbolic link it deletes the link.
func remove(path string) error {
	root, err := openDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Remove(filepath.Base(path))
}

// treeFile is a file that [walkTree] found.
type treeFile struct {
	// path is the root's path as given and rel, the slash path beneath it.
	path, rel string
	// real is where the file really is.
	real  string
	entry fs.DirEntry
}

// open opens the file for reading. It fails if the file, or a directory
// above, has become a symbolic link meanwhile.
func (f *treeFile) open() (*os.File, error) { return openAt(f.path, f.real) }

func openAt(path, real string) (*os.File, error) {
	f, err := fspath.Open(path)
	if err == nil && !fspath.IsAt(f, real) {
		f.Close()
		return nil, movedError(path)
	}
	return f, err
}

// walkTree calls fn for the files under root in lexical order, skipping
// .git directories and whatever .gitignore files exclude. It enters no
// symbolic links beneath root, even if a directory becomes one meanwhile.
func walkTree(ctx context.Context, call *keel.Call, root string, fn func(f *treeFile)) error {
	at, _ := pinned(call, root)
	dir, _, err := open(call, root)
	if err != nil {
		return err
	}
	w := &walker{ctx: ctx, ig: newIgnorer(root), fn: fn}
	return w.walk(dir, root, at.real, "")
}

type walker struct {
	ctx context.Context
	ig  *ignorer
	fn  func(f *treeFile)
}

// walk visits an open directory, given with its path, where it really is,
// and the path beneath the root with a final slash, and closes it.
func (w *walker) walk(dir *os.File, path, real, rel string) error {
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil && len(entries) == 0 && rel == "" {
		return err
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	w.ig.load(path)
	for _, e := range entries {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		name := e.Name()
		if e.IsDir() && name == ".git" {
			continue
		}
		f := &treeFile{path: join(path, name), real: join(real, name), rel: rel + name, entry: e}
		if w.ig.ignored(f.path, e.IsDir()) {
			continue
		}
		if !e.IsDir() {
			w.fn(f)
			continue
		}
		sub, err := f.open()
		if err != nil {
			continue // unreadable directories are skipped
		}
		if err := w.walk(sub, f.path, f.real, f.rel+"/"); err != nil {
			return err
		}
	}
	return nil
}

func join(dir, name string) string {
	if strings.HasSuffix(dir, string(filepath.Separator)) {
		return dir + name
	}
	return dir + string(filepath.Separator) + name
}
