package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/luminyra/keel"
)

// maxGrepFileBytes skips files larger than this.
const maxGrepFileBytes = 10 << 20

// maxGrepLineBytes caps a matching line in content mode.
const maxGrepLineBytes = 500

const grepDescription = `Searches file contents with a regular expression (RE2 syntax, as in Go).

- path is a file or directory to search, by default the working directory. Files ignored by .gitignore, the .git directory, binary files, files over 10 MB and files the permission rules deny are skipped. So are files that need approval first, unless path names them or their directory; the result says so.
- glob filters files by name, such as "*.go" or "**/*.{ts,tsx}"; type filters by language, such as "go", "py" or "ts".
- output_mode: "files_with_matches" (default) lists matching files; "content" shows matching lines as path:line:text; "count" shows match counts per file.
- "-i" ignores case. In content mode, "-n" shows line numbers (default true) and "-A", "-B" and "-C" show lines after, before and around each match.
- multiline lets a pattern span lines, and "." match newlines.
- head_limit and offset page through the output entries.
- Escape regex metacharacters to search for literal text, such as "interface\{\}".`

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

func (t *grepTool) target(call *keel.Call, a grepArgs) (string, error) {
	if a.Path == "" {
		return t.o.resolve(call, t.o.baseDir(call))
	}
	return t.o.resolve(call, a.Path)
}

func (t *grepTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a grepArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	p, err := t.target(call, a)
	if err != nil {
		return keel.Scope{}, err
	}
	return keel.Scope{Paths: withReal(call, p)}, nil
}

func (t *grepTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a grepArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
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
		return keel.Result{}, fmt.Errorf("invalid regular expression: %w", err)
	}
	root, err := t.target(call, a)
	if err != nil {
		return keel.Result{}, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return keel.Result{}, fmt.Errorf("cannot search %s: %w", root, err)
	}
	mode := a.OutputMode
	if mode == "" {
		mode = "files_with_matches"
	}
	before, after := a.Before, a.After
	if a.Context > 0 {
		before, after = max(before, a.Context), max(after, a.Context)
	}
	numbers := a.LineNums == nil || *a.LineNums
	var globs []string
	if a.Glob != "" {
		globs = expandBraces(a.Glob)
	}
	var entries []string
	d := GrepDetails{Mode: mode}
	filter := newReadFilter(call, root, nil)
	search := func(abs string, f *os.File) {
		defer f.Close()
		data, ok := readText(f)
		if !ok {
			return
		}
		lines, n := matchLines(re, data, a.Multiline)
		if n == 0 {
			return
		}
		d.Files++
		d.Matches += n
		switch mode {
		case "files_with_matches":
			entries = append(entries, abs)
		case "count":
			entries = append(entries, fmt.Sprintf("%s:%d", abs, n))
		default:
			entries = append(entries, contentLines(abs, data, lines, before, after, numbers)...)
		}
	}
	types := fileTypes[a.Type]
	full := false
	if info.IsDir() {
		unopened := false
		full, err = walkTree(ctx, call, root, func(t *treeFile) {
			if !t.entry.Type().IsRegular() || filter.skip(t, fileWanted(t.rel, globs, types)) {
				return
			}
			f, err := t.open()
			if err != nil {
				unopened = unopened || tooManyOpen(err)
				return
			}
			search(t.path, f)
		})
		if err != nil {
			return keel.Result{}, err
		}
		full = full || unopened
	} else if fileWanted(filepath.Base(root), globs, types) {
		f, _, err := open(call, root)
		if err != nil {
			return keel.Result{}, err
		}
		search(root, f)
	}
	if len(entries) == 0 {
		return keel.Result{Content: keel.Text("No matches found." + filter.note() + fullNote(full)).Content, Details: d}, nil
	}
	var head string
	switch mode {
	case "files_with_matches":
		head = fmt.Sprintf("Found %d files\n", d.Files)
	case "count":
		head = fmt.Sprintf("Found %d matches in %d files\n", d.Matches, d.Files)
	}
	return keel.Result{Content: keel.Text(head + paginate(entries, a.Offset, a.HeadLimit) + filter.note() + fullNote(full)).Content, Details: d}, nil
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

// readText returns a file's content unless it is too large, binary or not a
// regular file.
func readText(f *os.File) ([]byte, bool) {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxGrepFileBytes {
		return nil, false
	}
	data, err := readAll(f, info)
	if err != nil || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return nil, false
	}
	return data, true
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
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	show := make([]bool, len(lines))
	for i := range lines {
		if !hits[i] {
			continue
		}
		for k := max(i-before, 0); k <= min(i+after, len(lines)-1); k++ {
			show[k] = true
		}
	}
	var out []string
	last := -2
	for i, l := range lines {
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
		text := cutLine(strings.TrimSuffix(l, "\r"), maxGrepLineBytes)
		if numbers {
			out = append(out, fmt.Sprintf("%s%s%d%s%s", abs, sep, i+1, sep, text))
		} else {
			out = append(out, abs+sep+text)
		}
	}
	return out
}
