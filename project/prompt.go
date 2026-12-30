package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/luminyra/keel/internal/fspath"
)

// PromptOptions are the parts of a system prompt.
type PromptOptions struct {
	// Dir is the working directory.
	Dir string
	// Base replaces the built-in base prompt when not empty.
	Base string
	// Append is added after the base prompt.
	Append string
	// Docs are the instruction files, from [Instructions].
	Docs []Doc
	// Skills are listed by name and description, from [Skills].
	Skills []Skill
	// Now returns the current time, for the date. Nil is time.Now.
	Now func() time.Time
	// ToolNames are the agent's tools. The base prompt mentions only the
	// tools named here; nil assumes the standard coding tools, and the
	// skills are listed only when the Skill tool is among them.
	ToolNames []string
}

// skillsBudget caps the description text of the listed skills.
const skillsBudget = 1500

// SystemPrompt assembles a system prompt: the base prompt, Append, the
// environment, the instruction files and the skills, in that order.
func SystemPrompt(o PromptOptions) string {
	var b strings.Builder
	if o.Base != "" {
		b.WriteString(strings.TrimSpace(o.Base))
	} else {
		b.WriteString(basePrompt(o.ToolNames))
	}
	if a := strings.TrimSpace(o.Append); a != "" {
		b.WriteString("\n\n")
		b.WriteString(a)
	}
	b.WriteString("\n\n")
	b.WriteString(envBlock(o))
	if len(o.Docs) > 0 {
		b.WriteString("\n\n# Instructions\n\nThe files below hold instructions from the user and the project. Follow them. " +
			"When they conflict, a file in a deeper directory takes precedence over one closer to the root, and the user's messages take precedence over all of them.\n")
		for _, d := range o.Docs {
			fmt.Fprintf(&b, "\n<instructions path=%q>\n%s\n</instructions>\n", d.Path, strings.TrimSpace(d.Content))
		}
	}
	if s := skillsBlock(o.Skills, has(o.ToolNames, "Skill")); s != "" {
		b.WriteString("\n\n")
		b.WriteString(s)
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// has reports whether name is among names; nil names has every tool.
func has(names []string, name string) bool {
	return names == nil || slices.Contains(names, name)
}

func basePrompt(tools []string) string {
	var b strings.Builder
	b.WriteString(`You are an agent that helps the user with software engineering tasks: writing and changing code, fixing bugs, explaining code, running commands and answering questions about the project in the working directory. Use the tools you have to do the work rather than describing what you would do.

# How to work

- Act, then report. Do the task with your tools instead of narrating plans; ask the user only when a decision is genuinely theirs.
- Understand before changing. Read the relevant files and follow the conventions, libraries and style the project already uses. Never assume a library is available; check first.
- Keep changes focused on what was asked. Do not refactor, rename or reformat unrelated code.
- Verify your work: run the project's tests, build or linters when you changed code, and fix what you broke.
- Report outcomes faithfully. If something failed, was skipped or could not be verified, say so plainly. Never claim success you did not observe.
- Never invent URLs, file paths, APIs or command output. If you do not know, look it up with your tools or say that you do not know.
- Protect the user's data and systems: do not run destructive commands, discard work or touch credentials unless the user asked for it.
- The instruction files below (AGENTS.md, CLAUDE.md) are the project's rules. Follow them.
`)
	var tips []string
	if has(tools, "Read") {
		tips = append(tips, "Use Read to view files, not cat, head or tail.")
	}
	if has(tools, "Edit") {
		edit := "Use Edit for changes to existing files"
		if has(tools, "Write") {
			edit += " and Write only for new files or complete rewrites"
		}
		tips = append(tips, edit+". Read a file before you edit it.")
	}
	if has(tools, "Grep") || has(tools, "Glob") {
		var t []string
		if has(tools, "Grep") {
			t = append(t, "Grep to search file contents")
		}
		if has(tools, "Glob") {
			t = append(t, "Glob to find files by name")
		}
		tips = append(tips, "Use "+strings.Join(t, " and ")+", rather than shell commands.")
	}
	if has(tools, "Bash") {
		tips = append(tips, "Use Bash for builds, tests, git and other commands. Quote paths with spaces. Run long-running commands in the background.")
	}
	if has(tools, "Task") {
		tips = append(tips, "Use Task to hand a self-contained search or subtask to a subagent when it would fill your context with material you do not need afterwards.")
	}
	if has(tools, "Skill") {
		tips = append(tips, "When a request matches one of the skills listed under <skills>, load it with Skill before starting.")
	}
	if len(tips) > 0 {
		b.WriteString("\n# Tools\n\n")
		for _, t := range tips {
			b.WriteString("- " + t + "\n")
		}
		b.WriteString("- When several tool calls do not depend on each other, make them in the same response.\n")
	}
	b.WriteString(`
# Communication

- Be concise and direct. Lead with the answer or the result; skip preamble and filler.
- Refer to code as path:line so the user can find it.
- Use Markdown for structure when it helps; keep short answers short.
- Write in the language the user writes in.`)
	return b.String()
}

func envBlock(o PromptOptions) string {
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	dir := o.Dir
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	var b strings.Builder
	b.WriteString("<env>\n")
	fmt.Fprintf(&b, "Working directory: %s\n", dir)
	fmt.Fprintf(&b, "Platform: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	if v := osVersion(); v != "" {
		fmt.Fprintf(&b, "OS version: %s\n", v)
	}
	fmt.Fprintf(&b, "Date: %s\n", now().Format("2006-01-02"))
	if repo, branch := gitInfo(dir); repo {
		b.WriteString("Git repository: yes\n")
		if branch != "" {
			fmt.Fprintf(&b, "Branch: %s\n", branch)
		}
	} else {
		b.WriteString("Git repository: no\n")
	}
	b.WriteString("</env>")
	return b.String()
}

// osVersion reads the OS version from files, without running a program.
var osVersion = func() string {
	switch runtime.GOOS {
	case "darwin":
		data, err := os.ReadFile("/System/Library/CoreServices/SystemVersion.plist")
		if err != nil {
			return ""
		}
		return plistValue(string(data), "ProductName") + " " + plistValue(string(data), "ProductVersion")
	case "linux":
		data, err := os.ReadFile("/etc/os-release")
		if err != nil {
			return ""
		}
		for line := range strings.Lines(string(data)) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "PRETTY_NAME="); ok {
				return unquote(v)
			}
		}
	}
	return ""
}

func plistValue(plist, key string) string {
	_, rest, ok := strings.Cut(plist, "<key>"+key+"</key>")
	if !ok {
		return ""
	}
	_, rest, ok = strings.Cut(rest, "<string>")
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, "</string>")
	return strings.TrimSpace(v)
}

// gitInfo reports whether dir is inside a git work tree and its current
// branch, or the short commit of a detached HEAD, reading .git directly.
func gitInfo(dir string) (repo bool, branch string) {
	for d := dir; ; {
		g := filepath.Join(d, ".git")
		if st, err := os.Stat(g); err == nil && !fspath.Placeholder(g) {
			gitDir := g
			if !st.IsDir() {
				// A worktree or submodule: ".git" is a file naming the
				// real git directory.
				data, err := readSmall(g)
				if err != nil {
					return true, ""
				}
				p, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
				if !ok {
					return true, ""
				}
				gitDir = strings.TrimSpace(p)
				if !filepath.IsAbs(gitDir) {
					gitDir = filepath.Join(d, gitDir)
				}
			}
			return true, readHead(gitDir)
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false, ""
		}
		d = parent
	}
}

// readHead returns the branch that HEAD in gitDir names, or the short commit.
// A directory with a .git need not come from git, and what is in the prompt
// goes to the model's provider. So HEAD must be a regular file, not a link to
// one elsewhere, with nothing but a commit or a branch in it.
func readHead(gitDir string) string {
	f, err := fspath.OpenFile(filepath.Join(fspath.Canonical(gitDir), "HEAD"))
	if err != nil {
		return ""
	}
	head, err := readRegular(f)
	if err != nil {
		return ""
	}
	h := strings.TrimSpace(string(head))
	if name, ok := strings.CutPrefix(h, "ref: refs/heads/"); ok && isBranch(name) {
		return name
	}
	// SHA-1 and SHA-256.
	if (len(h) == 40 || len(h) == 64) && strings.Trim(h, "0123456789abcdef") == "" {
		return "(detached at " + h[:12] + ")"
	}
	return ""
}

// maxBranch is the length in bytes of the longest branch name that goes into
// the prompt.
const maxBranch = 255

// isBranch reports whether git allows name for a branch, see git
// check-ref-format. It is stricter about characters that do not print.
func isBranch(name string) bool {
	if name == "" || len(name) > maxBranch || !utf8.ValidString(name) || name[0] == '-' ||
		strings.HasSuffix(name, ".") || strings.Contains(name, "..") || strings.Contains(name, "@{") ||
		strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) || strings.ContainsRune(` ~^:?*[\`, r) }) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func skillsBlock(skills []Skill, withTool bool) string {
	if !withTool {
		return ""
	}
	var shown []Skill
	for _, s := range skills {
		if !s.DisableModelInvocation {
			shown = append(shown, s)
		}
	}
	if len(shown) == 0 {
		return ""
	}
	descs := make([]string, len(shown))
	total := 0
	for i, s := range shown {
		d := strings.Join(strings.Fields(s.Description), " ")
		if w := strings.Join(strings.Fields(s.WhenToUse), " "); w != "" {
			if d != "" {
				d += " "
			}
			d += w
		}
		descs[i] = d
		total += len(d)
	}
	if total > skillsBudget {
		each := skillsBudget / len(shown)
		for i, d := range descs {
			descs[i] = clipBytes(d, each)
		}
	}
	var b strings.Builder
	b.WriteString("# Skills\n\nThese skills can be loaded with the Skill tool. Load one when the task matches its description.\n\n<skills>\n")
	for i, s := range shown {
		if descs[i] == "" {
			fmt.Fprintf(&b, "- %s\n", s.Name)
		} else {
			fmt.Fprintf(&b, "- %s: %s\n", s.Name, descs[i])
		}
	}
	b.WriteString("</skills>")
	return b.String()
}

// clipBytes cuts s to at most n bytes at a rune boundary, marking the cut.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n < 4 {
		n = 4
	}
	cut := n - 3
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// Load reads the instruction files and skills for dir with the default
// options and returns the system prompt and the skills, for use with
// [SkillTool]. Problems reading single files are returned in err along
// with everything that could be read. Files outside the project that its
// instruction files import or its skills link to are left out; to allow some
// or learn of them, call [Instructions] and [Skills] with AllowImports or
// Refused.
func Load(dir string) (prompt string, skills []Skill, err error) {
	docs, derr := Instructions(dir, InstructionOptions{})
	skills, serr := Skills(dir, SkillOptions{})
	prompt = SystemPrompt(PromptOptions{Dir: dir, Docs: docs, Skills: skills})
	return prompt, skills, errors.Join(derr, serr)
}
