package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/luminyra/keel"
)

const editDescription = `Replaces text in a file.

- Read the file first in this session; Edit fails otherwise.
- old_string must match the file exactly, including indentation, and must occur exactly once, unless replace_all is true. Add surrounding lines to make it unique. Do not include the line-number prefix that Read shows.
- new_string replaces it and must differ from it.
- replace_all replaces every occurrence, for example to rename a variable.`

type editArgs struct {
	FilePath   string `json:"file_path"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all,omitzero"`
}

func (a editArgs) Validate() error {
	switch {
	case a.FilePath == "":
		return errors.New("file_path is required")
	case a.OldString == "":
		return errors.New("old_string must not be empty; use Write to create a file")
	case a.OldString == a.NewString:
		return errors.New("old_string and new_string are the same; there is nothing to change")
	}
	return nil
}

// EditDetails is the Details of an Edit result.
type EditDetails struct {
	Path         string `json:"path"`
	Replacements int    `json:"replacements"`
	// Fuzzy reports a match found only after normalizing quotes, dashes,
	// spaces and trailing whitespace.
	Fuzzy bool `json:"fuzzy,omitzero"`
	// Diff is a unified diff of the change.
	Diff string `json:"diff"`
	// Changes is the change, when the tool keeps checkpoints.
	Changes []FileChange `json:"changes,omitzero"`
}

type editTool struct{ o Options }

// Edit returns the Edit tool, which replaces exact text in a file the
// session has read.
func Edit(o Options) keel.Tool { return &editTool{o} }

func (t *editTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name:        "Edit",
		Description: editDescription,
		Schema: []byte(`{"type":"object","properties":{` +
			`"file_path":{"type":"string","description":"The path of the file to change"},` +
			`"old_string":{"type":"string","description":"The text to replace"},` +
			`"new_string":{"type":"string","description":"The text to replace it with"},` +
			`"replace_all":{"type":"boolean","description":"Replace every occurrence of old_string","default":false}},` +
			`"required":["file_path","old_string","new_string"],"additionalProperties":false}`),
		Edits: true,
	}
}

func (t *editTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a editArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	// The result shows the lines around the change.
	if err := refuseUnreadable(t.o, call, a.FilePath); err != nil {
		return keel.Scope{}, err
	}
	return scopeOf(t.o, call, a.FilePath)
}

const bom = "\uFEFF"

func (t *editTool) Run(_ context.Context, call *keel.Call) (keel.Result, error) {
	var a editArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	p, err := t.o.resolve(call, a.FilePath)
	if err != nil {
		return keel.Result{}, err
	}
	f, info, err := open(call, p)
	if errors.Is(err, os.ErrNotExist) {
		return keel.Result{}, fmt.Errorf("file does not exist: %s", p)
	}
	if err != nil {
		return keel.Result{}, err
	}
	defer f.Close()
	if info.IsDir() {
		return keel.Result{}, fmt.Errorf("%s is a directory", p)
	}
	if !info.Mode().IsRegular() {
		return keel.Result{}, fmt.Errorf("%s is not a regular file (%s)", p, info.Mode().Type())
	}
	at, _ := pinned(call, p)
	rec, tracked, ok := recall(call, p)
	if !ok {
		return keel.Result{}, fmt.Errorf("%s has not been read in this session. Read it first, then edit it", p)
	}
	stale := tracked && rec.changed(info)
	raw, err := readAll(f, info)
	if err != nil {
		return keel.Result{}, err
	}
	if !utf8.Valid(raw) {
		return keel.Result{}, fmt.Errorf("%s is not UTF-8 text", p)
	}
	content := string(raw)
	hasBOM := strings.HasPrefix(content, bom)
	content = strings.TrimPrefix(content, bom)
	crlf := strings.Contains(content, "\r\n") && strings.Count(content, "\r\n") == strings.Count(content, "\n")
	oldS, newS := a.OldString, a.NewString
	if crlf {
		content = strings.ReplaceAll(content, "\r\n", "\n")
		oldS = strings.ReplaceAll(oldS, "\r\n", "\n")
		newS = strings.ReplaceAll(newS, "\r\n", "\n")
	}
	updated, n, fuzzy, err := replace(content, oldS, newS, a.ReplaceAll)
	if err != nil {
		if stale {
			err = fmt.Errorf("%w. The file changed on disk since you read it; read it again", err)
		}
		return keel.Result{}, err
	}
	if updated == content {
		return keel.Result{}, errors.New("the edit leaves the file unchanged")
	}
	diff := unifiedDiff(p, content, updated)
	out := updated
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	if hasBOM {
		out = bom + out
	}
	changes, err := t.o.Checkpoints.record(p, raw, []byte(out))
	if err != nil {
		return keel.Result{}, err
	}
	if info, err = writeAtomic(at.real, []byte(out), info.Mode().Perm()); err != nil {
		return keel.Result{}, err
	}
	remember(call, p, info, true)
	var b strings.Builder
	fmt.Fprintf(&b, "Edited %s: %d replacement", p, n)
	if n != 1 {
		b.WriteString("s")
	}
	b.WriteString(".")
	if fuzzy {
		b.WriteString(" old_string matched only after normalizing quotes, dashes, spaces or trailing whitespace; check the result.")
	}
	if stale {
		b.WriteString(" The file had changed on disk since you read it; the edit was applied to its current content.")
	}
	b.WriteString("\n\n")
	b.WriteString(cutDiff(diff, 4000))
	return keel.Result{
		Content: keel.Text(b.String()).Content,
		Details: EditDetails{Path: p, Replacements: n, Fuzzy: fuzzy, Diff: diff, Changes: changes},
	}, nil
}

// replace replaces old in content, exactly or, failing that, by a unique
// fuzzy match.
func replace(content, old, repl string, all bool) (string, int, bool, error) {
	switch n := strings.Count(content, old); {
	case n == 1 || (n > 1 && all):
		return strings.ReplaceAll(content, old, repl), n, false, nil
	case n > 1:
		return "", 0, false, fmt.Errorf("old_string occurs %d times in the file. Add surrounding lines to make it unique, or set replace_all to replace every occurrence", n)
	}
	start, end, n := fuzzyFind(content, old)
	switch {
	case n == 0:
		return "", 0, false, errors.New("old_string was not found in the file. It must match exactly, including whitespace and indentation; read the file again if unsure")
	case n > 1:
		return "", 0, false, fmt.Errorf("old_string was not found exactly, and its normalized form occurs %d times. Copy the exact text from the file", n)
	}
	return content[:start] + repl + content[end:], 1, true, nil
}

// normalized is a string with the original byte span of each of its bytes.
type normalized struct {
	s      string
	starts []int
	ends   []int
}

// fold maps typographic variants to ASCII: curly quotes, dashes and the
// many kinds of spaces.
func fold(r rune) string {
	switch r {
	case '\u2018', '\u2019', '\u201A', '\u201B', '\u2032':
		return "'"
	case '\u201C', '\u201D', '\u201E', '\u201F', '\u2033':
		return `"`
	case '\u2010', '\u2011', '\u2012', '\u2013', '\u2014', '\u2015', '\u2212':
		return "-"
	case '\u00A0', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006', '\u2007', '\u2008', '\u2009', '\u200A', '\u202F', '\u205F', '\u3000':
		return " "
	case '\u2026':
		return "..."
	}
	return string(r)
}

// normalize folds runes and drops whitespace at the ends of lines,
// remembering where each byte came from.
func normalize(s string) normalized {
	var n normalized
	var b strings.Builder
	add := func(str string, start, end int) {
		b.WriteString(str)
		for range len(str) {
			n.starts = append(n.starts, start)
			n.ends = append(n.ends, end)
		}
	}
	off := 0
	for off < len(s) {
		nl := strings.IndexByte(s[off:], '\n')
		lineEnd := len(s)
		if nl >= 0 {
			lineEnd = off + nl
		}
		line := s[off:lineEnd]
		// Find where trailing whitespace begins.
		keep := len(line)
		for keep > 0 {
			r, size := utf8.DecodeLastRuneInString(line[:keep])
			if r != '\t' && r != '\r' && fold(r) != " " {
				break
			}
			keep -= size
		}
		for i := 0; i < keep; {
			r, size := utf8.DecodeRuneInString(line[i:keep])
			add(fold(r), off+i, off+i+size)
			i += size
		}
		if nl < 0 {
			break
		}
		add("\n", lineEnd, lineEnd+1)
		off = lineEnd + 1
	}
	n.s = b.String()
	return n
}

// fuzzyFind looks for old in content after normalizing both. It returns
// the original byte span of the first match and how many matches there
// are.
func fuzzyFind(content, old string) (start, end, count int) {
	nc := normalize(content)
	no := normalize(old).s
	if no == "" {
		return 0, 0, 0
	}
	from := 0
	first := -1
	for {
		i := strings.Index(nc.s[from:], no)
		if i < 0 {
			break
		}
		if first < 0 {
			first = from + i
		}
		count++
		from += i + len(no)
	}
	if count == 0 {
		return 0, 0, 0
	}
	return nc.starts[first], nc.ends[first+len(no)-1], count
}

// unifiedDiff returns a one-hunk unified diff of the lines that differ
// between a and b, with three lines of context.
func unifiedDiff(name, a, b string) string {
	al := strings.SplitAfter(a, "\n")
	bl := strings.SplitAfter(b, "\n")
	pre := 0
	for pre < len(al) && pre < len(bl) && al[pre] == bl[pre] {
		pre++
	}
	suf := 0
	for suf < len(al)-pre && suf < len(bl)-pre && al[len(al)-1-suf] == bl[len(bl)-1-suf] {
		suf++
	}
	const ctx = 3
	start := max(pre-ctx, 0)
	aEnd := min(len(al)-suf+ctx, len(al))
	bEnd := min(len(bl)-suf+ctx, len(bl))
	var d strings.Builder
	fmt.Fprintf(&d, "--- %s\n+++ %s\n@@ -%d,%d +%d,%d @@\n", name, name, start+1, aEnd-start, start+1, bEnd-start)
	line := func(prefix, s string) {
		d.WriteString(prefix)
		d.WriteString(strings.TrimSuffix(s, "\n"))
		d.WriteByte('\n')
	}
	for _, s := range al[start:pre] {
		line(" ", s)
	}
	for _, s := range al[pre : len(al)-suf] {
		line("-", s)
	}
	for _, s := range bl[pre : len(bl)-suf] {
		line("+", s)
	}
	for _, s := range al[len(al)-suf : aEnd] {
		line(" ", s)
	}
	return d.String()
}

// cutDiff caps a diff for the model, at a line boundary.
func cutDiff(d string, n int) string {
	if len(d) <= n {
		return d
	}
	cut := strings.LastIndexByte(d[:n], '\n') + 1
	return d[:cut] + fmt.Sprintf("… (%d more bytes of diff)\n", len(d)-cut)
}
