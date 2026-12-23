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
	"unicode"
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

// Fold maps the spellings of s that differ only in case to one string.
func Fold(s string) string {
	for i := range len(s) {
		if c := s[i]; c >= utf8.RuneSelf || 'A' <= c && c <= 'Z' {
			return strings.Map(foldRune, s)
		}
	}
	return s
}

// foldRune returns the lower-case ASCII letter among the runes that are
// equal to r but for case, or else the smallest of them.
func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		return unicode.ToLower(r)
	}
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	if least < utf8.RuneSelf {
		return unicode.ToLower(least)
	}
	return least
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
