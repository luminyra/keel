//go:build unix

package fspath

import (
	"os"
	"syscall"
)

// linked reports whether the file has several names.
func linked(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && !info.IsDir() && st.Nlink > 1
}
