package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func tree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".gitignore":          "*.log\n/build/\nnode_modules/\n!keep.log\n# comment\n\n",
		"main.go":             "package main\n",
		"README.md":           "# hi\n",
		"app.log":             "x",
		"keep.log":            "x",
		"build/out.go":        "package out\n",
		"src/build/inner.go":  "package inner\n",
		"src/a.ts":            "a",
		"src/b.tsx":           "b",
		"src/.gitignore":      "gen/\n*.tmp\n",
		"src/gen/g.go":        "package g\n",
		"src/x.tmp":           "t",
		"node_modules/m/i.js": "m",
		".git/config":         "c",
	})
	return dir
}

func globFiles(t *testing.T, dir string, args m) []string {
	t.Helper()
	res, _, err := run(t, Glob(Options{}), dir, nil, args)
	if err != nil {
		t.Fatal(err)
	}
	var rel []string
	for _, f := range res.Details.(GlobDetails).Files {
		r, _ := filepath.Rel(dir, f)
		rel = append(rel, filepath.ToSlash(r))
	}
	slices.Sort(rel)
	return rel
}

func TestGlob(t *testing.T) {
	dir := tree(t)
	tests := []struct {
		args m
		want []string
	}{
		{m{"pattern": "**/*.go"}, []string{"main.go", "src/build/inner.go"}},
		{m{"pattern": "*.go"}, []string{"main.go"}},
		{m{"pattern": "src/*.{ts,tsx}"}, []string{"src/a.ts", "src/b.tsx"}},
		{m{"pattern": "**/*.log"}, []string{"keep.log"}},
		{m{"pattern": "*.go", "path": "src/build"}, []string{"inner.go"}},
		{m{"pattern": filepath.ToSlash(dir) + "/src/*.ts"}, []string{"src/a.ts"}},
		{m{"pattern": "./main.go"}, []string{"main.go"}},
	}
	for _, tt := range tests {
		got := globFiles(t, dir, tt.args)
		if tt.args["path"] == "src/build" {
			got = []string{filepath.Base(got[0])}
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%v: %v, want %v", tt.args, got, tt.want)
		}
	}
	_, text, err := run(t, Glob(Options{}), dir, nil, m{"pattern": "*.nothing"})
	if err != nil || text != "No files found." {
		t.Fatalf("%q %v", text, err)
	}
	if _, _, err := run(t, Glob(Options{}), dir, nil, m{"pattern": "*", "path": "main.go"}); err == nil {
		t.Fatal("file as path")
	}
	if _, _, err := run(t, Glob(Options{}), dir, nil, m{}); err == nil {
		t.Fatal("no pattern")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Glob(Options{}).Run(ctx, newCall(t, dir, nil, m{"pattern": "**"})); err == nil {
		t.Fatal("canceled walk")
	}
}

func TestGlobOrderAndCap(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour)
	for i := range 105 {
		p := filepath.Join(dir, fmt.Sprintf("f%03d.txt", i))
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(i) * time.Second)
		_ = os.Chtimes(p, mt, mt)
	}
	res, text, err := run(t, Glob(Options{}), dir, nil, m{"pattern": "*.txt"})
	if err != nil {
		t.Fatal(err)
	}
	d := res.Details.(GlobDetails)
	if !d.Truncated || d.Total != 105 || len(d.Files) != 100 || filepath.Base(d.Files[0]) != "f104.txt" {
		t.Fatalf("%+v", d.Files[:2])
	}
	if !strings.Contains(text, "Showing 100 of 105") {
		t.Fatal(text[len(text)-80:])
	}
}

func TestIgnorer(t *testing.T) {
	dir := tree(t)
	ig := newIgnorer(dir)
	ig.load(dir)
	ig.load(filepath.Join(dir, "src"))
	for rel, want := range map[string]bool{
		"app.log":        true,
		"keep.log":       false,
		"build":          true,
		"src/build":      false,
		"node_modules":   true,
		"src/gen":        true,
		"src/x.tmp":      true,
		"main.go":        false,
		"src/deep/z.log": true,
	} {
		isDir := !strings.Contains(filepath.Base(rel), ".")
		if got := ig.ignored(filepath.Join(dir, rel), isDir); got != want {
			t.Errorf("%s: %v", rel, got)
		}
	}
	if ig.ignored(dir, true) || ig.ignored("/elsewhere", false) {
		t.Fatal("root or outside ignored")
	}
	// A search in a subdirectory honors the parents' .gitignore files.
	sub := newIgnorer(filepath.Join(dir, "src", "build"))
	if sub.top != dir || !sub.ignored(filepath.Join(dir, "src", "build", "x.log"), false) || !sub.ignored(filepath.Join(dir, "src", "build", "y.tmp"), false) {
		t.Fatalf("top %s", sub.top)
	}
}
