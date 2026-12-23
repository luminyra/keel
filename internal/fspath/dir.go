package fspath

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrMoved is returned when a path that [Canonical] returned has a symbolic
// link in it by now, so that it leads elsewhere.
var ErrMoved = errors.New("the path leads elsewhere by now")

// OpenDir opens the directory at path, a path that [Canonical] returned. It
// fails with [ErrMoved] if a part of it has become a symbolic link. From
// then on the directory stays the same one, whatever becomes of the path.
//
// Files are to be opened through their directory: unlike a file, it has no
// hard links, so there is one answer to where it is.
func OpenDir(path string) (*Dir, error) {
	d, err := openDir(path)
	if err != nil {
		return nil, err
	}
	if d != nil {
		return d, nil
	}
	return walkDir(path)
}

// walkDir opens a directory name by name from the root, none of which may
// be a symbolic link. It needs no help from the system to tell where the
// directory is.
func walkDir(path string) (*Dir, error) {
	root := filepath.VolumeName(path) + sep
	d, err := openRoot(root)
	if err != nil {
		return nil, err
	}
	for name := range strings.SplitSeq(path[len(root):], sep) {
		if name == "" {
			continue
		}
		sub, err := d.Sub(name)
		d.Close()
		if err != nil {
			return nil, err
		}
		d = sub
	}
	return d, nil
}

// MkdirAll opens the directory at path like [OpenDir], after it created
// what is missing of it.
func MkdirAll(path string, perm os.FileMode) (*Dir, error) {
	d, err := OpenDir(path)
	parent := filepath.Dir(path)
	if err == nil || !errors.Is(err, fs.ErrNotExist) || parent == path {
		return d, err
	}
	up, err := MkdirAll(parent, perm)
	if err != nil {
		return nil, err
	}
	defer up.Close()
	name := filepath.Base(path)
	if err := up.Mkdir(name, perm); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	return up.Sub(name)
}

// OpenFile opens the file or directory at path, a path that [Canonical]
// returned, for reading, without waiting as [Open]. It fails with
// [ErrMoved] if a part of the path has become a symbolic link.
func OpenFile(path string) (*os.File, error) {
	parent, name := filepath.Dir(path), filepath.Base(path)
	if parent == path {
		return Open(path)
	}
	d, err := OpenDir(parent)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.Open(name)
}

// Open opens the file or directory name for reading, without waiting as
// [Open].
func (d *Dir) Open(name string) (*os.File, error) {
	return d.open(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// Create creates the file name, which must not exist, for writing.
func (d *Dir) Create(name string, perm os.FileMode) (*os.File, error) {
	return d.open(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
}

// ReadDir returns the entries of the directory in no particular order.
func (d *Dir) ReadDir() ([]os.DirEntry, error) {
	f, err := d.open(".", os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}
