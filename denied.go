package keel

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/luminyra/keel/internal/fspath"
)

// ReadDenied returns a function that reports whether a deny rule keeps the
// file at an absolute path from being read, such as Read(.env). The path
// counts as given and as where its symbolic links lead. On a file system
// that ignores case, so do the rules, and when that cannot be told, too.
//
// Programs that put files into a prompt without a tool call use it to leave
// out what the rules deny. dir is the working directory the rules are
// relative to. ReadDenied returns nil when no rule can deny a file. The
// function is not safe for concurrent use.
func (p *Policy) ReadDenied(dir string) func(path string) bool {
	return newPathRules(p.Rules, Deny, "Read", true, dir).denied()
}

// ReadDenied is [Policy.ReadDenied] for a tool that comes across files the
// call does not name, such as those beneath a directory it searches: it
// must leave out the denied ones. If the tool is read-only, deny rules that
// name it count as well. It returns nil when no rule can deny a file, and always outside a
// session.
func (c *Call) ReadDenied() func(path string) bool {
	name := "Read"
	if c.readOnly {
		name = c.Name
	}
	return newPathRules(c.rules, Deny, name, true, c.Dir).denied()
}

// pathRules matches paths against the deny or the ask rules that apply to
// a tool. Unlike the matching of allow rules, it errs on the side of a
// match.
type pathRules struct {
	rules []pathRule
	// dirs maps directories to where their links lead.
	dirs map[string]string
}

// newPathRules returns the rules with the given effect and a path pattern
// that apply to the tool name; deny rules for Read apply to everything that
// reads. It returns nil when there are none.
func newPathRules(rules []Rule, effect Effect, name string, reads bool, dir string) *pathRules {
	var m *pathRules
	for _, r := range rules {
		if r.Effect != effect || r.Pattern == "" || strings.HasPrefix(r.Pattern, "domain:") ||
			!r.matchTool(name) && !(reads && effect == Deny && r.matchTool("Read")) {
			continue
		}
		if m == nil {
			m = &pathRules{dirs: map[string]string{}}
		}
		m.rules = append(m.rules, m.compile(r, dir)...)
	}
	return m
}

// denied returns m as a function, or nil.
func (m *pathRules) denied() func(string) bool {
	if m == nil {
		return nil
	}
	return func(p string) bool {
		_, ok := m.find(filepath.Clean(p))
		return ok
	}
}

// pathRule is a rule's pattern, made absolute and split into segments.
type pathRule struct {
	rule   Rule
	segs   []string
	folded []string
	// exact reports that a match of segs may not be one of folded, because
	// character classes such as [^a] do not survive folding.
	exact bool
	ascii bool
	// prefix is what every folded match starts with, and last the folded
	// pattern of its last name, for ruling out most paths at once.
	prefix string
	last   string
}

// compile returns the pattern of r as written and, when symbolic links lead
// to the directory it starts from, beneath the real one.
func (m *pathRules) compile(r Rule, dir string) []pathRule {
	base, rest, ok := splitPattern(r.Pattern, dir)
	if !ok {
		return nil
	}
	bases := []string{base}
	if filepath.IsAbs(base) {
		if real := m.real(filepath.Clean(base)); real != filepath.Clean(base) {
			bases = append(bases, real)
		}
	}
	var out []pathRule
	for _, b := range bases {
		p := joinPattern(b, rest)
		folded := strings.Split(fspath.Fold(p), "/")
		n := slices.IndexFunc(folded, hasMeta)
		if n < 0 {
			n = len(folded)
		}
		out = append(out, pathRule{rule: r, segs: strings.Split(p, "/"), folded: folded,
			exact: strings.Contains(p, "["), ascii: fspath.ASCII(p),
			prefix: strings.Join(folded[:n], "/"), last: folded[len(folded)-1]})
	}
	return out
}

// real is fspath.Real with the directories remembered, for walking trees.
func (m *pathRules) real(p string) string {
	dir := filepath.Dir(p)
	if dir == p {
		return p
	}
	realDir, ok := m.dirs[dir]
	if !ok {
		realDir = m.real(dir)
		m.dirs[dir] = realDir
	}
	real := realDir + p[len(dir):]
	if strings.HasSuffix(dir, string(filepath.Separator)) || strings.HasSuffix(realDir, string(filepath.Separator)) {
		real = filepath.Join(realDir, filepath.Base(p))
	}
	if info, err := os.Lstat(real); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fspath.Real(real, false)
	}
	return real
}

// find returns the first rule that matches one of the absolute, clean
// paths, or the paths their symbolic links lead to.
func (m *pathRules) find(paths ...string) (Rule, bool) {
	if m == nil {
		return Rule{}, false
	}
	for _, p := range paths {
		if r, ok := m.match(p); ok {
			return r, true
		}
		if !filepath.IsAbs(p) {
			continue
		}
		if real := m.real(p); real != p {
			if r, ok := m.match(real); ok {
				return r, true
			}
		}
	}
	return Rule{}, false
}

func (m *pathRules) match(p string) (Rule, bool) {
	p = filepath.ToSlash(p)
	fold := fspath.Fold(p)
	base := fold[strings.LastIndexByte(fold, '/')+1:]
	ascii := fspath.ASCII(p)
	var names, folded []string
	for i := range m.rules {
		r := &m.rules[i]
		if ascii && r.rulesOut(fold, base) {
			continue
		}
		if names == nil {
			names, folded = strings.Split(p, "/"), strings.Split(fold, "/")
		}
		if r.match(names, folded, ascii) {
			return r.rule, true
		}
	}
	return Rule{}, false
}

// rulesOut reports that the rule cannot match a path, given folded, and its
// last name. It is false when only a full match can tell.
func (r *pathRule) rulesOut(fold, base string) bool {
	if r.exact || !r.ascii {
		return false
	}
	return !strings.HasPrefix(fold, r.prefix) || r.last != "**" && !matchSeg(r.last, base, 0)
}

// match first compares strings, which settles nearly every path, and asks
// the file system only about names that are spelled differently.
func (r *pathRule) match(names, folded []string, ascii bool) bool {
	if r.exact && globPath(r.segs, names, matchSeg) {
		return true
	}
	if !globPath(r.folded, folded, matchSeg) && r.ascii && ascii {
		return false
	}
	return globPath(r.segs, names, func(pat, name string, i int) bool {
		if matchSeg(pat, name, i) {
			return true
		}
		dir := filepath.FromSlash(strings.Join(names[:i], "/") + "/")
		if matchSeg(fspath.Fold(pat), fspath.Fold(name), i) {
			return fspath.IgnoresCase(dir, name)
		}
		// Some file systems equate more than case, such as é written as
		// one or two characters. Only they can tell.
		if fspath.ASCII(pat) && fspath.ASCII(name) || hasMeta(pat) {
			return false
		}
		return fspath.Same(dir, pat, name)
	})
}

func hasMeta(pat string) bool { return strings.ContainsAny(pat, `*?[\`) }

// splitPattern splits a path pattern into the directory it starts from, as
// a slash path, and the pattern beneath it. ok is false when the pattern
// starts from a home directory that is not known.
func splitPattern(pattern, dir string) (base, rest string, ok bool) {
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	switch {
	case strings.HasPrefix(pattern, "//"):
		segs := strings.Split(path.Clean(pattern[1:]), "/")
		n := slices.IndexFunc(segs, hasMeta)
		if n < 0 {
			n = len(segs)
		}
		return strings.Join(segs[:n], "/") + "/", strings.Join(segs[n:], "/"), true
	case strings.HasPrefix(pattern, "~/"):
		home, err := os.UserHomeDir()
		return home, pattern[2:], err == nil
	case !strings.Contains(strings.TrimSuffix(strings.TrimSuffix(pattern, "**"), "/"), "/"):
		// A bare name matches at any depth, as in gitignore.
		return dir, "**/" + pattern, true
	}
	return dir, pattern, true
}

// joinPattern returns the pattern rest beneath the directory base, whatever
// characters its name has. Clean drops "./" and repeated slashes and
// resolves "..", which the paths to match no longer have.
func joinPattern(base, rest string) string { return path.Clean(literal(base) + "/" + rest) }
