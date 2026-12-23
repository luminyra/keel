package fspath

import (
	"bytes"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	fGetPath = 50     // F_GETPATH
	oEvtOnly = 0x8000 // O_EVTONLY: only to watch the file, which reads nothing
)

// fdPath returns where an open file really is: a path without symbolic
// links and the other aliases macOS has, such as /System/Volumes/Data, and
// with names spelled as on disk. Of a file with hard links it may be any
// of them. ok is false when the system cannot tell.
func fdPath(fd uintptr) (string, bool) {
	var buf [1024]byte // MAXPATHLEN
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, fGetPath, uintptr(unsafe.Pointer(&buf[0])))
	runtime.KeepAlive(&buf)
	n := bytes.IndexByte(buf[:], 0)
	return string(buf[:max(n, 0)]), errno == 0 && n > 0
}

// existing returns where the file at p really is. ok is false when there
// is none or it may not be opened.
func existing(p string) (string, bool) {
	fd, err := look(p)
	if err != nil {
		return "", false
	}
	defer syscall.Close(fd)
	at, ok := fdPath(uintptr(fd))
	var st syscall.Stat_t
	if !ok || syscall.Fstat(fd, &st) != nil {
		return "", false
	}
	if st.Mode&syscall.S_IFMT == syscall.S_IFDIR || st.Nlink < 2 {
		return at, true
	}
	// The path may be that of another hard link, for which other rules
	// hold. Ask about the directory instead.
	dir, ok := existing(filepath.Dir(p))
	if !ok {
		return at, true
	}
	if filepath.Dir(at) == dir && Fold(filepath.Base(at)) == Fold(filepath.Base(p)) {
		return at, true
	}
	named := filepath.Join(dir, filepath.Base(p))
	var other syscall.Stat_t
	if syscall.Lstat(named, &other) != nil || other.Ino != st.Ino || other.Dev != st.Dev {
		return at, true // named by number, beneath /.vol
	}
	return named, true
}

// look opens p only to ask about it. That takes the permission to read a
// file or to enter a directory.
func look(p string) (fd int, err error) {
	for _, flag := range []int{oEvtOnly | syscall.O_NONBLOCK, oSearch | syscall.O_DIRECTORY} {
		err = retry(func() (err error) {
			fd, err = syscall.Open(p, flag|syscall.O_CLOEXEC, 0)
			return err
		})
		if err != syscall.EACCES {
			break
		}
	}
	return fd, err
}

const aliases = true
