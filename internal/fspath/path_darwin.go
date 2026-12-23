package fspath

import (
	"bytes"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	fGetPath = 50     // F_GETPATH
	oEvtOnly = 0x8000 // O_EVTONLY: only to watch the file, which reads nothing
)

// FilePath returns where an open file really is: a path without symbolic
// links and the other aliases macOS has, such as /System/Volumes/Data, and
// with names spelled as on disk. ok is false when the system cannot tell.
func FilePath(f *os.File) (path string, ok bool) {
	c, err := f.SyscallConn()
	if err != nil {
		return "", false
	}
	err = c.Control(func(fd uintptr) { path, ok = fdPath(fd) })
	return path, ok && err == nil
}

func fdPath(fd uintptr) (string, bool) {
	var buf [1024]byte // MAXPATHLEN
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, fGetPath, uintptr(unsafe.Pointer(&buf[0])))
	runtime.KeepAlive(&buf)
	n := bytes.IndexByte(buf[:], 0)
	return string(buf[:max(n, 0)]), errno == 0 && n > 0
}

// existing is FilePath for the file at p, which it does not touch. ok is
// false when there is none or it may not be read.
func existing(p string) (string, bool) {
	for {
		fd, err := syscall.Open(p, oEvtOnly|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return "", false
		}
		defer syscall.Close(fd)
		return fdPath(uintptr(fd))
	}
}

const aliases = true
