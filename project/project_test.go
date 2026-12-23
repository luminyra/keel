package project

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// setup returns a fresh home and a project tree root/a/b with .git at root.
func setup(t *testing.T) (home, root, leaf string) {
	t.Helper()
	tmp := t.TempDir()
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real
	}
	home = filepath.Join(tmp, "home")
	root = filepath.Join(tmp, "proj")
	leaf = filepath.Join(root, "a", "b")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	return home, root, leaf
}

func paths(docs []Doc) []string {
	var out []string
	for _, d := range docs {
		out = append(out, d.Path)
	}
	return out
}

func TestInstructionsOrderAndPrecedence(t *testing.T) {
	home, root, leaf := setup(t)
	write(t, filepath.Join(home, ".claude", "CLAUDE.md"), "claude global")
	write(t, filepath.Join(root, "AGENTS.md"), "root agents")
	write(t, filepath.Join(root, "CLAUDE.md"), "root claude (ignored)")
	write(t, filepath.Join(root, "AGENTS.local.md"), "root local")
	write(t, filepath.Join(root, "a", "CLAUDE.md"), "a claude")
	write(t, filepath.Join(leaf, "AGENTS.override.md"), "b override")
	write(t, filepath.Join(leaf, "AGENTS.md"), "b agents (ignored)")
	write(t, filepath.Join(leaf, "CLAUDE.local.md"), "   \n") // blank: skipped

	docs, err := Instructions(leaf, InstructionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(home, ".claude", "CLAUDE.md"),
		filepath.Join(root, "AGENTS.md"),
		filepath.Join(root, "AGENTS.local.md"),
		filepath.Join(root, "a", "CLAUDE.md"),
		filepath.Join(leaf, "AGENTS.override.md"),
	}
	if got := paths(docs); !slices.Equal(got, want) {
		t.Fatalf("paths:\n got %q\nwant %q", got, want)
	}
	if docs[1].Content != "root agents" {
		t.Errorf("content = %q", docs[1].Content)
	}

	// The keel global file replaces the Claude one.
	write(t, filepath.Join(home, ".keel", "AGENTS.md"), "keel global")
	docs, _ = Instructions(leaf, InstructionOptions{})
	if docs[0].Path != filepath.Join(home, ".keel", "AGENTS.md") {
		t.Errorf("global = %s", docs[0].Path)
	}
	for _, d := range docs {
		if strings.Contains(d.Content, "claude global") {
			t.Error("claude global read despite keel global")
		}
	}

	// Explicit options.
	docs, _ = Instructions(leaf, InstructionOptions{Global: []string{}, Names: []string{"CLAUDE.md"}, Local: []string{}})
	want = []string{filepath.Join(root, "CLAUDE.md"), filepath.Join(root, "a", "CLAUDE.md")}
	if got := paths(docs); !slices.Equal(got, want) {
		t.Fatalf("explicit names: got %q want %q", got, want)
	}
}

func TestInstructionsRootWithoutMarker(t *testing.T) {
	_, root, leaf := setup(t)
	write(t, filepath.Join(root, "AGENTS.md"), "root")
	write(t, filepath.Join(leaf, "AGENTS.md"), "leaf")
	docs, err := Instructions(leaf, InstructionOptions{Global: []string{}, Markers: []string{"go.mod"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(docs); len(got) != 1 || got[0] != filepath.Join(leaf, "AGENTS.md") {
		t.Fatalf("got %q", got)
	}
	if Root(leaf, []string{"nope"}) != leaf {
		t.Error("Root without marker")
	}
	if Root(leaf, DefaultMarkers) != root {
		t.Error("Root with .git")
	}
}

func TestInstructionsImports(t *testing.T) {
	home, root, _ := setup(t)
	write(t, filepath.Join(root, "AGENTS.md"), strings.Join([]string{
		"See @docs/style.md and @~/personal.md.",
		"Mail me at someone@example.com, ignore `@inline.md`.",
		"```",
		"@fenced.md",
		"```",
		"~~~go",
		"@tilde.md",
		"~~~",
		"Missing: @nope.md",
		"Self: @AGENTS.md",
	}, "\n"))
	write(t, filepath.Join(root, "docs", "style.md"), "style @../deep/one.md")
	write(t, filepath.Join(root, "deep", "one.md"), "one @two.md")
	write(t, filepath.Join(root, "deep", "two.md"), "two @three.md")
	write(t, filepath.Join(root, "deep", "three.md"), "three @four.md")
	write(t, filepath.Join(root, "deep", "four.md"), "four @five.md") // depth 4 from AGENTS.md is style=1 ... four=4
	write(t, filepath.Join(root, "deep", "five.md"), "five")
	write(t, filepath.Join(home, "personal.md"), "personal @"+filepath.Join(root, "docs", "style.md"))
	write(t, filepath.Join(root, "fenced.md"), "fenced")
	write(t, filepath.Join(root, "tilde.md"), "tilde")
	write(t, filepath.Join(root, "inline.md"), "inline")

	docs, err := Instructions(root, InstructionOptions{Global: []string{}, AllowImports: []string{"~/personal.md"}})
	if err != nil {
		t.Fatal(err)
	}
	got := paths(docs)
	want := []string{
		filepath.Join(root, "AGENTS.md"),
		filepath.Join(root, "docs", "style.md"),
		filepath.Join(root, "deep", "one.md"),
		filepath.Join(root, "deep", "two.md"),
		filepath.Join(root, "deep", "three.md"),
		filepath.Join(home, "personal.md"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("imports:\n got %q\nwant %q", got, want)
	}
}

// The file whose text is used is the one that was checked, and a FIFO does
// not hold up the start.
func TestInstructionsRace(t *testing.T) {
	home, root, _ := setup(t)
	write(t, filepath.Join(home, "out.md"), "OUTSIDE")
	write(t, filepath.Join(root, "in.md"), "inside")
	write(t, filepath.Join(root, "AGENTS.md"), "@x.md")
	set := func(target string) {
		_ = os.Symlink(target, filepath.Join(root, "tmp"))
		_ = os.Rename(filepath.Join(root, "tmp"), filepath.Join(root, "x.md"))
	}
	set("in.md")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			set(filepath.Join(home, "out.md"))
			set("in.md")
		}
	}()
	defer func() { cancel(); <-done }()
	inside := 0
	for range 2000 {
		docs, _ := Instructions(root, InstructionOptions{Global: []string{}})
		for _, d := range docs {
			if d.Content == "OUTSIDE" {
				t.Fatal("read a file outside the project")
			}
			if d.Content == "inside" {
				inside++
			}
		}
	}
	if inside == 0 {
		t.Error("nothing was imported")
	}
}

// What the files of a project import from outside it is not read unless
// allowed, by where the path really leads.
func TestInstructionsImportsOutside(t *testing.T) {
	home, root, leaf := setup(t)
	out := filepath.Join(home, "out")
	link := func(target, p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Skip(err)
		}
	}
	write(t, filepath.Join(out, "a.md"), "a @b.md @"+filepath.Join(root, "in.md")+" @../far.md")
	write(t, filepath.Join(out, "b.md"), "b")
	write(t, filepath.Join(home, "far.md"), "far")
	write(t, filepath.Join(root, "in.md"), "in @~/out/b.md")
	link(filepath.Join(out, "b.md"), filepath.Join(root, "docs", "link.md"))
	link(out, filepath.Join(root, "docs", "dir"))
	link("../in.md", filepath.Join(root, "docs", "inner.md"))
	via := filepath.Join(home, "via")
	link(root, via)
	global := filepath.Join(home, ".keel", "AGENTS.md")

	for _, tc := range []struct {
		name    string
		agents  string // the project's AGENTS.md
		global  string
		allow   []string
		want    []string // beneath home or proj, without AGENTS.md itself
		refused []string // where they really are, beneath home
	}{
		{name: "home", agents: "@~/out/b.md", refused: []string{"out/b.md"}},
		{name: "absolute", agents: "@" + out + "/b.md", refused: []string{"out/b.md"}},
		{name: "dotdot", agents: "@../home/out/b.md", refused: []string{"out/b.md"}},
		{name: "link", agents: "@docs/link.md", refused: []string{"out/b.md"}},
		{name: "linked directory", agents: "@docs/dir/b.md", refused: []string{"out/b.md"}},
		{name: "nested", agents: "@in.md", want: []string{"proj/in.md"}, refused: []string{"out/b.md"}},
		{name: "once", agents: "@in.md @~/out/b.md @docs/link.md", want: []string{"proj/in.md"}, refused: []string{"out/b.md"}},
		{name: "missing", agents: "@~/none.md @~/out"},
		{name: "link inside", agents: "@docs/inner.md @" + via + "/in.md", want: []string{"proj/docs/inner.md"}, refused: []string{"out/b.md"}},
		{name: "allowed file", agents: "@~/out/a.md", allow: []string{"~/out/a.md"}, want: []string{"out/a.md", "proj/in.md"}, refused: []string{"out/b.md", "far.md"}},
		{name: "allowed directory", agents: "@~/out/a.md", allow: []string{out}, want: []string{"out/a.md", "out/b.md", "proj/in.md"}, refused: []string{"far.md"}},
		{name: "allowed by a link", agents: "@~/out/b.md", allow: []string{filepath.Join(root, "docs", "dir")}, want: []string{"out/b.md"}},
		{name: "not a prefix", agents: "@~/out/b.md", allow: []string{"~/ou", "~/out/b"}, refused: []string{"out/b.md"}},
		// The user's own file may import anything, but not make the
		// project's files do so.
		{name: "global", agents: "x", global: "@~/out/a.md", want: []string{"out/a.md", "out/b.md", "proj/in.md", "far.md"}},
		{name: "global to project", agents: "x", global: "@" + root + "/in.md", want: []string{"proj/in.md"}, refused: []string{"out/b.md"}},
	} {
		for _, dir := range []string{root, leaf, via} {
			if tc.name == "dotdot" && dir == via {
				continue // ".." is taken from the path as given
			}
			write(t, filepath.Join(root, "AGENTS.md"), tc.agents)
			o := InstructionOptions{Global: []string{}, AllowImports: tc.allow}
			if tc.global != "" {
				write(t, global, tc.global)
				o.Global = nil
			}
			var refused []string
			o.Refused = func(p, by string) {
				if by == "" {
					t.Errorf("%s: %s: no importing file", tc.name, p)
				}
				refused = append(refused, strings.TrimPrefix(realOf(t, p), home+"/"))
			}
			docs, err := Instructions(dir, o)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range paths(docs) {
				if filepath.Base(p) != "AGENTS.md" {
					p = strings.TrimPrefix(p, home+"/")
					p = strings.TrimPrefix(p, filepath.Dir(root)+"/")
					got = append(got, strings.Replace(p, "via/", "proj/", 1))
				}
			}
			if !slices.Equal(got, tc.want) || !slices.Equal(refused, tc.refused) {
				t.Errorf("%s in %s:\n got %q, refused %q\nwant %q, refused %q", tc.name, dir, got, refused, tc.want, tc.refused)
			}
		}
	}

	// A file that is itself a link out of the project counts like an import.
	if err := os.Remove(filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	link(filepath.Join(out, "b.md"), filepath.Join(root, "AGENTS.md"))
	var refused []string
	o := InstructionOptions{Global: []string{}, Refused: func(p, by string) { refused = append(refused, p, by) }}
	docs, err := Instructions(root, o)
	if err != nil || len(docs) != 0 || !slices.Equal(refused, []string{filepath.Join(root, "AGENTS.md"), ""}) {
		t.Errorf("AGENTS.md as a link: %q, refused %q, %v", paths(docs), refused, err)
	}
	o.AllowImports = []string{out}
	if docs, _ := Instructions(root, o); len(docs) != 1 {
		t.Errorf("allowed: %q", paths(docs))
	}

	// A global file in the project is the project's.
	if err := os.Remove(filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "mine.md"), "@~/out/b.md")
	link(filepath.Join(root, "mine.md"), filepath.Join(home, "mine.md"))
	for _, p := range []string{filepath.Join(root, "mine.md"), filepath.Join(home, "mine.md"), filepath.Join(via, "mine.md")} {
		if docs, _ := Instructions(root, InstructionOptions{Global: []string{p}}); len(docs) != 1 {
			t.Errorf("global file %s in the project: %q", p, paths(docs))
		}
	}

	// Skip comes first: allowing would not help.
	write(t, filepath.Join(root, "AGENTS.md"), "@~/out/b.md")
	o = InstructionOptions{Global: []string{}, Skip: func(p string) bool { return filepath.Base(p) == "b.md" },
		Refused: func(p, _ string) { t.Errorf("refused %s", p) }}
	if _, err := Instructions(root, o); err != nil {
		t.Fatal(err)
	}
	if _, err := Instructions(root, InstructionOptions{AllowImports: []string{"out"}}); err == nil {
		t.Error("a relative path in AllowImports")
	}
	if prompt, _, _ := Load(root); strings.Contains(prompt, "\nb") {
		t.Error("Load imports from outside")
	}
}

func realOf(t *testing.T, p string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestInstructionsBudget(t *testing.T) {
	_, root, leaf := setup(t)
	write(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("a", 60))
	write(t, filepath.Join(root, "a", "AGENTS.md"), "ééééééééééé") // 2-byte runes
	write(t, filepath.Join(leaf, "AGENTS.md"), "never read")
	docs, err := Instructions(leaf, InstructionOptions{Global: []string{}, Budget: 65})
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 2 {
		t.Fatalf("docs = %d", len(docs))
	}
	c := docs[1].Content
	if !strings.HasPrefix(c, "éé") || !strings.Contains(c, "65-byte budget") {
		t.Fatalf("truncated content = %q", c)
	}
	if strings.Contains(c, "\xc3\n") {
		t.Error("cut inside a rune")
	}
}

func TestInstructionsErrors(t *testing.T) {
	_, root, _ := setup(t)
	// A directory named like an instruction file is not read.
	if err := os.MkdirAll(filepath.Join(root, "AGENTS.local.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Instructions(root, InstructionOptions{Global: []string{}}); err != nil {
		t.Fatal(err)
	}
	// An unreadable global file is skipped.
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		p := filepath.Join(root, "secret.md")
		write(t, p, "secret")
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		docs, err := Instructions(root, InstructionOptions{Global: []string{p}})
		if err != nil || len(docs) != 0 {
			t.Fatalf("docs %v err %v", docs, err)
		}
	}
}

func TestChain(t *testing.T) {
	if got := chain("/", "/"); !slices.Equal(got, []string{"/"}) {
		t.Errorf("chain / = %q", got)
	}
	// A root that is not an ancestor stops at the file system root.
	if got := chain("/x", "/a/b"); !slices.Equal(got, []string{"/", "/a", "/a/b"}) {
		t.Errorf("chain = %q", got)
	}
}

func TestFrontmatter(t *testing.T) {
	fm := strings.Join([]string{
		"# comment",
		"name: pdf",
		`description: "Fill PDF forms: \"quoted\" and colons"`,
		"when_to_use: 'when it''s a PDF'",
		"allowed-tools: Bash(git add:*) Bash(git status:*) Read",
		"disable-model-invocation: false",
		"tags: [a, 'b, c', \"d\"]",
		"steps:",
		"  - one",
		"  - 'two: x'",
		"empty:",
		"literal: |",
		"  line one",
		"",
		"  line two",
		"folded: >",
		"  a",
		"  b",
		"plain: value # comment",
		"metadata:",
		"  author: someone",
		"  nested:",
		"    emoji: \"x\"",
		"url: http://x.test/a",
	}, "\n")
	f, err := parseFrontmatter(fm)
	if err != nil {
		t.Fatal(err)
	}
	check := func(k, want string) {
		t.Helper()
		if got := f[k].scalar(); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	check("name", "pdf")
	check("description", `Fill PDF forms: "quoted" and colons`)
	check("when_to_use", "when it's a PDF")
	check("tags", "a, b, c, d")
	check("steps", "one, two: x")
	check("empty", "")
	check("literal", "line one\n\nline two")
	check("folded", "a b")
	check("plain", "value")
	check("url", "http://x.test/a")
	check("metadata", "")
	if _, ok := f["author"]; ok {
		t.Error("nested key read as a top-level key")
	}
	if got := splitTools(f["allowed-tools"].value); !slices.Equal(got, []string{"Bash(git add:*)", "Bash(git status:*)", "Read"}) {
		t.Errorf("allowed-tools = %q", got)
	}
	if got := splitTools("Read, Bash(a, b) ,Grep"); !slices.Equal(got, []string{"Read", "Bash(a, b)", "Grep"}) {
		t.Errorf("comma tools = %q", got)
	}
	if f, err := parseFrontmatter("  indented: x"); err != nil || len(f) != 0 {
		t.Errorf("stray indented line: %v %v", f, err)
	}
	for _, bad := range []string{"no colon here"} {
		if _, err := parseFrontmatter(bad); err == nil {
			t.Errorf("parse %q: no error", bad)
		}
	}
	if fm, body, err := splitFrontmatter("no frontmatter\n"); err != nil || fm != "" || body != "no frontmatter\n" {
		t.Errorf("no frontmatter: %q %q %v", fm, body, err)
	}
	if _, _, err := splitFrontmatter("---\nname: x\n"); err == nil {
		t.Error("unclosed frontmatter accepted")
	}
	if fm, body, err := splitFrontmatter("\ufeff---\r\nname: x\r\n...\r\n\r\nbody"); err != nil || !strings.Contains(fm, "name: x") || body != "body" {
		t.Errorf("bom/crlf: %q %q %v", fm, body, err)
	}
	if unquote(`"`) != `"` || unquote("x") != "x" {
		t.Error("unquote short")
	}
	if stripComment(`"a #b"`) != `"a #b"` || stripComment("") != "" {
		t.Error("stripComment quoted")
	}
}

func TestSkills(t *testing.T) {
	home, root, leaf := setup(t)
	write(t, filepath.Join(root, ".keel", "skills", "pdf", "SKILL.md"), "---\nname: pdf\ndescription: Project PDF skill.\nallowed-tools:\n  - Read\n  - Bash(pdftotext *)\nlicense: MIT\n---\nUse pdftotext on $ARGUMENTS.\n")
	write(t, filepath.Join(root, ".claude", "skills", "pdf", "SKILL.md"), "---\nname: pdf\ndescription: Shadowed.\n---\nshadowed\n")
	write(t, filepath.Join(root, ".claude", "skills", "nofm", "SKILL.md"), "Just a body.\n")
	write(t, filepath.Join(root, ".claude", "skills", "broken", "SKILL.md"), "---\nname: broken\n")
	write(t, filepath.Join(root, ".claude", "skills", "notes.txt"), "not a skill")
	write(t, filepath.Join(home, ".claude", "skills", "deploy", "SKILL.md"), "---\nname: deploy\ndescription: Deploy.\ndisable-model-invocation: true\n---\nDeploy now.\n")

	skills, err := Skills(leaf, SkillOptions{})
	if err == nil || !strings.Contains(err.Error(), "not closed") {
		t.Fatalf("err = %v", err)
	}
	var names []string
	for _, s := range skills {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"pdf", "nofm", "deploy"}) {
		t.Fatalf("names = %q", names)
	}
	pdf := skills[0]
	if pdf.Description != "Project PDF skill." || !slices.Equal(pdf.AllowedTools, []string{"Read", "Bash(pdftotext *)"}) || pdf.Extra["license"] != "MIT" {
		t.Errorf("pdf = %+v", pdf)
	}
	if pdf.Dir != filepath.Join(root, ".keel", "skills", "pdf") || pdf.Body != "Use pdftotext on $ARGUMENTS.\n" {
		t.Errorf("pdf dir/body = %q %q", pdf.Dir, pdf.Body)
	}
	if skills[1].Body != "Just a body.\n" || !skills[2].DisableModelInvocation {
		t.Errorf("skills = %+v", skills)
	}

	// A directory that cannot be listed is reported.
	file := filepath.Join(root, "file")
	write(t, file, "x")
	if _, err := Skills(root, SkillOptions{Project: []string{"file"}, Global: []string{}}); err == nil {
		t.Error("listing a file: no error")
	}
	if _, err := ReadSkill(filepath.Join(root, "missing", "SKILL.md")); err == nil {
		t.Error("missing skill: no error")
	}
	write(t, filepath.Join(root, "bad", "SKILL.md"), "---\nno colon\n---\n")
	if _, err := ReadSkill(filepath.Join(root, "bad", "SKILL.md")); err == nil {
		t.Error("bad frontmatter: no error")
	}
}

// A skill of the project must be in the project, by where its path really
// leads, unless the user allows it. The user's own may be anywhere.
func TestSkillsOutside(t *testing.T) {
	home, root, leaf := setup(t)
	out := filepath.Join(home, "out")
	write(t, filepath.Join(out, "credentials"), "SECRET")
	write(t, filepath.Join(out, "dir", "s", "SKILL.md"), "SECRET dir")
	write(t, filepath.Join(root, "shared", "SKILL.md"), "in the project")
	link := func(target, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	link(filepath.Join(out, "credentials"), filepath.Join(root, ".claude", "skills", "file", "SKILL.md"))
	link(filepath.Join(out, "dir", "s"), filepath.Join(root, ".claude", "skills", "dir"))
	link("../../shared", filepath.Join(root, ".claude", "skills", "inside"))
	link(filepath.Join(out, "dir"), filepath.Join(root, ".keel", "skills"))
	names := func(o SkillOptions) string {
		t.Helper()
		skills, err := Skills(leaf, o)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, s := range skills {
			out = append(out, s.Name)
		}
		return strings.Join(out, " ")
	}
	var refused []string
	tell := func(p string) { refused = append(refused, p) }
	if got := names(SkillOptions{Refused: tell}); got != "inside" || len(refused) != 2 {
		t.Errorf("skills %q, refused %q", got, refused)
	}
	if _, skills, err := Load(leaf); err != nil || len(skills) != 1 {
		t.Errorf("Load: %v %v", skills, err)
	}
	if got := names(SkillOptions{AllowImports: []string{"~/out/dir"}}); got != "s dir inside" {
		t.Errorf("with a directory allowed: %q", got)
	}
	if got := names(SkillOptions{AllowImports: []string{"~/out"}, Skip: func(p string) bool { return filepath.Base(p) == "credentials" }}); got != "s dir inside" {
		t.Errorf("with Skip: %q", got)
	}
	if _, err := Skills(leaf, SkillOptions{AllowImports: []string{"out"}}); err == nil {
		t.Error("a relative path in AllowImports")
	}
	// The user's own directories, but not when they are in the project.
	link(filepath.Join(out, "dir", "s"), filepath.Join(home, ".claude", "skills", "mine"))
	if got := names(SkillOptions{}); got != "inside mine" {
		t.Errorf("with the user's own: %q", got)
	}
	if got := names(SkillOptions{Global: []string{filepath.Join(root, ".claude", "skills")}}); got != "inside" {
		t.Errorf("with a global directory in the project: %q", got)
	}
	// Nor is an instruction file there the user's own.
	link(filepath.Join(out, "credentials"), filepath.Join(root, "global.md"))
	if docs, err := Instructions(root, InstructionOptions{Global: []string{filepath.Join(root, "global.md")}}); err != nil || strings.Contains(fmt.Sprint(docs), "SECRET") {
		t.Errorf("a global file in the project: %v %v", docs, err)
	}
}

func runSkill(t *testing.T, tool keel.Tool, args string) keel.Result {
	t.Helper()
	res, err := tool.Run(t.Context(), &keel.Call{Args: jsontext.Value(args)})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func text(r keel.Result) string {
	var s string
	for _, p := range r.Content {
		s += p.Text
	}
	return s
}

func TestSkillTool(t *testing.T) {
	skills := []Skill{
		{Name: "pdf", Dir: "/s/pdf", Path: "/s/pdf/SKILL.md", Body: "Convert $ARGUMENTS now."},
		{Name: "plain", Dir: "/s/plain", Body: "Plain body.\n"},
		{Name: "deploy", Body: "secret", DisableModelInvocation: true},
	}
	tool := SkillTool(skills)
	spec := tool.Spec()
	if spec.Name != "Skill" || !spec.ReadOnly || !strings.Contains(spec.Description, "pdf, plain") || strings.Contains(spec.Description, "deploy") {
		t.Fatalf("spec = %+v", spec)
	}
	if !jsontext.Value(spec.Schema).IsValid() {
		t.Fatal("invalid schema")
	}
	r := runSkill(t, tool, `{"skill":"/pdf","args":"a.pdf"}`)
	if r.IsError || !strings.Contains(text(r), "Convert a.pdf now.") || !strings.Contains(text(r), "/s/pdf") {
		t.Errorf("pdf = %q", text(r))
	}
	if d, ok := r.Details.(map[string]string); !ok || d["path"] != "/s/pdf/SKILL.md" {
		t.Errorf("details = %v", r.Details)
	}
	r = runSkill(t, tool, `{"skill":"plain","args":"x y"}`)
	if !strings.HasSuffix(text(r), "Plain body.\n\nARGUMENTS: x y\n") {
		t.Errorf("plain = %q", text(r))
	}
	r = runSkill(t, tool, `{"skill":"plain"}`)
	if !strings.HasSuffix(text(r), "Plain body.\n") {
		t.Errorf("plain no args = %q", text(r))
	}
	if r := runSkill(t, tool, `{"skill":"deploy"}`); !r.IsError || !strings.Contains(text(r), "only be invoked by the user") {
		t.Errorf("deploy = %q", text(r))
	}
	if r := runSkill(t, tool, `{"skill":"nope"}`); !r.IsError || !strings.Contains(text(r), "pdf, plain") {
		t.Errorf("unknown = %q", text(r))
	}
	if _, err := tool.Run(t.Context(), &keel.Call{Args: jsontext.Value(`{"skill":"pdf","x":1}`)}); err == nil {
		t.Error("unknown member accepted")
	}
	if d := SkillTool(nil).Spec().Description; strings.Contains(d, "Available skills") {
		t.Errorf("empty description = %q", d)
	}
}

func fixedNow() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) }

func TestSystemPrompt(t *testing.T) {
	_, root, leaf := setup(t)
	write(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
	docs := []Doc{{Path: "/p/AGENTS.md", Content: "  Use tabs.  \n"}}
	skills := []Skill{
		{Name: "pdf", Description: "PDF  forms.", WhenToUse: "When a PDF is attached."},
		{Name: "bare"},
		{Name: "hidden", Description: "x", DisableModelInvocation: true},
	}
	p := SystemPrompt(PromptOptions{Dir: leaf, Append: "Extra rule.", Docs: docs, Skills: skills, Now: fixedNow})
	for _, want := range []string{
		"Use Read to view files", "Use Edit for changes to existing files and Write only", "Grep to search file contents and Glob",
		"Use Bash", "Use Task", "load it with Skill",
		"Extra rule.", "Working directory: " + leaf, "Date: 2026-12-16", "Git repository: yes", "Branch: main",
		"<instructions path=\"/p/AGENTS.md\">\nUse tabs.\n</instructions>",
		"- pdf: PDF forms. When a PDF is attached.", "- bare\n",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(p, "hidden") {
		t.Error("hidden skill listed")
	}
	if i, j := strings.Index(p, "Extra rule."), strings.Index(p, "<env>"); i > j {
		t.Error("Append after env")
	}
	if p != SystemPrompt(PromptOptions{Dir: leaf, Append: "Extra rule.", Docs: docs, Skills: skills, Now: fixedNow}) {
		t.Error("prompt not deterministic")
	}

	// Only named tools; no Skill tool means no skills list.
	p = SystemPrompt(PromptOptions{Dir: leaf, Skills: skills, Now: fixedNow, ToolNames: []string{"Edit", "Glob"}})
	for _, bad := range []string{"Use Read", "Write only", "Grep to search", "Use Bash", "<skills>"} {
		if strings.Contains(p, bad) {
			t.Errorf("prompt mentions %q", bad)
		}
	}
	if !strings.Contains(p, "Use Glob to find files by name") {
		t.Error("Glob tip missing")
	}
	p = SystemPrompt(PromptOptions{Dir: leaf, Now: fixedNow, ToolNames: []string{}})
	if strings.Contains(p, "# Tools") {
		t.Error("tools section without tools")
	}

	// Base replaces the base prompt.
	p = SystemPrompt(PromptOptions{Dir: leaf, Base: "  Custom base. ", Now: fixedNow})
	if !strings.HasPrefix(p, "Custom base.\n\n<env>") {
		t.Errorf("base = %q", p[:40])
	}
	if SystemPrompt(PromptOptions{Dir: leaf}) == "" {
		t.Error("default Now")
	}
}

func TestSkillsBudget(t *testing.T) {
	var skills []Skill
	for i := range 10 {
		skills = append(skills, Skill{Name: "s" + string(rune('a'+i)), Description: strings.Repeat("é", 200)})
	}
	b := skillsBlock(skills, true)
	if len(b) > skillsBudget+600 || !strings.Contains(b, "…") {
		t.Errorf("block %d bytes", len(b))
	}
	if skillsBlock(skills[:0], true) != "" || skillsBlock(skills, false) != "" {
		t.Error("empty block")
	}
	if clipBytes("abcdef", 2) != "a…" || clipBytes("ab", 5) != "ab" {
		t.Errorf("clipBytes = %q", clipBytes("abcdef", 2))
	}
}

func TestGitInfo(t *testing.T) {
	tmp := t.TempDir()
	if repo, _ := gitInfo(tmp); repo {
		t.Skip("temp dir inside a git repository")
	}
	// Detached HEAD.
	write(t, filepath.Join(tmp, "r", ".git", "HEAD"), "0123456789abcdef0123456789abcdef01234567\n")
	if repo, b := gitInfo(filepath.Join(tmp, "r")); !repo || b != "(detached at 0123456789ab)" {
		t.Errorf("detached = %v %q", repo, b)
	}
	// A file that is not git's own does not go into the prompt.
	for i, text := range []string{"SECRET", "ref: SECRET", "ref: refs/heads/x\nSECRET", strings.Repeat("0", 39) + "g"} {
		dir := filepath.Join(tmp, fmt.Sprint("odd", i))
		write(t, filepath.Join(dir, "secret"), text)
		if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../secret", filepath.Join(dir, ".git", "HEAD")); err != nil {
			t.Fatal(err)
		}
		if repo, b := gitInfo(dir); !repo || b != "" {
			t.Errorf("HEAD with %q = %v %q", text, repo, b)
		}
	}
	// Nor does one that looks like it, if HEAD is a link.
	sha := strings.Repeat("0123456789abcdef", 4)
	for i, text := range []string{sha, sha[:40], "ref: refs/heads/main"} {
		dir := filepath.Join(tmp, fmt.Sprint("link", i))
		write(t, filepath.Join(dir, "token"), text)
		write(t, filepath.Join(dir, ".git", "x"), "")
		if err := os.Symlink("../token", filepath.Join(dir, ".git", "HEAD")); err != nil {
			t.Fatal(err)
		}
		if repo, b := gitInfo(dir); !repo || b != "" {
			t.Errorf("HEAD as a link to %q = %v %q", text, repo, b)
		}
	}
	long := strings.Repeat("a", 255)
	for text, want := range map[string]string{
		sha: "(detached at 0123456789ab)", sha[:41]: "", sha[:48]: "", sha + "0": "", strings.ToUpper(sha): "",
		"ref: refs/heads/a/b-c_1.2\n": "a/b-c_1.2", "ref: refs/heads/分支": "分支", "ref: refs/heads/" + long: long, "ref: refs/heads/" + long + "a": "",
		"ref: refs/heads/": "", "ref: refs/tags/v1": "", "ref: refs/heads/.invalid": "", "ref: refs/heads/a..b": "", "ref: refs/heads/a b": "",
		"ref: refs/heads/a//b": "", "ref: refs/heads/a/": "", "ref: refs/heads/a.lock": "", "ref: refs/heads/a.lock/b": "", "ref: refs/heads/a.": "",
		"ref: refs/heads/-a": "", "ref: refs/heads/a@{1}": "", "ref: refs/heads/a:b": "", "ref: refs/heads/a\u202eb": "", "ref: refs/heads/a\xff": "",
	} {
		write(t, filepath.Join(tmp, "text", ".git", "HEAD"), text)
		if repo, b := gitInfo(filepath.Join(tmp, "text")); !repo || b != want {
			t.Errorf("HEAD with %q = %v %q, want %q", text, repo, b, want)
		}
	}
	// Worktree: .git is a file.
	write(t, filepath.Join(tmp, "real", "HEAD"), "ref: refs/heads/feature/x\n")
	write(t, filepath.Join(tmp, "wt", ".git"), "gitdir: ../real\n")
	if repo, b := gitInfo(filepath.Join(tmp, "wt")); !repo || b != "feature/x" {
		t.Errorf("worktree = %v %q", repo, b)
	}
	write(t, filepath.Join(tmp, "wt2", ".git"), "garbage\n")
	if repo, b := gitInfo(filepath.Join(tmp, "wt2")); !repo || b != "" {
		t.Errorf("bad .git file = %v %q", repo, b)
	}
	write(t, filepath.Join(tmp, "wt3", ".git"), "gitdir: "+filepath.Join(tmp, "missing")+"\n")
	if repo, b := gitInfo(filepath.Join(tmp, "wt3")); !repo || b != "" {
		t.Errorf("missing gitdir = %v %q", repo, b)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "nohead", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if repo, b := gitInfo(filepath.Join(tmp, "nohead")); !repo || b != "" {
		t.Errorf("no HEAD = %v %q", repo, b)
	}
	p := SystemPrompt(PromptOptions{Dir: tmp, Now: fixedNow, ToolNames: []string{}})
	if !strings.Contains(p, "Git repository: no") {
		t.Error("non-repo env")
	}
}

func TestPlist(t *testing.T) {
	plist := "<dict><key>ProductName</key>\n<string>macOS</string><key>ProductVersion</key><string>26.5</string></dict>"
	if plistValue(plist, "ProductVersion") != "26.5" || plistValue(plist, "Nope") != "" || plistValue("<key>X</key>", "X") != "" {
		t.Error("plistValue")
	}
	_ = osVersion()
}

func TestLoad(t *testing.T) {
	_, root, leaf := setup(t)
	write(t, filepath.Join(root, "AGENTS.md"), "Project rule.")
	write(t, filepath.Join(root, ".claude", "skills", "pdf", "SKILL.md"), "---\ndescription: PDFs.\n---\nbody")
	prompt, skills, err := Load(leaf)
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) != 1 || skills[0].Name != "pdf" || !strings.Contains(prompt, "Project rule.") || !strings.Contains(prompt, "- pdf: PDFs.") {
		t.Fatalf("Load: %q %+v", prompt, skills)
	}
}
