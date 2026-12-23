package tools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/keel"
)

const maxGlobResults = 100

const globDescription = `Finds files by name pattern.

- Patterns use "*" within a path segment, "**" across directories and {a,b} alternatives, such as "**/*.go" or "src/**/*.{ts,tsx}".
- path is the directory to search, by default the working directory.
- Files ignored by .gitignore, the .git directory and files the permission rules deny are skipped. So are files that need approval first, unless the pattern or path names them or their directory; the result says so.
- Returns absolute paths, most recently modified first, at most 100.`

type globArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path,omitzero"`
}

func (a globArgs) Validate() error {
	if a.Pattern == "" {
		return errors.New("pattern is required")
	}
	return nil
}

// GlobDetails is the Details of a Glob result.
type GlobDetails struct {
	Files     []string `json:"files"`
	Total     int      `json:"total"`
	Truncated bool     `json:"truncated,omitzero"`
}

type globTool struct{ o Options }

// Glob returns the Glob tool, which lists files matching a pattern.
func Glob(o Options) keel.Tool { return &globTool{o} }

func (t *globTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name:        "Glob",
		Description: globDescription,
		Schema: []byte(`{"type":"object","properties":{` +
			`"pattern":{"type":"string","description":"The glob pattern to match files against"},` +
			`"path":{"type":"string","description":"The directory to search in; the working directory if omitted"}},` +
			`"required":["pattern"],"additionalProperties":false}`),
		ReadOnly:   true,
		Idempotent: true,
	}
}

// root returns the directory to search and the pattern relative to it.
func (t *globTool) root(call *keel.Call, a globArgs) (string, string, error) {
	dir := a.Path
	if dir == "" {
		dir = t.o.baseDir(call)
	}
	pattern := filepath.ToSlash(a.Pattern)
	if filepath.IsAbs(a.Pattern) {
		// Split an absolute pattern at its last literal directory.
		segs := strings.Split(pattern, "/")
		i := 0
		for i < len(segs)-1 && !strings.ContainsAny(segs[i], "*?[{") {
			i++
		}
		dir, pattern = strings.Join(segs[:i], "/"), strings.Join(segs[i:], "/")
		if dir == "" {
			dir = "/"
		}
	}
	abs, err := t.o.resolve(call, dir)
	return abs, pattern, err
}

func (t *globTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a globArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	dir, pattern, err := t.root(call, a)
	if err != nil {
		return keel.Scope{}, err
	}
	paths := withReal(call, dir)
	// A pattern without wildcards names a file, for ask rules. For others,
	// the directory counts.
	if rule := call.ReadRule(dir); rule != nil {
		for _, p := range literals(dir, splitGlob(pattern)) {
			if r, _ := rule(p); r.Effect == keel.Ask {
				paths = append(paths, p)
			}
		}
	}
	return keel.Scope{Paths: paths}, nil
}

func splitGlob(pattern string) []string {
	return expandBraces(strings.TrimPrefix(pattern, "./"))
}

// literals returns the paths beneath root of the patterns that match one
// file only.
func literals(root string, patterns []string) []string {
	var out []string
	for _, p := range patterns {
		if !strings.ContainsAny(p, `*?[\`) {
			out = append(out, filepath.Join(root, filepath.FromSlash(p)))
		}
	}
	return out
}

func (t *globTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a globArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	root, pattern, err := t.root(call, a)
	if err != nil {
		return keel.Result{}, err
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return keel.Result{}, fmt.Errorf("%s is not a directory", root)
	}
	patterns := splitGlob(pattern)
	type hit struct {
		path string
		mod  time.Time
	}
	var hits []hit
	filter := newReadFilter(call, root, literals(root, patterns))
	err = walkTree(ctx, root, func(abs, rel string, d fs.DirEntry) error {
		if d.IsDir() || !matchAny(patterns, rel) || filter.skip(abs) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		hits = append(hits, hit{abs, info.ModTime()})
		return nil
	})
	if err != nil {
		return keel.Result{}, err
	}
	slices.SortStableFunc(hits, func(x, y hit) int {
		if c := y.mod.Compare(x.mod); c != 0 {
			return c
		}
		return strings.Compare(x.path, y.path)
	})
	d := GlobDetails{Total: len(hits)}
	if len(hits) > maxGlobResults {
		hits, d.Truncated = hits[:maxGlobResults], true
	}
	for _, h := range hits {
		d.Files = append(d.Files, h.path)
	}
	if len(hits) == 0 {
		return keel.Result{Content: keel.Text("No files found." + filter.note()).Content, Details: d}, nil
	}
	text := strings.Join(d.Files, "\n") + "\n"
	if d.Truncated {
		text += fmt.Sprintf("\n[Showing %d of %d files. Use a more specific pattern or path.]\n", maxGlobResults, d.Total)
	}
	return keel.Result{Content: keel.Text(text + filter.note()).Content, Details: d}, nil
}

func matchAny(patterns []string, rel string) bool {
	for _, p := range patterns {
		if keel.Glob(p, rel) {
			return true
		}
	}
	return false
}

// expandBraces expands {a,b} alternatives, including nested ones, into
// separate patterns.
func expandBraces(p string) []string {
	open := strings.IndexByte(p, '{')
	if open < 0 {
		return []string{p}
	}
	depth := 0
	var commas []int
	end := -1
	for i := open; i < len(p) && end < 0; i++ {
		switch p[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i
			}
		case ',':
			if depth == 1 {
				commas = append(commas, i)
			}
		}
	}
	if end < 0 {
		return []string{p}
	}
	var out []string
	prev := open + 1
	for _, c := range append(commas, end) {
		for _, rest := range expandBraces(p[end+1:]) {
			for _, alt := range expandBraces(p[prev:c]) {
				out = append(out, p[:open]+alt+rest)
			}
		}
		prev = c + 1
	}
	return out
}

// walkTree visits the files and directories under root in lexical order,
// skipping .git directories and whatever .gitignore files exclude. rel is
// the slash path relative to root.
func walkTree(ctx context.Context, root string, fn func(abs, rel string, d fs.DirEntry) error) error {
	ig := newIgnorer(root)
	// The separator makes the walk enter a root that is a symbolic link.
	top := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator)
	return filepath.WalkDir(top, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			if abs == top {
				return err
			}
			return nil // unreadable entries are skipped
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if abs == top {
			if d.IsDir() {
				ig.load(root)
			}
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if ig.ignored(abs, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			ig.load(abs)
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			return nil
		}
		return fn(abs, filepath.ToSlash(rel), d)
	})
}
