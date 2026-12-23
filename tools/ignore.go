package tools

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/luminyra/keel/internal/fspath"
)

// ignoreRule is one pattern of a .gitignore file.
type ignoreRule struct {
	// base is the slash path of the directory holding the .gitignore,
	// relative to the ignorer's top; "" for the top itself.
	base     string
	segs     []string
	anchored bool
	dirOnly  bool
	negate   bool
}

// ignorer applies the .gitignore files of a tree, as git does: patterns of
// deeper files and later lines win, "!" re-includes, a trailing "/" matches
// only directories, a pattern with a slash is relative to its file's
// directory, and "**" matches any number of directories. A file inside an
// ignored directory cannot be re-included, because the directory is never
// entered.
type ignorer struct {
	top   string
	rules []ignoreRule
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

// rel returns abs as a slash path relative to the top, or false when abs is
// outside it.
func (ig *ignorer) rel(abs string) (string, bool) {
	r, err := filepath.Rel(ig.top, abs)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	if r == "." {
		return "", true
	}
	return filepath.ToSlash(r), true
}

// load reads dir's .gitignore, once.
func (ig *ignorer) load(dir string) {
	if ig.seen[dir] {
		return
	}
	ig.seen[dir] = true
	base, ok := ig.rel(dir)
	if !ok {
		return
	}
	f, err := fspath.Open(filepath.Join(dir, ".gitignore"))
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if r, ok := parseIgnore(base, sc.Text()); ok {
			ig.rules = append(ig.rules, r)
		}
	}
}

// parseIgnore parses one .gitignore line.
func parseIgnore(base, line string) (ignoreRule, bool) {
	line = strings.TrimSuffix(line, "\r")
	// Trailing spaces are ignored unless escaped.
	for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, `\ `) {
		line = line[:len(line)-1]
	}
	if line == "" || strings.HasPrefix(line, "#") {
		return ignoreRule{}, false
	}
	r := ignoreRule{base: base}
	if strings.HasPrefix(line, "!") {
		r.negate, line = true, line[1:]
	} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
		line = line[1:]
	}
	line = strings.ReplaceAll(line, `\ `, " ")
	if strings.HasSuffix(line, "/") {
		r.dirOnly, line = true, strings.TrimRight(line, "/")
	}
	if line == "" {
		return ignoreRule{}, false
	}
	if strings.Contains(line, "/") {
		r.anchored = true
		line = strings.TrimPrefix(line, "/")
	}
	r.segs = strings.Split(line, "/")
	return r, true
}

// ignored reports whether the file or directory abs is ignored.
func (ig *ignorer) ignored(abs string, isDir bool) bool {
	rel, ok := ig.rel(abs)
	if !ok || rel == "" {
		return false
	}
	ignored := false
	for _, r := range ig.rules {
		if r.dirOnly && !isDir {
			continue
		}
		var sub string
		switch {
		case r.base == "":
			sub = rel
		case strings.HasPrefix(rel, r.base+"/"):
			sub = rel[len(r.base)+1:]
		default:
			continue
		}
		if r.match(sub) {
			ignored = !r.negate
		}
	}
	return ignored
}

func (r ignoreRule) match(sub string) bool {
	if !r.anchored {
		ok, _ := path.Match(r.segs[0], path.Base(sub))
		return ok
	}
	return matchSegs(r.segs, strings.Split(sub, "/"))
}

// matchSegs matches path segments against pattern segments, where "**"
// matches zero or more segments.
func matchSegs(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			pat = pat[1:]
			if len(pat) == 0 {
				return true
			}
			for i := 0; i <= len(name); i++ {
				if matchSegs(pat, name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, _ := path.Match(pat[0], name[0]); !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}
