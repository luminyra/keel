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
	m := newPathRules(p.Rules, "Read", true, dir, Deny)
	if m == nil {
		return nil
	}
	return func(p string) bool {
		_, ok := m.find(filepath.Clean(p))
		return ok
	}
}

// ReadRule returns a function that reports the deny or ask rule that keeps
// the file at an absolute path from being read without further ado, such as
// Read(.env), for a tool that comes across files the call does not name. It
// must leave out all of them, and tell the model about those it was only to
// ask for. A deny rule goes before an ask rule. If the tool is read-only,
// rules that name it count as well as those for Read.
//
// searched is the directory or file the tool searches, one of the paths its
// [Scoper] reports, or empty. Ask rules that cover it do not count, because
// the call was approved.
//
// Paths count as for [Policy.ReadDenied]. To be safe from links that change
// between the question and the opening of the file, ask about the path
// without links and check that it is the one opened. ReadRule returns nil when no rule
// can apply to a file, and always outside a session. The function is not
// safe for concurrent use.
func (c *Call) ReadRule(searched string) func(path string) (Rule, bool) {
	name := "Read"
	if c.readOnly {
		name = c.Name
	}
	m := newPathRules(c.rules, name, true, c.Dir, Deny, Ask)
	if m != nil && searched != "" {
		m.settle(filepath.Clean(searched))
	}
	if m == nil || len(m.rules) == 0 {
		return nil
	}
	return func(p string) (Rule, bool) { return m.find(filepath.Clean(p)) }
}

// pathRules matches paths against the deny and ask rules that apply to a
// tool. Unlike the matching of allow rules, it errs on the side of a match.
type pathRules struct {
	rules []pathRule
	// dirs maps directories to where their links lead.
	dirs map[string]string
	// covers maps directories to the rule that matches them or one above,
	// and so everything in them.
	covers map[string]Rule
}

// newPathRules returns the rules with one of the given effects and a path
// pattern that apply to the tool name; rules for Read apply to everything
// that reads. It returns nil when there are none.
func newPathRules(rules []Rule, name string, reads bool, dir string, effects ...Effect) *pathRules {
	var m *pathRules
	for _, r := range rules {
		if !slices.Contains(effects, r.Effect) || r.Pattern == "" || strings.HasPrefix(r.Pattern, "domain:") ||
			!r.matchTool(name) && !(reads && r.matchTool("Read")) {
			continue
		}
		if m == nil {
			m = &pathRules{dirs: map[string]string{}, covers: map[string]Rule{}}
		}
		m.rules = append(m.rules, m.compile(r, dir)...)
	}
	return m
}

// settle drops the ask rules that cover the path p.
func (m *pathRules) settle(p string) {
	var asked []Rule
	for _, r := range m.rules {
		if r.rule.Effect != Ask || slices.Contains(asked, r.rule) {
			continue
		}
		one := &pathRules{rules: []pathRule{r}, dirs: m.dirs, covers: map[string]Rule{}}
		if _, ok := one.find(p); ok {
			asked = append(asked, r.rule)
		}
	}
	m.rules = slices.DeleteFunc(m.rules, func(r pathRule) bool { return slices.Contains(asked, r.rule) })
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
		if real := fspath.Canonical(filepath.Clean(base)); real != filepath.Clean(base) {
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

// real is fspath.Canonical with the directories remembered, for walking
// trees. named is the path of the file's own name: real, unless it is a
// symbolic link.
func (m *pathRules) real(p string) (named, real string) {
	dir := filepath.Dir(p)
	if dir == p {
		return p, p
	}
	realDir, ok := m.dirs[dir]
	if !ok {
		realDir = fspath.Canonical(dir)
		m.dirs[dir] = realDir
	}
	named = realDir + p[len(dir):]
	if strings.HasSuffix(dir, string(filepath.Separator)) || strings.HasSuffix(realDir, string(filepath.Separator)) {
		named = filepath.Join(realDir, filepath.Base(p))
	}
	if info, err := os.Lstat(named); err == nil && info.Mode()&os.ModeSymlink != 0 || strings.HasPrefix(p, "/.vol/") {
		// macOS knows files by number beneath /.vol.
		return named, fspath.Canonical(p)
	}
	return named, named
}

// find returns a rule that matches one of the absolute, clean paths, or the
// paths their symbolic links lead to, or a directory above, a deny rule if
// any does.
func (m *pathRules) find(paths ...string) (Rule, bool) {
	var found Rule
	if m == nil {
		return found, false
	}
	for _, p := range paths {
		if m.cover(p, &found) {
			return found, true
		}
		if !filepath.IsAbs(p) {
			continue
		}
		named, real := m.real(p)
		if named != p && m.cover(named, &found) || real != named && m.cover(real, &found) {
			return found, true
		}
	}
	return found, found.Effect != ""
}

// cover is match for p and the directories above it.
func (m *pathRules) cover(p string, found *Rule) bool {
	if m.match(p, found) {
		return true
	}
	dir := filepath.Dir(p)
	if dir == p {
		return false
	}
	r, ok := m.covers[dir]
	if !ok {
		m.cover(dir, &r)
		m.covers[dir] = r
	}
	if found.Effect == "" || r.Effect == Deny {
		*found = r
	}
	return found.Effect == Deny
}

// match sets found to the first rule that matches p, unless it is set, or
// to a deny rule, and reports whether that settles the matter.
func (m *pathRules) match(p string, found *Rule) bool {
	p = filepath.ToSlash(p)
	fold := fspath.Fold(p)
	base := fold[strings.LastIndexByte(fold, '/')+1:]
	ascii := fspath.ASCII(p)
	var names, folded []string
	for i := range m.rules {
		r := &m.rules[i]
		if r.rule.Effect != Deny && found.Effect != "" || ascii && r.rulesOut(fold, base) {
			continue
		}
		if names == nil {
			names, folded = strings.Split(p, "/"), strings.Split(fold, "/")
		}
		if r.match(names, folded, ascii) {
			*found = r.rule
			if r.rule.Effect == Deny {
				return true
			}
		}
	}
	return false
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
		// The same characters written differently look the same to whoever
		// wrote the rule, whatever the file system makes of them.
		if matchSeg(fspath.Form(pat), fspath.Form(name), i) {
			return true
		}
		dir := filepath.FromSlash(strings.Join(names[:i], "/") + "/")
		if matchSeg(fspath.Fold(pat), fspath.Fold(name), i) {
			return fspath.IgnoresCase(dir, name)
		}
		// Only the file system knows what else it equates.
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
