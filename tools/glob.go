package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/tools/search"
)

const globDescription = `Finds files by name pattern.

- Patterns use "*" within a path segment, "**" across directories and {a,b} alternatives, such as "**/*.go" or "src/**/*.{ts,tsx}".
- path is the directory to search, by default the working directory.
- Files ignored by .gitignore, the .git directory and files the permission rules deny are skipped. So are files that need approval first, unless the pattern or path names them or their directory; the result says so.
- Returns absolute paths, most recently modified first, at most 100.`

// GlobDetails is the Details of a Glob result.
type GlobDetails = search.GlobDetails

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

// parse returns the call and the directory it searches.
func (t *globTool) parse(call *keel.Call) (*search.Glob, string, error) {
	g, err := search.NewGlob(call)
	if err != nil {
		return nil, "", err
	}
	dir := g.Path
	if dir == "" {
		dir = t.o.baseDir(call)
	}
	dir, err = t.o.resolve(call, dir)
	return g, dir, err
}

func (t *globTool) Scope(call *keel.Call) (keel.Scope, error) {
	g, dir, err := t.parse(call)
	if err != nil {
		return keel.Scope{}, err
	}
	paths := withReal(call, dir)
	// A pattern without wildcards names a file, for ask rules. For others,
	// the directory counts.
	if rules := newReadFilter(call, dir, nil).rules; rules != nil {
		for _, p := range literals(dir, g) {
			if r, _ := rules.Find(scoped(call, p, locate(p))...); r.Effect == keel.Ask {
				paths = append(paths, p)
			}
		}
	}
	return keel.Scope{Paths: paths}, nil
}

// literals returns the paths beneath root that the call names.
func literals(root string, g *search.Glob) []string {
	var out []string
	for _, p := range g.Literals() {
		out = append(out, filepath.Join(root, filepath.FromSlash(p)))
	}
	return out
}

func (t *globTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	g, root, err := t.parse(call)
	if err != nil {
		return keel.Result{}, err
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return keel.Result{}, fmt.Errorf("%s is not a directory", root)
	}
	filter := newReadFilter(call, root, literals(root, g))
	full, err := walkTree(ctx, call, root, func(f *treeFile) {
		if filter.skip(f, g.Wants(f.rel)) {
			return
		}
		info, err := f.entry.Info()
		switch {
		case err == nil:
			g.Add(f.path, info.ModTime())
		case !errors.Is(err, os.ErrNotExist):
			g.Add(f.path, time.Time{}) // such as a path too long to look up
		}
	})
	if err != nil {
		return keel.Result{}, err
	}
	return g.Result(filter.note() + fullNote(full)), nil
}
