//go:build !darwin && !linux

package fspath

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Dir is an open directory. Its methods take the name of something in it
// and do not follow symbolic links.
type Dir struct{ root *os.Root }

func openRoot(root string) (*Dir, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	return &Dir{r}, nil
}

// openDir returns nil, as the system does not tell where a directory is.
func openDir(string) (*Dir, error) { return nil, nil }

// Close closes the directory.
func (d *Dir) Close() error { return d.root.Close() }

func (d *Dir) moved(name string) error {
	return &fs.PathError{Op: "open", Path: filepath.Join(d.root.Name(), name), Err: ErrMoved}
}

// Sub opens a directory in d.
func (d *Dir) Sub(name string) (*Dir, error) {
	at, err := d.root.Lstat(name)
	switch {
	case err != nil:
		return nil, err
	case at.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0:
		return nil, d.moved(name)
	case !at.IsDir():
		return nil, &fs.PathError{Op: "open", Path: filepath.Join(d.root.Name(), name), Err: syscall.ENOTDIR}
	}
	r, err := d.root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if info, err := r.Stat("."); err != nil || !os.SameFile(at, info) {
		r.Close()
		return nil, d.moved(name)
	}
	return &Dir{r}, nil
}

// List is Sub and ReadDir in one. If the directory opens but cannot be read
// to the end, List returns it and what it read along with the error.
func (d *Dir) List(name string) (*Dir, []os.DirEntry, error) {
	sub, err := d.Sub(name)
	if err != nil {
		return nil, nil, err
	}
	entries, err := sub.ReadDir()
	return sub, entries, err
}

func (d *Dir) open(name string, flag int, perm os.FileMode) (*os.File, error) {
	f, err := d.root.OpenFile(name, flag, perm)
	if err != nil || flag&os.O_EXCL != 0 {
		return f, err
	}
	// Root follows links within the directory.
	info, err := f.Stat()
	if err == nil {
		if at, e := d.root.Lstat(name); e != nil || !os.SameFile(at, info) {
			err = d.moved(name)
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Mkdir creates a directory.
func (d *Dir) Mkdir(name string, perm os.FileMode) error { return d.root.Mkdir(name, perm) }

// Rename renames a file, replacing the one that has the name.
func (d *Dir) Rename(from, to string) error { return d.root.Rename(from, to) }

// Remove deletes a file, or a symbolic link itself.
func (d *Dir) Remove(name string) error { return d.root.Remove(name) }
