//go:build darwin || linux

package fspath

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Dir is an open directory. Its methods take the name of something in it
// and do not follow symbolic links. It may lack the permission to be listed.
type Dir struct {
	fd   int
	path string
	file *os.File // owns fd, if not nil
}

func retry(fn func() error) error {
	for {
		if err := fn(); err != syscall.EINTR {
			return err
		}
	}
}

func openRoot(root string) (*Dir, error) { return openPath(root) }

func openPath(path string) (*Dir, error) {
	d := &Dir{path: path}
	err := retry(func() (err error) {
		d.fd, err = syscall.Open(path, oSearch|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		return err
	})
	if err != nil {
		return nil, d.fail("open", "", err)
	}
	return d, nil
}

// openDir opens the directory at path and asks the system where that is. It
// returns nil if that does not settle the matter.
func openDir(path string) (*Dir, error) {
	d, err := openPath(path)
	if err != nil {
		return nil, err
	}
	at, known := fdPath(uintptr(d.fd))
	if known && at == path {
		return d, nil
	}
	d.Close()
	// Canonical keeps the spelling it was given of what it may not look at.
	if known && Fold(at) != Fold(path) {
		return nil, &fs.PathError{Op: "open", Path: path, Err: ErrMoved}
	}
	return nil, nil
}

// fail returns err for something in d, or for d itself.
func (d *Dir) fail(op, name string, err error) error {
	path := filepath.Join(d.path, name)
	if err == syscall.ELOOP || err == syscall.ENOTDIR {
		if info, e := os.Lstat(path); e == nil && info.Mode()&fs.ModeSymlink != 0 {
			err = ErrMoved
		}
	}
	return &fs.PathError{Op: op, Path: path, Err: err}
}

// Close closes the directory.
func (d *Dir) Close() error {
	if d.file != nil {
		return d.file.Close()
	}
	return syscall.Close(d.fd)
}

// Sub opens a directory in d.
func (d *Dir) Sub(name string) (*Dir, error) {
	sub := &Dir{path: filepath.Join(d.path, name)}
	err := retry(func() (err error) {
		sub.fd, err = openat(d.fd, name, oSearch|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		return err
	})
	if err != nil {
		return nil, d.fail("open", name, err)
	}
	return sub, nil
}

// List is Sub and ReadDir in one, which opens the directory only once. If
// it opens but cannot be read to the end, List returns the directory and what
// it read along with the error.
func (d *Dir) List(name string) (*Dir, []os.DirEntry, error) {
	f, err := d.open(name, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, nil, err
	}
	entries, err := f.ReadDir(-1)
	return &Dir{fd: int(f.Fd()), path: f.Name(), file: f}, entries, err
}

func (d *Dir) open(name string, flag int, perm os.FileMode) (*os.File, error) {
	fd := -1
	err := retry(func() (err error) {
		fd, err = openat(d.fd, name, flag|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, uint32(perm.Perm()))
		return err
	})
	if err != nil {
		return nil, d.fail("open", name, err)
	}
	if flag&syscall.O_NONBLOCK != 0 {
		// It is there for FIFOs. With it, os.File would have the poller
		// watch the file, which costs time and is of no use for others.
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) == nil && st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
			_ = syscall.SetNonblock(fd, false)
		}
	}
	return os.NewFile(uintptr(fd), filepath.Join(d.path, name)), nil
}

// Mkdir creates a directory.
func (d *Dir) Mkdir(name string, perm os.FileMode) error {
	if err := retry(func() error { return mkdirat(d.fd, name, uint32(perm.Perm())) }); err != nil {
		return d.fail("mkdir", name, err)
	}
	return nil
}

// Rename renames a file, replacing the one that has the name.
func (d *Dir) Rename(from, to string) error {
	if err := retry(func() error { return renameat(d.fd, from, to) }); err != nil {
		return d.fail("rename", to, err)
	}
	return nil
}

// Remove deletes a file, or a symbolic link itself.
func (d *Dir) Remove(name string) error {
	if err := retry(func() error { return unlinkat(d.fd, name) }); err != nil {
		return d.fail("remove", name, err)
	}
	return nil
}
