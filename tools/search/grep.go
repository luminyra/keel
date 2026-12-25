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
	entries []string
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
	g := &Grep{Path: a.Path, Regexp: re, args: a, details: GrepDetails{Mode: a.OutputMode}}
	if a.Glob != "" {
		g.globs = expandBraces(a.Glob)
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
		g.entries = append(g.entries, name)
	case "count":
		g.entries = append(g.entries, fmt.Sprintf("%s:%d", name, n))
	default:
		g.entries = append(g.entries, contentLines(name, content, hits, g.args.Before, g.args.After, g.args.LineNums == nil || *g.args.LineNums)...)
	}
}

// Result returns what the model sees, with a note at its end, such as on
// files that were left out.
func (g *Grep) Result(note string) keel.Result {
	d := g.details
	if len(g.entries) == 0 {
		return keel.Result{Content: keel.Text("No matches found." + note).Content, Details: d}
	}
	var head string
	switch d.Mode {
	case "files_with_matches":
		head = fmt.Sprintf("Found %d files\n", d.Files)
	case "count":
		head = fmt.Sprintf("Found %d matches in %d files\n", d.Matches, d.Files)
	}
	return keel.Result{Content: keel.Text(head + lines.Page(g.entries, g.args.Offset, g.args.HeadLimit) + note).Content, Details: d}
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

// matchLines returns the 0-based indexes of the lines that hold a match, in
// order, and the number of matches.
func matchLines(re *regexp.Regexp, data []byte, multiline bool) (map[int]bool, int) {
	lines := map[int]bool{}
	if multiline {
		locs := re.FindAllIndex(data, -1)
		for _, l := range locs {
			first := bytes.Count(data[:l[0]], []byte{'\n'})
			last := first + bytes.Count(data[l[0]:max(l[1]-1, l[0])], []byte{'\n'})
			for i := first; i <= last; i++ {
				lines[i] = true
			}
		}
		return lines, len(locs)
	}
	n := 0
	for i, line := range bytes.Split(data, []byte{'\n'}) {
		if re.Match(bytes.TrimSuffix(line, []byte{'\r'})) {
			lines[i] = true
			n++
		}
	}
	return lines, n
}

// contentLines renders matching lines with context, grep style: "path:N:"
// for matches, "path-N-" for context, "--" between groups.
func contentLines(abs string, data []byte, hits map[int]bool, before, after int, numbers bool) []string {
	all := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	show := make([]bool, len(all))
	for i := range all {
		if !hits[i] {
			continue
		}
		for k := max(i-before, 0); k <= min(i+after, len(all)-1); k++ {
			show[k] = true
		}
	}
	var out []string
	last := -2
	for i, l := range all {
		if !show[i] {
			continue
		}
		if last >= 0 && i > last+1 && (before > 0 || after > 0) {
			out = append(out, "--")
		}
		last = i
		sep := "-"
		if hits[i] {
			sep = ":"
		}
		text := lines.Cut(strings.TrimSuffix(l, "\r"), maxLineBytes)
		if numbers {
			out = append(out, fmt.Sprintf("%s%s%d%s%s", abs, sep, i+1, sep, text))
		} else {
			out = append(out, abs+sep+text)
		}
	}
	return out
}
