package search

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/keel"
)

const maxGlobResults = 100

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

// Glob is one call of the Glob tool. Give it, in any order, the files that
// [Glob.Wants] and the permission rules let through.
type Glob struct {
	// Path is the directory to search, as the call has it: empty for the
	// working directory.
	Path string

	patterns []string
	hits     []hit // the latest ones; fewer than twice maxGlobResults
	total    int
}

type hit struct {
	path string
	mod  time.Time
}

// NewGlob reads the arguments of a call. An absolute pattern is split at its
// last directory without wildcards, which becomes the Path.
func NewGlob(call *keel.Call) (*Glob, error) {
	var a globArgs
	if err := call.Decode(&a); err != nil {
		return nil, err
	}
	dir, pattern := a.Path, filepath.ToSlash(a.Pattern)
	if filepath.IsAbs(a.Pattern) {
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
	patterns, err := expandBraces(strings.TrimPrefix(pattern, "./"))
	if err != nil {
		return nil, err
	}
	return &Glob{Path: dir, patterns: patterns}, nil
}

// Wants reports whether the call looks for a file, given by its slash path
// beneath the searched directory.
func (g *Glob) Wants(rel string) bool {
	return slices.ContainsFunc(g.patterns, func(p string) bool { return keel.Glob(p, rel) })
}

// Literals returns the patterns that match one file only: its slash path
// beneath the searched directory. An ask rule for such a file counts, as the
// call names it.
func (g *Glob) Literals() []string {
	var out []string
	for _, p := range g.patterns {
		if !strings.ContainsAny(p, `*?[\`) {
			out = append(out, p)
		}
	}
	return out
}

// Add adds a file to the result. The zero time is for one whose time of
// modification is not known.
func (g *Glob) Add(path string, modified time.Time) {
	g.total++
	g.hits = append(g.hits, hit{path, modified})
	if len(g.hits) == 2*maxGlobResults {
		g.sort()
		g.hits = g.hits[:maxGlobResults]
	}
}

// sort puts the latest files first.
func (g *Glob) sort() {
	slices.SortStableFunc(g.hits, func(x, y hit) int {
		if c := y.mod.Compare(x.mod); c != 0 {
			return c
		}
		return strings.Compare(x.path, y.path)
	})
}

// Result returns what the model sees, the latest files first, with a note at
// its end, such as on files that were left out.
func (g *Glob) Result(note string) keel.Result {
	g.sort()
	d := GlobDetails{Total: g.total, Truncated: g.total > maxGlobResults}
	for _, h := range g.hits[:min(len(g.hits), maxGlobResults)] {
		d.Files = append(d.Files, h.path)
	}
	if d.Total == 0 {
		return keel.Result{Content: keel.Text("No files found." + note).Content, Details: d}
	}
	text := strings.Join(d.Files, "\n") + "\n"
	if d.Truncated {
		text += fmt.Sprintf("\n[Showing %d of %d files. Use a more specific pattern or path.]\n", maxGlobResults, d.Total)
	}
	return keel.Result{Content: keel.Text(text + note).Content, Details: d}
}

// Limits of a glob: what an argument of a few bytes with braces stands for
// grows exponentially.
const (
	maxGlobBytes    = 4096
	maxGlobPatterns = 1000
)

var errGlobSize = fmt.Errorf("the glob is too large: at most %d bytes and %d combinations of alternatives in braces are supported; use a simpler one, or several calls", maxGlobBytes, maxGlobPatterns)

// expandBraces expands {a,b} alternatives, including nested ones, into
// separate patterns.
func expandBraces(p string) ([]string, error) {
	if len(p) > maxGlobBytes {
		return nil, errGlobSize
	}
	open := strings.IndexByte(p, '{')
	if open < 0 {
		return []string{p}, nil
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
		return []string{p}, nil
	}
	rests, err := expandBraces(p[end+1:])
	if err != nil {
		return nil, err
	}
	var out []string
	prev := open + 1
	for _, c := range append(commas, end) {
		alts, err := expandBraces(p[prev:c])
		if err != nil {
			return nil, err
		}
		if len(out)+len(rests)*len(alts) > maxGlobPatterns {
			return nil, errGlobSize
		}
		for _, rest := range rests {
			for _, alt := range alts {
				out = append(out, p[:open]+alt+rest)
			}
		}
		prev = c + 1
	}
	return out, nil
}
