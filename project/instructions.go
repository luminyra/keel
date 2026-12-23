package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Doc is one instruction file.
type Doc struct {
	// Path is the file's absolute path.
	Path string
	// Content is the file's text, possibly cut at the budget.
	Content string
}

// InstructionOptions tune [Instructions]. The zero value uses the defaults.
type InstructionOptions struct {
	// Names are the file names tried in each directory; the first that
	// exists is used. Nil is AGENTS.override.md, AGENTS.md, CLAUDE.md.
	Names []string
	// Local are further file names read in each directory when present,
	// for personal instructions kept out of version control. Nil is
	// AGENTS.local.md, CLAUDE.local.md.
	Local []string
	// Markers are the names whose presence marks the project root. Nil is
	// .git. Without a marker, the working directory is the root.
	Markers []string
	// Global are paths of global instruction files, all read when they
	// exist. Nil reads ~/.keel/AGENTS.md, or ~/.claude/CLAUDE.md when the
	// first does not exist. An empty, non-nil slice reads none.
	Global []string
	// Skip, when not nil, leaves out the files it reports true for, among
	// them files that others import with @path. Give it
	// [keel.Policy.ReadDenied], so that a project cannot put a file into
	// the prompt that the permission rules deny reading.
	Skip func(path string) bool
	// Budget caps the total bytes of all files. Zero is 32 KiB.
	Budget int
}

// The defaults of [InstructionOptions].
var (
	DefaultNames   = []string{"AGENTS.override.md", "AGENTS.md", "CLAUDE.md"}
	DefaultLocal   = []string{"AGENTS.local.md", "CLAUDE.local.md"}
	DefaultMarkers = []string{".git"}
)

// DefaultBudget is the default total size of the instruction files.
const DefaultBudget = 32 << 10

// maxImportDepth is how many levels of @path imports are followed.
const maxImportDepth = 4

// Instructions returns the instruction files that apply in dir: global
// files first, then one per directory from the project root down to dir,
// each followed by the files it imports.
func Instructions(dir string, o InstructionOptions) ([]Doc, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	names := orDefault(o.Names, DefaultNames)
	local := orDefault(o.Local, DefaultLocal)
	budget := o.Budget
	if budget <= 0 {
		budget = DefaultBudget
	}

	var files []string
	if o.Global == nil {
		if home, err := os.UserHomeDir(); err == nil {
			keelDoc := filepath.Join(home, ".keel", "AGENTS.md")
			if isFile(keelDoc) {
				files = append(files, keelDoc)
			} else {
				files = append(files, filepath.Join(home, ".claude", "CLAUDE.md"))
			}
		}
	} else {
		files = append(files, o.Global...)
	}
	root := Root(dir, orDefault(o.Markers, DefaultMarkers))
	for _, d := range chain(root, dir) {
		for _, n := range names {
			if p := filepath.Join(d, n); isFile(p) {
				files = append(files, p)
				break
			}
		}
		for _, n := range local {
			files = append(files, filepath.Join(d, n))
		}
	}

	c := &collector{seen: map[string]bool{}, left: budget, budget: budget, skip: o.Skip}
	for _, f := range files {
		if err := c.add(f, 0); err != nil {
			return c.docs, err
		}
		if c.full {
			break
		}
	}
	return c.docs, nil
}

func orDefault(v, d []string) []string {
	if v == nil {
		return d
	}
	return v
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// Root returns the nearest ancestor of dir, dir included, that contains one
// of markers, or dir when none does.
func Root(dir string, markers []string) string {
	for d := dir; ; {
		for _, m := range markers {
			if _, err := os.Stat(filepath.Join(d, m)); err == nil {
				return d
			}
		}
		parent := filepath.Dir(d)
		if parent == d {
			return dir
		}
		d = parent
	}
}

// chain returns the directories from root down to dir.
func chain(root, dir string) []string {
	var out []string
	for d := dir; ; d = filepath.Dir(d) {
		out = append(out, d)
		if d == root || filepath.Dir(d) == d {
			break
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

type collector struct {
	docs   []Doc
	seen   map[string]bool
	left   int
	budget int
	full   bool
	skip   func(path string) bool
}

// add reads file p, unless it was read before, then the files it imports.
// Missing files are skipped.
func (c *collector) add(p string, depth int) error {
	if c.full {
		return nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil
	}
	key := abs
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		key = real
	}
	if c.seen[key] || c.skip != nil && isFile(abs) && c.skip(abs) {
		return nil
	}
	data, err := os.ReadFile(abs)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return nil
	}
	if err != nil {
		if _, ok := errors.AsType[*fs.PathError](err); ok { // a directory or similar: not an instruction file
			return nil
		}
		return err
	}
	c.seen[key] = true
	text := string(data)
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if len(text) > c.left {
		cut := c.left
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + fmt.Sprintf("\n\n[Instructions truncated: the instruction files exceed the %d-byte budget.]", c.budget)
		c.docs = append(c.docs, Doc{Path: abs, Content: text})
		c.full = true
		return nil
	}
	c.left -= len(text)
	c.docs = append(c.docs, Doc{Path: abs, Content: text})
	if depth >= maxImportDepth {
		return nil
	}
	for _, imp := range imports(text) {
		if err := c.add(resolveImport(imp, filepath.Dir(abs)), depth+1); err != nil {
			return err
		}
	}
	return nil
}

var (
	importPattern = regexp.MustCompile(`(?:^|\s)@((?:~/|\.{0,2}/)?[^\s@` + "`" + `]+)`)
	inlineCode    = regexp.MustCompile("`[^`]*`")
)

// imports returns the @path references of text that are outside code.
func imports(text string) []string {
	var out []string
	fence := ""
	for line := range strings.Lines(text) {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		line = inlineCode.ReplaceAllString(line, " ")
		for _, m := range importPattern.FindAllStringSubmatch(line, -1) {
			ref := strings.TrimRight(m[1], ".,;:)")
			if ref != "" {
				out = append(out, ref)
			}
		}
	}
	return out
}

func resolveImport(ref, base string) string {
	if rest, ok := strings.CutPrefix(ref, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	if filepath.IsAbs(ref) {
		return ref
	}
	return filepath.Join(base, ref)
}
