//go:build darwin || linux

package fspath

import "os"

// FilePath returns where an open file really is. ok is false when the
// system cannot tell.
func FilePath(f *os.File) (path string, ok bool) {
	c, err := f.SyscallConn()
	if err != nil {
		return "", false
	}
	err = c.Control(func(fd uintptr) { path, ok = fdPath(fd) })
	return path, ok && err == nil
}
