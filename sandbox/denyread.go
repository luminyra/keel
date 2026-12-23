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
			if fspath.Within(filepath.Dir(l), writable) {
				return nil, fail("%s is a symbolic link that commands could replace; name the path it leads to, %s", l, real)
			}
		}
		_, err := os.Lstat(real)
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, fail("%w", err)
		}
		if real, err = canonical(real); err != nil {
			return nil, fail("%w", err)
		}
		if fspath.Within(resolve(dir), []string{real}) {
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

// Hides reports whether DenyRead covers the file at the absolute path, for
// programs that change files themselves while commands may be running in
// the sandbox. dir is the directory the entries are relative to. It fails
// as [Command] would.
func (p Policy) Hides(dir, path string) (bool, error) {
	if len(p.DenyRead) == 0 {
		return false, nil
	}
	hidden, err := denyRead(p, dir)
	if err != nil {
		return false, err
	}
	path = fspath.Canonical(path)
	sep := string(filepath.Separator)
	for _, h := range hidden {
		if strings.HasPrefix(path+sep, h+sep) || fspath.Within(path, []string{h}) {
			return true, nil
		}
		// What does not exist yet may be created in another case.
		if _, err := os.Lstat(h); err != nil && strings.HasPrefix(fspath.Fold(path)+sep, fspath.Fold(h)+sep) {
			return true, nil
		}
	}
	return false, nil
}

// canonical returns the path by which the system knows p, which is what the
// sandbox compares. What does not exist keeps its name.
func canonical(p string) (string, error) {
	d := p
	for d != filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil {
			break
		}
		d = filepath.Dir(d)
	}
	if !fspath.Exact(d) {
		return "", fmt.Errorf("the system does not tell the real path of %s, perhaps because you may not read it", d)
	}
	return fspath.Canonical(p), nil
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
