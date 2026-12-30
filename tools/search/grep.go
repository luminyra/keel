package search

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/lines"
)

// MaxFileBytes is the size of the largest file that Grep searches.
const MaxFileBytes = 10 << 20

// maxLineBytes caps a matching line in content mode.
const maxLineBytes = 500

type grepArgs struct {
	Pattern    string `json:"pattern"`
	Path       string `json:"path,omitzero"`
	Glob       string `json:"glob,omitzero"`
	Type       string `json:"type,omitzero"`
	OutputMode string `json:"output_mode,omitzero"`
	IgnoreCase bool   `json:"-i,omitzero"`
	LineNums   *bool  `json:"-n,omitzero"`
	After      int    `json:"-A,omitzero"`
	Before     int    `json:"-B,omitzero"`
	Context    int    `json:"-C,omitzero"`
	Multiline  bool   `json:"multiline,omitzero"`
	HeadLimit  int    `json:"head_limit,omitzero"`
	Offset     int    `json:"offset,omitzero"`
}

func (a grepArgs) Validate() error {
	switch {
	case a.Pattern == "":
		return errors.New("pattern is required")
	case a.After < 0 || a.Before < 0 || a.Context < 0 || a.HeadLimit < 0 || a.Offset < 0:
		return errors.New("-A, -B, -C, head_limit and offset must not be negative")
	}
	switch a.OutputMode {
	case "", "files_with_matches", "content", "count":
	default:
		return fmt.Errorf("unknown output_mode %q", a.OutputMode)
	}
	if a.Type != "" {
		if _, ok := fileTypes[a.Type]; !ok {
			return fmt.Errorf("unknown type %q", a.Type)
		}
	}
	return nil
}

// fileTypes maps the type argument to file name patterns.
var fileTypes = map[string][]string{
	"go":       {"*.go"},
	"js":       {"*.js", "*.mjs", "*.cjs", "*.jsx"},
	"ts":       {"*.ts", "*.mts", "*.cts", "*.tsx"},
	"py":       {"*.py", "*.pyi"},
	"rust":     {"*.rs"},
	"rs":       {"*.rs"},
	"java":     {"*.java"},
	"kotlin":   {"*.kt", "*.kts"},
	"swift":    {"*.swift"},
	"c":        {"*.c", "*.h"},
	"cpp":      {"*.cc", "*.cpp", "*.cxx", "*.hpp", "*.hh", "*.hxx", "*.h"},
	"cs":       {"*.cs"},
	"rb":       {"*.rb"},
	"php":      {"*.php"},
	"dart":     {"*.dart"},
	"sh":       {"*.sh", "*.bash", "*.zsh"},
	"sql":      {"*.sql"},
	"proto":    {"*.proto"},
	"md":       {"*.md", "*.markdown", "*.mdx"},
	"json":     {"*.json", "*.jsonc"},
	"yaml":     {"*.yaml", "*.yml"},
	"toml":     {"*.toml"},
	"xml":      {"*.xml"},
	"html":     {"*.html", "*.htm"},
	"css":      {"*.css", "*.scss", "*.sass", "*.less"},
	"vue":      {"*.vue"},
	"svelte":   {"*.svelte"},
	"lua":      {"*.lua"},
	"scala":    {"*.scala"},
	"elixir":   {"*.ex", "*.exs"},
	"zig":      {"*.zig"},
	"docker":   {"Dockerfile", "*.dockerfile"},
	"make":     {"Makefile", "makefile", "GNUmakefile", "*.mk"},
	"txt":      {"*.txt"},
	"markdown": {"*.md", "*.markdown", "*.mdx"},
}

// GrepDetails is the Details of a Grep result.
type GrepDetails struct {
	Mode    string `json:"mode"`
	Files   int    `json:"files"`
	Matches int    `json:"matches"`
}

// Grep is one call of the Grep tool. Give it, in the order of the result, the
// files that [Grep.Wants] and the permission rules let through.
type Grep struct {
	// Path is the file or directory to search, as the call has it: empty for
	// the working directory.
	Path string
	// Regexp is the pattern, with the flags of the call.
	Regexp *regexp.Regexp

	args    grepArgs
	globs   []string
	entries lines.Pager
	details GrepDetails
}

// NewGrep reads the arguments of a call.
func NewGrep(call *keel.Call) (*Grep, error) {
	var a grepArgs
	if err := call.Decode(&a); err != nil {
		return nil, err
	}
	expr := a.Pattern
	flags := ""
	if a.IgnoreCase {
		flags += "i"
	}
	if a.Multiline {
		flags += "s"
	}
	if flags != "" {
		expr = "(?" + flags + ")" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid regular expression: %w", err)
	}
	if a.OutputMode == "" {
		a.OutputMode = "files_with_matches"
	}
	if a.Context > 0 {
		a.Before, a.After = max(a.Before, a.Context), max(a.After, a.Context)
	}
	g := &Grep{Path: a.Path, Regexp: re, args: a, details: GrepDetails{Mode: a.OutputMode},
		entries: lines.Pager{Offset: a.Offset, Limit: a.HeadLimit}}
	if a.Glob != "" {
		if g.globs, err = expandBraces(a.Glob); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// Wants reports whether the call searches a file, given by its slash path
// beneath the searched directory, or by its name if it is searched itself.
func (g *Grep) Wants(rel string) bool { return fileWanted(rel, g.globs, fileTypes[g.args.Type]) }

// Add searches the content of a file, which the result calls name. It passes
// over binary files.
func (g *Grep) Add(name string, content []byte) {
	if len(content) > MaxFileBytes || bytes.IndexByte(content[:min(len(content), 8000)], 0) >= 0 {
		return
	}
	hits, n := matchLines(g.Regexp, content, g.args.Multiline)
	if n == 0 {
		return
	}
	g.details.Files++
	g.details.Matches += n
	switch g.args.OutputMode {
	case "files_with_matches":
		g.entries.Add(func() string { return name })
	case "count":
		g.entries.Add(func() string { return fmt.Sprintf("%s:%d", name, n) })
	default:
		contentLines(&g.entries, name, content, hits, g.args.Before, g.args.After, g.args.LineNums == nil || *g.args.LineNums)
	}
}

// Result returns what the model sees, with a note at its end, such as on
// files that were left out.
func (g *Grep) Result(note string) keel.Result {
	d := g.details
	if g.entries.Len() == 0 {
		return keel.Result{Content: keel.Text("No matches found." + note).Content, Details: d}
	}
	var head string
	switch d.Mode {
	case "files_with_matches":
		head = fmt.Sprintf("Found %d files\n", d.Files)
	case "count":
		head = fmt.Sprintf("Found %d matches in %d files\n", d.Matches, d.Files)
	}
	return keel.Result{Content: keel.Text(head + g.entries.Text() + note).Content, Details: d}
}

// fileWanted applies the glob and type filters to a relative path.
func fileWanted(rel string, globs, types []string) bool {
	base := path.Base(rel)
	match := func(patterns []string) bool {
		for _, p := range patterns {
			if strings.Contains(p, "/") {
				if keel.Glob(p, rel) {
					return true
				}
			} else if ok, _ := path.Match(p, base); ok {
				return true
			}
		}
		return false
	}
	if len(globs) > 0 && !match(globs) {
		return false
	}
	return len(types) == 0 || match(types)
}

// lineSet is a set of 0-based line indexes, a bit each: a file may consist of
// millions of lines that all match.
type lineSet []uint64

func (s lineSet) add(i int)      { s[i/64] |= 1 << (i % 64) }
func (s lineSet) has(i int) bool { return i/64 < len(s) && s[i/64]&(1<<(i%64)) != 0 }

// matchLines returns the lines that hold a match and the number of matches.
func matchLines(re *regexp.Regexp, data []byte, multiline bool) (lineSet, int) {
	found := make(lineSet, bytes.Count(data, []byte{'\n'})/64+1)
	if multiline {
		locs := re.FindAllIndex(data, -1)
		line, at := 0, 0 // the line that the byte at is in
		next := 0        // the first line that is not in found yet
		for _, l := range locs {
			line += bytes.Count(data[at:l[0]], []byte{'\n'})
			at = l[0]
			last := line + bytes.Count(data[l[0]:max(l[1]-1, l[0])], []byte{'\n'})
			for next = max(next, line); next <= last; next++ {
				found.add(next)
			}
		}
		return found, len(locs)
	}
	n, i := 0, 0
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if re.Match(bytes.TrimSuffix(line, []byte{'\r'})) {
			found.add(i)
			n++
		}
		i++
	}
	return found, n
}

// contentLines renders matching lines with context, grep style: "path:N:"
// for matches, "path-N-" for context, "--" between groups.
func contentLines(out *lines.Pager, abs string, data []byte, hits lineSet, before, after int, numbers bool) {
	data = bytes.TrimSuffix(data, []byte{'\n'})
	count := bytes.Count(data, []byte{'\n'}) + 1
	before, after = min(before, count), min(after, count)
	show := make(lineSet, count/64+1)
	next := 0 // the first line that is not in show yet
	for i := range count {
		if hits.has(i) {
			for next = max(next, i-before); next <= min(i+after, count-1); next++ {
				show.add(next)
			}
		}
	}
	last, i := -2, -1
	for l := range bytes.SplitSeq(data, []byte{'\n'}) {
		i++
		if !show.has(i) {
			continue
		}
		if last >= 0 && i > last+1 && (before > 0 || after > 0) {
			out.Add(func() string { return "--" })
		}
		last = i
		out.Add(func() string {
			sep := "-"
			if hits.has(i) {
				sep = ":"
			}
			// Cut needs one byte more than it keeps to see that there is more.
			l = bytes.TrimSuffix(l, []byte{'\r'})
			text := lines.Cut(string(l[:min(len(l), maxLineBytes+1)]), maxLineBytes)
			if numbers {
				return fmt.Sprintf("%s%s%d%s%s", abs, sep, i+1, sep, text)
			}
			return abs + sep + text
		})
	}
}
