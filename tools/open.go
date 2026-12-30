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
	"syscall"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/fspath"
)

// The permission rules are checked for the paths a tool reports in Scope.
// Until it runs, a command in the background may turn a symbolic link on
// the way elsewhere. Scope therefore notes where each path leads, and the
// tools go there, following no link.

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

// pinned returns where abs led when the call's Scope looked, or outside a
// session where it leads now.
func pinned(call *keel.Call, abs string) pin {
	if call != nil && call.State != nil {
		if v, ok := call.State.Load(pinKey{call.ID, abs}); ok {
			return v.(pin)
		}
	}
	return locate(abs)
}

// moved explains [fspath.ErrMoved] for the path p to the model.
func moved(p string, err error) error {
	if errors.Is(err, fspath.ErrMoved) {
		return fmt.Errorf("%s leads to another file than when the call was checked. Try again", p)
	}
	return err
}

// open opens the file or directory that abs led to when the call was
// checked, wherever it leads now. The errors are those of [os.Open].
func open(call *keel.Call, abs string) (*os.File, os.FileInfo, error) {
	at := pinned(call, abs)
	f, err := fspath.OpenFile(at.real)
	if err != nil {
		return nil, nil, moved(abs, err)
	}
	info, err := f.Stat()
	if err == nil {
		err = readable(call, abs, at)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// readable fails when a rule denies reading the file that abs led to. It
// goes by the paths that were noted, not by where abs leads now.
func readable(call *keel.Call, abs string, at pin) error {
	if call == nil {
		return nil
	}
	if r, _ := call.ReadRules().Match(append(scoped(call, abs, at), at.real, at.link)...); r.Effect == keel.Deny {
		return fmt.Errorf("the permission rules deny reading %s", abs)
	}
	return nil
}

// contentOf returns the content of the file at path, one that
// [fspath.Canonical] returned.
func contentOf(path string) ([]byte, error) {
	f, err := fspath.OpenFile(path)
	if err != nil {
		return nil, moved(path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return readAll(f, info)
}

// readUpTo is readAll for a file that may grow while it is read. It fails for
// one of more than limit bytes.
func readUpTo(f *os.File, info os.FileInfo, limit int64) ([]byte, error) {
	b, err := readAll(io.LimitReader(f, limit+1), info)
	if err == nil && int64(len(b)) > limit {
		return nil, fmt.Errorf("the file has more than %d bytes", limit)
	}
	return b, err
}

// readAll returns the content of the open file f.
func readAll(f io.Reader, info os.FileInfo) ([]byte, error) {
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

// writeAtomic replaces the content of the file at path with data through a
// temporary file in the same directory, which it creates if need be. path is
// one that [fspath.Canonical] returned, so a symbolic link stays a link.
func writeAtomic(path string, data []byte, mode os.FileMode) (os.FileInfo, error) {
	dir, err := fspath.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		return nil, moved(path, err)
	}
	defer dir.Close()
	name := "." + filepath.Base(path) + ".keel-" + rand.Text()[:10]
	tmp, err := dir.Create(name, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	var info os.FileInfo
	if err == nil {
		info, err = tmp.Stat()
	}
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = dir.Rename(name, filepath.Base(path))
	}
	if err != nil {
		return nil, errors.Join(err, dir.Remove(name))
	}
	return info, nil
}

// remove deletes the file at path, whose directory is one that
// [fspath.Canonical] returned. Of a symbolic link it deletes the link.
func remove(path string) error {
	dir, err := fspath.OpenDir(filepath.Dir(path))
	if err != nil {
		return moved(path, err)
	}
	defer dir.Close()
	return dir.Remove(filepath.Base(path))
}

// treeFile is a file that [walkTree] found.
type treeFile struct {
	// path is the root's path as given and rel, the slash path beneath it.
	path, rel string
	// real is where the file really is.
	real  string
	entry fs.DirEntry
	dir   *fspath.Dir
}

// open opens the file for reading. It fails if the file has become a
// symbolic link meanwhile. It is for the function that walkTree calls.
func (f *treeFile) open() (*os.File, error) { return f.dir.Open(f.entry.Name()) }

// walkTree calls fn for the files under root in lexical order, skipping
// .git directories and whatever .gitignore files exclude. It enters no
// symbolic links beneath root, even if a directory becomes one meanwhile.
// Every directory on the way to a file is open, so a deep tree can use up
// the files the process may open. full reports that directories were left
// out for that reason.
func walkTree(ctx context.Context, call *keel.Call, root string, fn func(f *treeFile)) (full bool, err error) {
	at := pinned(call, root)
	if err := readable(call, root, at); err != nil {
		return false, err
	}
	dir, err := fspath.OpenDir(at.real)
	if err != nil {
		return false, moved(root, err)
	}
	entries, err := dir.ReadDir()
	if err != nil && len(entries) == 0 {
		dir.Close()
		return false, err
	}
	w := &walker{ctx: ctx, ig: newIgnorer(root), fn: fn}
	err = w.walk(dir, entries, root, at.real, "")
	return w.full, err
}

// tooManyOpen reports whether err is that of a process or system that may
// not open more files.
func tooManyOpen(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE)
}

// fullNote tells the model that a search was cut short by [tooManyOpen].
func fullNote(full bool) string {
	if !full {
		return ""
	}
	return "\n[Not everything here was searched: the system allows no more open files, which a very deep directory uses up. Search again with a directory further down as the path.]\n"
}

type walker struct {
	ctx context.Context
	ig  *ignorer
	fn  func(f *treeFile)
	// full reports that a directory was left out, see [tooManyOpen].
	full bool
}

// walk visits an open directory, given with its path, where it really is,
// and the path beneath the root with a final slash, and closes it.
func (w *walker) walk(dir *fspath.Dir, entries []fs.DirEntry, path, real, rel string) error {
	defer dir.Close()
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
		f := &treeFile{path: join(path, name), real: join(real, name), rel: rel + name, entry: e, dir: dir}
		if w.ig.ignored(f.path, e.IsDir()) {
			continue
		}
		if !e.IsDir() {
			w.fn(f)
			continue
		}
		sub, entries, err := dir.List(name)
		w.full = w.full || tooManyOpen(err)
		if sub == nil {
			continue // unreadable directories are skipped
		}
		if err := w.walk(sub, entries, f.path, f.real, f.rel+"/"); err != nil {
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
