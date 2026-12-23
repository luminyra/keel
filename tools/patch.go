package tools

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/luminyra/keel"
)

const patchDescription = `Edits files with a patch: adds, deletes, updates and renames any number of files in one call. Nothing is written unless the whole patch applies.

The patch format:

*** Begin Patch
*** Add File: path/to/new.txt
+first line of the new file
+second line
*** Delete File: path/to/old.txt
*** Update File: path/to/file.go
*** Move to: path/to/renamed.go
@@ func Example() {
 context line
-line to remove
+line to add
 context line
*** End Patch

- Paths are relative to the working directory, or absolute.
- In an Update File section, each hunk starts with @@, optionally followed by a line (such as a function signature) that comes before the hunk and narrows where it applies. Hunk lines start with a space (context, unchanged), - (removed) or + (added).
- Give about three lines of context before and after each change, and enough to make the place unique.
- End a hunk that must apply at the end of the file with the line *** End of File.
- *** Move to: is optional and renames the file.`

// patchArgs takes the patch in input. Models that learned Codex's shell
// form send it in command instead, as a string or as the last element of
// an argument list, sometimes inside a heredoc; patch is accepted too.
type patchArgs struct {
	Input   string         `json:"input"`
	Command jsontext.Value `json:"command,omitzero"`
	Patch   string         `json:"patch,omitzero"`
}

// text returns the patch, from *** Begin Patch to *** End Patch when the
// argument wraps it in more.
func (a patchArgs) text() string {
	candidates := []string{a.Input, a.Patch}
	var one string
	var list []string
	if json.Unmarshal(a.Command, &one) == nil {
		candidates = append(candidates, one)
	} else if json.Unmarshal(a.Command, &list) == nil {
		candidates = append(candidates, list...)
	}
	for _, c := range candidates {
		i := strings.Index(c, "*** Begin Patch")
		if i < 0 {
			continue
		}
		c = c[i:]
		if j := strings.Index(c, "*** End Patch"); j >= 0 {
			c = c[:j+len("*** End Patch")]
		}
		return c
	}
	return a.Input
}

func (a patchArgs) Validate() error {
	if strings.TrimSpace(a.text()) == "" {
		return errors.New("input is empty")
	}
	return nil
}

// Patch operations.
const (
	PatchAdd    = "add"
	PatchDelete = "delete"
	PatchUpdate = "update"
)

// PatchFile is one file a patch touched.
type PatchFile struct {
	Path string `json:"path"`
	Op   string `json:"op"`
	// MovedTo is the new path of an updated file that was renamed.
	MovedTo string `json:"moved_to,omitzero"`
}

// PatchDetails is the Details of an apply_patch result.
type PatchDetails struct {
	Files []PatchFile `json:"files"`
	// Changes are the changes, when the tool keeps checkpoints.
	Changes []FileChange `json:"changes,omitzero"`
}

type patchTool struct{ o Options }

// ApplyPatch returns the apply_patch tool, which edits files with the patch
// format of OpenAI's Codex. GPT models are trained on it; offer it to them
// next to, or instead of, Edit and Write.
func ApplyPatch(o Options) keel.Tool { return &patchTool{o} }

func (t *patchTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name:        "apply_patch",
		Description: patchDescription,
		Schema: []byte(`{"type":"object","properties":{"input":{"type":"string","description":"The whole patch, from *** Begin Patch to *** End Patch"}},` +
			`"required":["input"],"additionalProperties":false}`),
		Edits: true,
	}
}

func (t *patchTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a patchArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	ops, err := parsePatch(a.text())
	if err != nil {
		return keel.Scope{}, err
	}
	var sc keel.Scope
	for _, op := range ops {
		for i, p := range []string{op.path, op.moveTo} {
			if p == "" {
				continue
			}
			one, err := scopeOfEdit(t.o, call, p, i == 1 || op.kind == PatchAdd)
			if err != nil {
				return keel.Scope{}, err
			}
			sc.Paths = append(sc.Paths, one.Paths...)
		}
	}
	return sc, nil
}

// patchOp is one file section of a patch.
type patchOp struct {
	kind   string
	path   string
	moveTo string
	lines  []string // the content of an added file
	hunks  []hunk
}

// hunk is one change of an updated file.
type hunk struct {
	anchor string     // the text after @@, if any
	lines  []hunkLine // in order
	eof    bool       // the hunk ends at the end of the file
}

// hunkLine is a line of a hunk: ' ' context, '-' removed or '+' added.
type hunkLine struct {
	kind byte
	text string
}

// old returns the context and removed lines.
func (h hunk) old() []string {
	var out []string
	for _, l := range h.lines {
		if l.kind != '+' {
			out = append(out, l.text)
		}
	}
	return out
}

// parsePatch parses the patch format. It tolerates a missing *** End Patch
// and blank lines between sections.
func parsePatch(text string) ([]patchOp, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i == len(lines) || strings.TrimSpace(lines[i]) != "*** Begin Patch" {
		return nil, errors.New("the patch must start with *** Begin Patch")
	}
	i++
	var ops []patchOp
	for i < len(lines) {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "*** End Patch":
			if len(ops) == 0 {
				return nil, errors.New("the patch changes no file")
			}
			return ops, nil
		case trimmed == "":
			i++
		case strings.HasPrefix(line, "*** Add File: "):
			op := patchOp{kind: PatchAdd, path: strings.TrimSpace(strings.TrimPrefix(line, "*** Add File: "))}
			i++
			for i < len(lines) && strings.HasPrefix(lines[i], "+") {
				op.lines = append(op.lines, lines[i][1:])
				i++
			}
			ops = append(ops, op)
		case strings.HasPrefix(line, "*** Delete File: "):
			ops = append(ops, patchOp{kind: PatchDelete, path: strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File: "))})
			i++
		case strings.HasPrefix(line, "*** Update File: "):
			op := patchOp{kind: PatchUpdate, path: strings.TrimSpace(strings.TrimPrefix(line, "*** Update File: "))}
			i++
			if i < len(lines) && strings.HasPrefix(lines[i], "*** Move to: ") {
				op.moveTo = strings.TrimSpace(strings.TrimPrefix(lines[i], "*** Move to: "))
				i++
			}
			var err error
			if op.hunks, i, err = parseHunks(lines, i); err != nil {
				return nil, fmt.Errorf("%s: %w", op.path, err)
			}
			if len(op.hunks) == 0 && op.moveTo == "" {
				return nil, fmt.Errorf("%s: the update has no hunk", op.path)
			}
			ops = append(ops, op)
		default:
			return nil, fmt.Errorf("line %d: expected a file section such as *** Update File:, got %q", i+1, line)
		}
	}
	if len(ops) == 0 {
		return nil, errors.New("the patch changes no file")
	}
	return ops, nil
}

func parseHunks(lines []string, i int) ([]hunk, int, error) {
	var hunks []hunk
	var cur *hunk
	for i < len(lines) {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "*** End of File"):
			if cur == nil {
				return nil, i, fmt.Errorf("line %d: *** End of File outside a hunk", i+1)
			}
			cur.eof = true
			i++
			continue
		case strings.HasPrefix(line, "***"):
			return hunks, i, nil
		case strings.HasPrefix(line, "@@"):
			hunks = append(hunks, hunk{anchor: strings.TrimSpace(strings.TrimPrefix(line, "@@"))})
			cur = &hunks[len(hunks)-1]
			i++
			continue
		}
		if cur == nil {
			// The first hunk may leave out its @@ line.
			hunks = append(hunks, hunk{})
			cur = &hunks[len(hunks)-1]
		}
		switch {
		case line == "":
			// An empty line is empty context, as editors strip the space.
			cur.lines = append(cur.lines, hunkLine{' ', ""})
		case line[0] == ' ' || line[0] == '-' || line[0] == '+':
			cur.lines = append(cur.lines, hunkLine{line[0], line[1:]})
		default:
			return nil, i, fmt.Errorf("line %d: a hunk line must start with a space, - or +, got %q", i+1, line)
		}
		i++
	}
	return hunks, i, nil
}

// seek finds pat in lines at or after start: exactly, then ignoring
// trailing whitespace, then ignoring surrounding whitespace, then also
// typographic punctuation. With eof it looks at the end first.
func seek(lines, pat []string, start int, eof bool) int {
	if len(pat) == 0 {
		if eof {
			return len(lines)
		}
		return start
	}
	norms := []func(string) string{
		func(s string) string { return s },
		func(s string) string { return strings.TrimRightFunc(s, unicode.IsSpace) },
		strings.TrimSpace,
		func(s string) string { return normalizePunct(strings.TrimSpace(s)) },
	}
	for _, norm := range norms {
		match := func(at int) bool {
			for j, p := range pat {
				if norm(lines[at+j]) != norm(p) {
					return false
				}
			}
			return true
		}
		if eof && len(lines)-len(pat) >= start && match(len(lines)-len(pat)) {
			return len(lines) - len(pat)
		}
		for at := start; at+len(pat) <= len(lines); at++ {
			if match(at) {
				return at
			}
		}
	}
	return -1
}

var punct = strings.NewReplacer("‘", "'", "’", "'", "“", `"`, "”", `"`, "–", "-", "—", "-", " ", " ")

func normalizePunct(s string) string { return punct.Replace(s) }

// applyHunks returns content with the hunks applied.
func applyHunks(content string, hunks []hunk) (string, error) {
	crlf := strings.Contains(content, "\r\n")
	text := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	pos := 0
	for n, h := range hunks {
		if h.anchor != "" {
			at := seek(lines, []string{h.anchor}, pos, false)
			if at < 0 {
				return "", fmt.Errorf("hunk %d: cannot find the line %q", n+1, h.anchor)
			}
			pos = at + 1
		}
		hl := h.lines
		old := h.old()
		at := seek(lines, old, pos, h.eof)
		if at < 0 && len(hl) > 0 && hl[len(hl)-1] == (hunkLine{' ', ""}) {
			// A trailing empty context line may stand for the end of the file.
			hl = hl[:len(hl)-1]
			old = old[:len(old)-1]
			at = seek(lines, old, pos, true)
		}
		if at < 0 {
			return "", fmt.Errorf("hunk %d: cannot find these lines:\n%s", n+1, strings.Join(old, "\n"))
		}
		// Context lines keep the file's text, which may differ from the
		// hunk's in whitespace or punctuation.
		var repl []string
		k := at
		for _, l := range hl {
			switch l.kind {
			case ' ':
				repl = append(repl, lines[k])
				k++
			case '-':
				k++
			case '+':
				repl = append(repl, l.text)
			}
		}
		lines = append(lines[:at], append(repl, lines[at+len(old):]...)...)
		pos = at + len(repl)
	}
	out := strings.Join(lines, "\n")
	if len(lines) > 0 {
		out += "\n"
	}
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, nil
}

// pending is the planned outcome of one file of a patch.
type pending struct {
	path   string
	at     pin    // where path leads
	before []byte // nil: did not exist
	after  []byte // nil: removed
	mode   os.FileMode
	info   os.FileInfo // of the file written
}

// write puts the planned content of a file on disk.
func (f *pending) write() (err error) {
	if f.after == nil {
		if err := remove(f.at.link); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if f.before == nil {
		if err := os.MkdirAll(filepath.Dir(f.at.real), 0o755); err != nil {
			return err
		}
	}
	f.info, err = writeAtomic(f.at.real, f.after, f.mode)
	return err
}

// undo restores the content a file had before write.
func (f *pending) undo() error {
	if f.before == nil {
		return remove(f.at.real)
	}
	_, err := writeAtomic(f.at.real, f.before, f.mode)
	return err
}

func (t *patchTool) Run(_ context.Context, call *keel.Call) (keel.Result, error) {
	var a patchArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	ops, err := parsePatch(a.text())
	if err != nil {
		return keel.Result{}, err
	}
	// Plan every file before writing any.
	plan := map[string]*pending{}
	var order []string
	state := func(p string, create bool) (*pending, error) {
		if f, ok := plan[p]; ok {
			return f, nil
		}
		if err := refuseEdit(t.o, call, p, create); err != nil {
			return nil, err
		}
		at, _ := pinned(call, p)
		f := &pending{path: p, at: at, mode: 0o644}
		file, info, err := open(call, p)
		switch {
		case err == nil:
			defer file.Close()
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s is not a regular file", p)
			}
			b, err := readAll(file, info)
			if err != nil {
				return nil, err
			}
			f.before, f.after, f.mode = b, b, info.Mode().Perm()
		case errors.Is(err, os.ErrNotExist):
		default:
			return nil, err
		}
		plan[p] = f
		order = append(order, p)
		return f, nil
	}
	var files []PatchFile
	for _, op := range ops {
		p, err := t.o.resolve(call, op.path)
		if err != nil {
			return keel.Result{}, err
		}
		f, err := state(p, op.kind == PatchAdd)
		if err != nil {
			return keel.Result{}, err
		}
		pf := PatchFile{Path: p, Op: op.kind}
		switch op.kind {
		case PatchAdd:
			if f.after != nil {
				return keel.Result{}, fmt.Errorf("cannot add %s: it exists; update it instead", p)
			}
			content := strings.Join(op.lines, "\n")
			if len(op.lines) > 0 {
				content += "\n"
			}
			f.after = []byte(content)
		case PatchDelete:
			if f.after == nil {
				return keel.Result{}, fmt.Errorf("cannot delete %s: it does not exist", p)
			}
			f.after = nil
		case PatchUpdate:
			if f.after == nil {
				return keel.Result{}, fmt.Errorf("cannot update %s: it does not exist", p)
			}
			out, err := applyHunks(string(f.after), op.hunks)
			if err != nil {
				return keel.Result{}, fmt.Errorf("%s: %w", p, err)
			}
			if op.moveTo == "" {
				f.after = []byte(out)
				break
			}
			dst, err := t.o.resolve(call, op.moveTo)
			if err != nil {
				return keel.Result{}, err
			}
			g, err := state(dst, true)
			if err != nil {
				return keel.Result{}, err
			}
			if dst != p && g.after != nil {
				return keel.Result{}, fmt.Errorf("cannot move %s to %s: the target exists", p, dst)
			}
			f.after, g.after, g.mode = nil, []byte(out), f.mode
			pf.MovedTo = dst
		}
		files = append(files, pf)
	}
	var changes []FileChange
	for _, p := range order {
		f := plan[p]
		if string(f.before) == string(f.after) && (f.before == nil) == (f.after == nil) {
			continue
		}
		ch, err := t.o.Checkpoints.record(p, f.before, f.after)
		if err != nil {
			return keel.Result{}, err
		}
		changes = append(changes, ch...)
	}
	var b strings.Builder
	b.WriteString("Success. Updated the following files:\n")
	var written []*pending
	for _, p := range order {
		f := plan[p]
		if f.after == nil && f.before == nil {
			continue
		}
		if err := f.write(); err != nil {
			// Put back what was written, so that a failed patch changes
			// nothing.
			for _, w := range slices.Backward(written) {
				err = errors.Join(err, w.undo())
			}
			return keel.Result{}, err
		}
		written = append(written, f)
		switch {
		case f.after == nil:
			fmt.Fprintf(&b, "D %s\n", p)
			continue
		case f.before == nil:
			fmt.Fprintf(&b, "A %s\n", p)
		default:
			fmt.Fprintf(&b, "M %s\n", p)
		}
		remember(call, p, f.info, true)
	}
	return keel.Result{Content: keel.Text(strings.TrimRight(b.String(), "\n")).Content, Details: PatchDetails{Files: files, Changes: changes}}, nil
}
