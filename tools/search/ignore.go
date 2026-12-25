package search

import (
	"path"
	"strings"
)

// ignoreRule is one pattern of a .gitignore file.
type ignoreRule struct {
	// base is the path of the directory holding the .gitignore, with a
	// final slash.
	base     string
	segs     []string
	anchored bool
	dirOnly  bool
	negate   bool
}

// Ignore applies the .gitignore files of a tree, as git does: patterns of
// deeper files and later lines win, "!" re-includes, a trailing "/" matches
// only directories, a pattern with a slash is relative to its file's
// directory, and "**" matches any number of directories. A file inside an
// ignored directory cannot be re-included: whoever walks the tree leaves the
// directory out with all that is in it.
//
// Paths are absolute, clean and with slashes. The zero value ignores nothing.
type Ignore struct{ rules []ignoreRule }

// Add adds the content of the .gitignore file in the directory dir. Add those
// of the directories above first.
func (ig *Ignore) Add(dir, content string) {
	base := strings.TrimSuffix(dir, "/") + "/"
	for line := range strings.Lines(content) {
		if r, ok := parseIgnore(base, strings.TrimSuffix(line, "\n")); ok {
			ig.rules = append(ig.rules, r)
		}
	}
}

// Ignored reports whether the patterns match the file or directory p itself.
func (ig *Ignore) Ignored(p string, isDir bool) bool {
	ignored := false
	for _, r := range ig.rules {
		if r.dirOnly && !isDir {
			continue
		}
		if sub, ok := strings.CutPrefix(p, r.base); ok && sub != "" && r.match(sub) {
			ignored = !r.negate
		}
	}
	return ignored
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
