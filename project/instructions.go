package project

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/luminyra/keel/internal/fspath"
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
	// AllowImports are files and directories outside the project that its
	// files may import with @path, each absolute or beneath ~/. By default
	// they may import only what is in the project, by where the path really
	// leads, so that a repository cannot put other files into the prompt.
	// This also holds for an instruction file that is itself a link out of
	// the project. The user's global files are free to import anything,
	// unless they are in the project.
	//
	// The project is its root, see Markers, and all that is beneath.
	// AllowImports must come from the user, not from the project.
	AllowImports []string
	// Refused, when not nil, is called once for each file that is left out
	// for want of an entry in AllowImports. importedBy is the file that
	// names it, or empty when it is an instruction file itself.
	Refused func(path, importedBy string)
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

	var allowed []string
	for _, p := range o.AllowImports {
		abs, err := expandHome(p)
		if err != nil {
			return nil, err
		}
		allowed = append(allowed, abs)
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
	global := len(files)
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

	c := &collector{seen: map[string]bool{}, left: budget, budget: budget, skip: o.Skip,
		root: []string{root}, allowed: allowed, refused: o.Refused, told: map[string]bool{}}
	for i, f := range files {
		if err := c.add(f, "", i < global, 0); err != nil {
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
	// root holds the project root. allowed are the paths outside it that
	// project files may import.
	root, allowed []string
	refused       func(path, importedBy string)
	told          map[string]bool
}

// add reads file p, unless it was read before, then the files it imports.
// Missing files are skipped. free reports that the user's own files led to
// p, so that it may be anywhere; by is the file that imports it.
func (c *collector) add(p, by string, free bool, depth int) error {
	if c.full {
		return nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil
	}
	// What is checked is the file that was opened, whatever becomes of the
	// links that lead to it.
	f, err := fspath.Open(abs)
	if err != nil {
		if _, ok := errors.AsType[*fs.PathError](err); ok { // missing or not readable
			return nil
		}
		return err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil // a directory or similar: not an instruction file
	}
	key := fspath.Canonical(abs)
	if !fspath.IsAt(f, key) {
		return fmt.Errorf("%s changed while it was read", abs)
	}
	if c.seen[key] {
		return nil
	}
	if c.skip != nil && (c.skip(abs) || c.skip(key)) {
		c.seen[key] = true
		return nil
	}
	if !free && !fspath.Within(key, c.root) && !fspath.Within(key, c.allowed) {
		if c.refused != nil && !c.told[key] {
			c.told[key] = true
			c.refused(abs, by)
		}
		return nil
	}
	// Whatever is in the project is not the user's own, by either path.
	free = free && !fspath.Within(abs, c.root) && !fspath.Within(key, c.root)
	data, err := io.ReadAll(f)
	if err != nil {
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
		if err := c.add(resolveImport(imp, filepath.Dir(abs)), abs, free, depth+1); err != nil {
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

// expandHome returns an entry of AllowImports as an absolute path.
func expandHome(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("allowed import %q: %w", p, err)
		}
		return filepath.Join(home, p[1:]), nil
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("allowed import %q must be absolute or start with ~/", p)
	}
	return filepath.Clean(p), nil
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
