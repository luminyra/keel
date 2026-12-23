package fspath

import (
	"os"
	"strconv"
	"strings"
)

// FilePath returns where an open file really is, as a path without symbolic
// links. ok is false when the system cannot tell, for example because the
// file was deleted or /proc is not mounted.
func FilePath(f *os.File) (path string, ok bool) {
	c, err := f.SyscallConn()
	if err != nil {
		return "", false
	}
	err = c.Control(func(fd uintptr) {
		p, err := os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(fd), 10))
		path, ok = p, err == nil && strings.HasPrefix(p, "/") && !strings.HasSuffix(p, " (deleted)")
	})
	return path, ok && err == nil
}

func existing(string) (string, bool) { return "", false }

const aliases = false
