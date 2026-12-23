package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/luminyra/keel/internal/fspath"
)

// denyRead returns the paths of p.DenyRead as they are on disk, without
// those beneath another one. It fails for paths the sandbox cannot keep
// from being read.
func denyRead(p Policy, dir string) ([]string, error) {
	workspace, temp := roots(p, dir)
	writable := append(workspace, temp...)
	var out []string
	for _, entry := range p.DenyRead {
		fail := func(format string, args ...any) error {
			return fmt.Errorf("sandbox: cannot deny reading %q: "+format, append([]any{entry}, args...)...)
		}
		path := entry
		switch {
		case strings.TrimSpace(entry) == "":
			return nil, fail("the path is empty")
		case strings.ContainsAny(entry, "*?["):
			return nil, fail("patterns are not supported; name the file or its directory")
		case entry == "~" || strings.HasPrefix(entry, "~/"):
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, fail("%w", err)
			}
			path = filepath.Join(home, entry[1:])
		case !filepath.IsAbs(entry):
			path = filepath.Join(dir, entry)
		}
		real, links := fspath.Resolve(filepath.Clean(path), false)
		for _, l := range links {
			if within(filepath.Dir(l), writable) {
				return nil, fail("%s is a symbolic link that commands could replace; name the path it leads to, %s", l, real)
			}
		}
		if _, err := os.Lstat(real); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, fail("%w", err)
		}
		if within(resolve(dir), []string{real}) {
			return nil, fail("it covers the working directory %s", dir)
		}
		out = append(out, real)
	}
	slices.Sort(out)
	out = slices.Compact(out)
	return slices.DeleteFunc(slices.Clone(out), func(p string) bool {
		return slices.ContainsFunc(out, func(q string) bool { return p != q && strings.HasPrefix(p, q+string(filepath.Separator)) })
	}), nil
}

// within reports whether dir is one of roots or beneath one. It compares
// the directories themselves, not how their names are spelled.
func within(dir string, roots []string) bool {
	var infos []os.FileInfo
	for _, r := range roots {
		if info, err := os.Stat(r); err == nil {
			infos = append(infos, info)
		}
	}
	for d := dir; ; d = filepath.Dir(d) {
		if info, err := os.Stat(d); err == nil && slices.ContainsFunc(infos, func(i os.FileInfo) bool { return os.SameFile(i, info) }) {
			return true
		}
		if d == filepath.Dir(d) {
			return false
		}
	}
}

// parents returns the directories above paths but the root, each before
// those beneath it.
func parents(paths []string) []string {
	var out []string
	for _, p := range paths {
		for d := filepath.Dir(p); d != filepath.Dir(d); d = filepath.Dir(d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
