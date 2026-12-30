package tools

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/luminyra/keel/internal/fspath"
	"github.com/luminyra/keel/tools/search"
)

// maxIgnoreBytes is how much of a .gitignore file counts.
const maxIgnoreBytes = 1 << 20

// ignorer applies the .gitignore files of a tree on this machine.
type ignorer struct {
	top   string
	rules search.Ignore
	seen  map[string]bool
}

// newIgnorer returns an ignorer for walking root. It loads the .gitignore
// files of root's ancestors up to the enclosing repository's top, so that
// a search in a subdirectory honors them; root's own and deeper ones are
// loaded as the walk enters each directory.
func newIgnorer(root string) *ignorer {
	top := root
	for d := root; ; {
		g := filepath.Join(d, ".git")
		if _, err := os.Stat(g); err == nil && !fspath.Placeholder(g) {
			top = d
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	ig := &ignorer{top: top, seen: map[string]bool{}}
	rel, err := filepath.Rel(top, root)
	if err != nil || rel == "." {
		return ig
	}
	dir := top
	ig.load(dir)
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		if dir != root {
			ig.load(dir)
		}
	}
	return ig
}

// load reads dir's .gitignore, once.
func (ig *ignorer) load(dir string) {
	if ig.seen[dir] {
		return
	}
	ig.seen[dir] = true
	f, err := fspath.Open(filepath.Join(dir, ".gitignore"))
	if err != nil {
		return
	}
	defer f.Close()
	// What was read before an error counts, but not half a pattern.
	b, _ := io.ReadAll(io.LimitReader(f, maxIgnoreBytes+1))
	if len(b) > maxIgnoreBytes {
		b = b[:bytes.LastIndexByte(b[:maxIgnoreBytes], '\n')+1]
	}
	ig.rules.Add(filepath.ToSlash(dir), string(b))
}

// ignored reports whether the file or directory abs is ignored.
func (ig *ignorer) ignored(abs string, isDir bool) bool {
	return ig.rules.Ignored(filepath.ToSlash(abs), isDir)
}
