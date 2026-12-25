package tools

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/luminyra/keel/internal/fspath"
	"github.com/luminyra/keel/tools/search"
)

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
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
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
	// What was read before an error counts.
	b, _ := io.ReadAll(f)
	ig.rules.Add(filepath.ToSlash(dir), string(b))
}

// ignored reports whether the file or directory abs is ignored.
func (ig *ignorer) ignored(abs string, isDir bool) bool {
	return ig.rules.Ignored(filepath.ToSlash(abs), isDir)
}
