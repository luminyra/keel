package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/tools/search"
)

const grepDescription = `Searches file contents with a regular expression (RE2 syntax, as in Go).

- path is a file or directory to search, by default the working directory. Files ignored by .gitignore, the .git directory, binary files, files over 10 MB and files the permission rules deny are skipped. So are files that need approval first, unless path names them or their directory; the result says so.
- glob filters files by name, such as "*.go" or "**/*.{ts,tsx}"; type filters by language, such as "go", "py" or "ts".
- output_mode: "files_with_matches" (default) lists matching files; "content" shows matching lines as path:line:text; "count" shows match counts per file.
- "-i" ignores case. In content mode, "-n" shows line numbers (default true) and "-A", "-B" and "-C" show lines after, before and around each match.
- multiline lets a pattern span lines, and "." match newlines.
- head_limit and offset page through the output entries.
- Escape regex metacharacters to search for literal text, such as "interface\{\}".`

// GrepDetails is the Details of a Grep result.
type GrepDetails = search.GrepDetails

type grepTool struct{ o Options }

// Grep returns the Grep tool, which searches file contents with a regular
// expression.
func Grep(o Options) keel.Tool { return &grepTool{o} }

func (t *grepTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name:        "Grep",
		Description: grepDescription,
		Schema: []byte(`{"type":"object","properties":{` +
			`"pattern":{"type":"string","description":"The regular expression to search for"},` +
			`"path":{"type":"string","description":"The file or directory to search; the working directory if omitted"},` +
			`"glob":{"type":"string","description":"Only search files whose names match this glob"},` +
			`"type":{"type":"string","description":"Only search files of this type, such as go, py, ts, js, rust, java, md, json, yaml"},` +
			`"output_mode":{"type":"string","enum":["files_with_matches","content","count"]},` +
			`"-i":{"type":"boolean","description":"Ignore case"},` +
			`"-n":{"type":"boolean","description":"Show line numbers in content mode (default true)"},` +
			`"-A":{"type":"integer","minimum":0,"description":"Lines to show after each match"},` +
			`"-B":{"type":"integer","minimum":0,"description":"Lines to show before each match"},` +
			`"-C":{"type":"integer","minimum":0,"description":"Lines to show before and after each match"},` +
			`"multiline":{"type":"boolean","description":"Let patterns span lines"},` +
			`"head_limit":{"type":"integer","minimum":0,"description":"Show at most this many output entries"},` +
			`"offset":{"type":"integer","minimum":0,"description":"Skip this many output entries"}},` +
			`"required":["pattern"],"additionalProperties":false}`),
		ReadOnly:   true,
		Idempotent: true,
	}
}

func (t *grepTool) target(call *keel.Call, p string) (string, error) {
	if p == "" {
		p = t.o.baseDir(call)
	}
	return t.o.resolve(call, p)
}

func (t *grepTool) Scope(call *keel.Call) (keel.Scope, error) {
	g, err := search.NewGrep(call)
	if err != nil {
		return keel.Scope{}, err
	}
	p, err := t.target(call, g.Path)
	if err != nil {
		return keel.Scope{}, err
	}
	return keel.Scope{Paths: withReal(call, p)}, nil
}

func (t *grepTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	g, err := search.NewGrep(call)
	if err != nil {
		return keel.Result{}, err
	}
	root, err := t.target(call, g.Path)
	if err != nil {
		return keel.Result{}, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return keel.Result{}, fmt.Errorf("cannot search %s: %w", root, err)
	}
	filter := newReadFilter(call, root, nil)
	add := func(abs string, f *os.File) {
		defer f.Close()
		if data, ok := readText(f); ok {
			g.Add(abs, data)
		}
	}
	full := false
	if info.IsDir() {
		unopened := false
		full, err = walkTree(ctx, call, root, func(t *treeFile) {
			if !t.entry.Type().IsRegular() || filter.skip(t, g.Wants(t.rel)) {
				return
			}
			f, err := t.open()
			if err != nil {
				unopened = unopened || tooManyOpen(err)
				return
			}
			add(t.path, f)
		})
		if err != nil {
			return keel.Result{}, err
		}
		full = full || unopened
	} else if g.Wants(filepath.Base(root)) {
		f, _, err := open(call, root)
		if err != nil {
			return keel.Result{}, err
		}
		add(root, f)
	}
	return g.Result(filter.note() + fullNote(full)), nil
}

// readText returns a file's content unless it is too large or not a regular
// file.
func readText(f *os.File) ([]byte, bool) {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > search.MaxFileBytes {
		return nil, false
	}
	data, err := readUpTo(f, info, search.MaxFileBytes)
	return data, err == nil
}
