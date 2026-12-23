// Package fspath answers what permission rules need to know about paths
// from the file system: where symbolic links lead, and which spellings name
// the same file.
package fspath

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

const sep = string(filepath.Separator)

// Real resolves the symbolic links in an absolute path, including a
// dangling last one, and keeps the part that does not exist as it is. ".."
// in the target of a link is taken from where the link leads, as the
// system does. With keepTop, links directly beneath the root, such as /tmp
// on macOS, are kept.
func Real(p string, keepTop bool) string {
	real, _ := Resolve(p, keepTop)
	return real
}

// Resolve is [Real] that also returns the links it went through, each
// where it really is.
func Resolve(p string, keepTop bool) (real string, links []string) {
	vol := filepath.VolumeName(p)
	root := vol + sep
	cur, rest := root, p[len(vol):]
	for rest != "" {
		var seg string
		seg, rest, _ = strings.Cut(rest, sep)
		switch seg {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, seg)
		info, err := os.Lstat(next)
		if err != nil {
			return filepath.Join(next, rest), links
		}
		if info.Mode()&os.ModeSymlink == 0 || keepTop && cur == root {
			cur = next
			continue
		}
		target, err := os.Readlink(next)
		if links = append(links, next); err != nil || len(links) > 40 {
			return filepath.Join(next, rest), links
		}
		if filepath.IsAbs(target) {
			root = filepath.VolumeName(target) + sep
			cur, target = root, target[len(root)-1:]
		}
		rest = target + sep + rest
	}
	return cur, links
}

// Within reports whether p is one of roots or beneath one. It compares the
// files themselves, not how their names are spelled.
func Within(p string, roots []string) bool {
	var infos []os.FileInfo
	for _, r := range roots {
		if info, err := os.Stat(r); err == nil {
			infos = append(infos, info)
		}
	}
	for d := p; len(infos) > 0; d = filepath.Dir(d) {
		if info, err := os.Stat(d); err == nil && slices.ContainsFunc(infos, func(i os.FileInfo) bool { return os.SameFile(i, info) }) {
			return true
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return false
}

// Canonical returns the path by which the system knows the file at an
// absolute path p: [Real] and, on macOS, without the other aliases it has
// for paths, such as /System/Volumes/Data, and with names spelled as on
// disk. What does not exist, or may not be read, keeps its name.
func Canonical(p string) string {
	real := Real(p, false)
	if !aliases {
		return real
	}
	return canonical(real)
}

func canonical(p string) string {
	if c, ok := existing(p); ok {
		return c
	}
	dir := filepath.Dir(p)
	if dir == p {
		return p
	}
	return filepath.Join(canonical(dir), filepath.Base(p))
}

// Exact reports whether the system itself can tell where a file is.
func Exact(p string) bool {
	_, ok := existing(p)
	return ok || !aliases
}

// Open opens a file for reading without waiting, as a FIFO would make it.
// Reading from a regular file is as with [os.Open].
func Open(p string) (*os.File, error) { return os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0) }

// IsAt reports whether the open file f is the one that [Canonical] returned
// path for. It is not when a symbolic link on the way was changed since.
func IsAt(f *os.File, path string) bool {
	p, known := FilePath(f)
	if known && p == path {
		return true
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	at, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, at) {
		return false
	}
	// The system may give another of a file's hard links, and Canonical
	// keeps the spelling it was given in directories that ignore case.
	return !known || linked(info) || Fold(p) == Fold(path)
}

// IgnoresCase reports whether the directory dir looks up name without
// regard to case. It asks the file system, with the name itself if it
// exists or else another entry, and changes nothing. A directory that does
// not exist answers as the one it would be created in. When there is no
// telling, for example in an empty directory, it returns true.
func IgnoresCase(dir, name string) bool {
	if ignores, known := probe(dir, name); known {
		return ignores
	}
	d, err := os.Open(dir)
	for errors.Is(err, fs.ErrNotExist) && filepath.Dir(dir) != dir {
		dir = filepath.Dir(dir)
		d, err = os.Open(dir)
	}
	if err != nil {
		return true
	}
	defer d.Close()
	names, _ := d.Readdirnames(100)
	for _, n := range names {
		if ignores, known := probe(dir, n); known {
			return ignores
		}
	}
	return true
}

// probe looks up name in dir with the case of its ASCII letters swapped.
func probe(dir, name string) (ignores, known bool) {
	swapped := strings.Map(func(r rune) rune {
		switch {
		case 'a' <= r && r <= 'z':
			return r - 'a' + 'A'
		case 'A' <= r && r <= 'Z':
			return r - 'A' + 'a'
		}
		return r
	}, name)
	if swapped == name {
		return false, false
	}
	a, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return false, false
	}
	b, err := os.Lstat(filepath.Join(dir, swapped))
	switch {
	case err == nil:
		return os.SameFile(a, b), true
	case errors.Is(err, fs.ErrNotExist):
		return false, true
	}
	return false, false
}

// Same reports whether the names a and b in dir are the same file.
func Same(dir, a, b string) bool {
	x, err := os.Lstat(filepath.Join(dir, a))
	if err != nil {
		return false
	}
	y, err := os.Lstat(filepath.Join(dir, b))
	return err == nil && os.SameFile(x, y)
}

// ASCII reports whether s has only ASCII characters.
func ASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
