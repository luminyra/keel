package fspath

import (
	"os"
	"strconv"
	"strings"
)

// fdPath returns where an open file really is, as a path without symbolic
// links. ok is false when the system cannot tell, for example because the
// file was deleted or /proc is not mounted.
func fdPath(fd uintptr) (path string, ok bool) {
	p, err := os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(fd), 10))
	return p, err == nil && strings.HasPrefix(p, "/") && !strings.HasSuffix(p, " (deleted)")
}

func existing(string) (string, bool) { return "", false }

const aliases = false
