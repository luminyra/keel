// Package program tells programs of the user from those that the agent may
// have written, when a name is looked up in PATH.
package program

import (
	"errors"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/luminyra/keel/internal/fspath"
)

// SystemDirs are the directories of the system's own programs.
var SystemDirs = []string{"/bin", "/usr/bin", "/sbin", "/usr/sbin"}

// DirIn reports whether programs in dir, an entry of PATH, can be of one of
// roots, by its name or by where its links lead. A relative entry always
// counts. The system's directories never do, even if a root is the root
// directory.
func DirIn(dir string, roots []string) bool {
	return !filepath.IsAbs(dir) || !slices.Contains(SystemDirs, filepath.Clean(dir)) &&
		(fspath.Within(dir, roots) || fspath.Within(fspath.Real(dir), roots))
}

// In reports whether the program file, or the one that its symbolic links
// lead to, is in one of roots, and returns the latter. Links of the system's
// directories may lead elsewhere in a root that holds these directories, such
// as the root directory: /usr/bin/ls is a link on some systems.
func In(file string, roots []string) (real string, in bool) {
	real, err := filepath.EvalSymlinks(file)
	if errors.Is(err, fs.ErrNotExist) {
		real, err = file, nil
	}
	dir := filepath.Dir(file)
	if err != nil || DirIn(dir, roots) {
		return real, true
	}
	if slices.Contains(SystemDirs, dir) {
		roots = slices.DeleteFunc(slices.Clone(roots), func(r string) bool { return fspath.Within(dir, []string{r}) })
	}
	return real, DirIn(filepath.Dir(real), roots)
}
