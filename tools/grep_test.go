package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGrep(t *testing.T) {
	dir := tree(t)
	write(t, dir, map[string]string{
		"lib/x.go":  "package lib\n\nfunc Hello() {}\nfunc world() {}\n// HELLO again\n",
		"lib/y.py":  "def hello():\n    pass\n",
		"lib/z.bin": "hello\x00binary",
		"crlf.txt":  "hello\r\nbye\r\n",
	})
	p := func(rel string) string { return filepath.Join(dir, rel) }
	tests := []struct {
		name string
		args m
		want []string
		not  []string
		err  string
	}{
		{name: "files", args: m{"pattern": "hello"}, want: []string{"Found 2 files", p("lib/y.py"), p("crlf.txt")}, not: []string{"z.bin", "x.go"}},
		{name: "ignore case", args: m{"pattern": "hello", "-i": true}, want: []string{"Found 3 files", p("lib/x.go")}},
		{name: "type", args: m{"pattern": "hello", "-i": true, "type": "go"}, want: []string{"Found 1 files", p("lib/x.go")}, not: []string{"y.py"}},
		{name: "glob", args: m{"pattern": "hello", "glob": "*.{py,txt}"}, want: []string{"Found 2 files"}},
		{name: "glob path", args: m{"pattern": "hello", "-i": true, "glob": "lib/**"}, want: []string{"Found 2 files"}, not: []string{"crlf"}},
		{name: "content", args: m{"pattern": "func", "output_mode": "content"}, want: []string{p("lib/x.go") + ":3:func Hello() {}", p("lib/x.go") + ":4:func world() {}"}},
		{name: "content no numbers", args: m{"pattern": "world", "output_mode": "content", "-n": false}, want: []string{p("lib/x.go") + ":func world() {}"}},
		{name: "context", args: m{"pattern": "world", "output_mode": "content", "-B": 1, "-A": 1}, want: []string{"x.go-3-func Hello", "x.go:4:func world", "x.go-5-// HELLO"}},
		{name: "context C", args: m{"pattern": "^package|HELLO", "output_mode": "content", "-C": 0, "path": "lib/x.go"}, want: []string{"x.go:1:package lib", "x.go:5:// HELLO"}},
		{name: "groups", args: m{"pattern": "^package|HELLO", "output_mode": "content", "-A": 1, "path": "lib/x.go"}, want: []string{"x.go-2-\n--\n"}},
		{name: "count", args: m{"pattern": "func", "output_mode": "count"}, want: []string{"Found 2 matches in 1 files", p("lib/x.go") + ":2"}},
		{name: "multiline", args: m{"pattern": "Hello.*world", "multiline": true, "output_mode": "content"}, want: []string{":3:func Hello", ":4:func world"}},
		{name: "crlf", args: m{"pattern": "hello$", "output_mode": "content"}, want: []string{"crlf.txt:1:hello"}},
		{name: "single file", args: m{"pattern": "pass", "path": "lib/y.py"}, want: []string{p("lib/y.py")}},
		{name: "none", args: m{"pattern": "nothing-here"}, want: []string{"No matches found."}},
		{name: "head limit", args: m{"pattern": "func", "output_mode": "content", "head_limit": 1}, want: []string{"func Hello", "Showing results 1-1 of 2. Use offset=1"}, not: []string{"world"}},
		{name: "offset", args: m{"pattern": "func", "output_mode": "content", "offset": 1}, want: []string{"func world"}, not: []string{"Hello"}},
		{name: "bad regexp", args: m{"pattern": "("}, err: "invalid regular expression"},
		{name: "bad mode", args: m{"pattern": "x", "output_mode": "lines"}, err: "unknown output_mode"},
		{name: "bad type", args: m{"pattern": "x", "type": "cobol"}, err: "unknown type"},
		{name: "negative", args: m{"pattern": "x", "-A": -1}, err: "negative"},
		{name: "no pattern", args: m{}, err: "pattern is required"},
		{name: "missing path", args: m{"pattern": "x", "path": "nope"}, err: "cannot search"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, text, err := run(t, Grep(Options{}), dir, nil, tt.args)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("missing %q in\n%s", w, text)
				}
			}
			for _, n := range tt.not {
				if strings.Contains(text, n) {
					t.Errorf("unexpected %q in\n%s", n, text)
				}
			}
		})
	}
}

func TestGrepSkips(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.txt")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxGrepFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, ok := readText(big); ok {
		t.Fatal("big file read")
	}
	if _, ok := readText(filepath.Join(dir, "missing")); ok {
		t.Fatal("missing file read")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Grep(Options{}).Run(ctx, newCall(t, dir, nil, m{"pattern": "x"})); err == nil {
		t.Fatal("canceled")
	}
}

func TestPaginate(t *testing.T) {
	entries := []string{"a", "b", "c"}
	if got := paginate(entries, 5, 0); got != "" {
		t.Fatalf("%q", got)
	}
	if got := paginate(entries, 0, 0); got != "a\nb\nc\n" {
		t.Fatalf("%q", got)
	}
	long := []string{strings.Repeat("x", maxOutputBytes-1), "y"}
	if got := paginate(long, 0, 0); !strings.Contains(got, "Showing results 1-1 of 2") {
		t.Fatalf("%q", got[len(got)-60:])
	}
	if cutLine("héllo", 2) != "h… [line truncated]" {
		t.Fatal(cutLine("héllo", 2))
	}
}
