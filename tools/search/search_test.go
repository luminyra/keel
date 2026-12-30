package search

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
)

func call(t *testing.T, args map[string]any) *keel.Call {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return &keel.Call{Args: b, Dir: "/work"}
}

// Files that are nowhere on this machine.
func TestElsewhere(t *testing.T) {
	var ig Ignore
	ig.Add("/work", "*.log\nout/\n")
	ig.Add("/work/src", "!keep.log\n/a.go\r\n")
	for p, want := range map[string]bool{"/work/x.log": true, "/work/src/keep.log": false, "/work/src/a.go": true, "/work/a.go": false, "/workshop/x.log": false, "/work": false} {
		if ig.Ignored(p, false) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
	if !ig.Ignored("/work/src/out", true) || ig.Ignored("/work/src/out", false) {
		t.Error("a pattern for directories")
	}
	var root Ignore
	root.Add("/", "/tmp\n")
	if !root.Ignored("/tmp", true) || root.Ignored("/a/tmp", true) {
		t.Error("the root directory")
	}

	g, err := NewGrep(call(t, map[string]any{"pattern": "B+", "-i": true, "glob": "src/*.go", "output_mode": "content", "-C": 1}))
	if err != nil {
		t.Fatal(err)
	}
	if !g.Wants("src/x.go") || g.Wants("x.go") || g.Path != "" || g.Regexp.String() != "(?i)B+" {
		t.Errorf("%+v", g)
	}
	g.Add("/work/src/x.go", []byte("a\nb\nc\nd\n"))
	g.Add("/work/src/bin.go", []byte("b\x00"))
	g.Add("/work/src/big.go", []byte(strings.Repeat("b", MaxFileBytes+1)))
	r := g.Result("\n[note]\n")
	if want := "/work/src/x.go-1-a\n/work/src/x.go:2:b\n/work/src/x.go-3-c\n\n[note]\n"; r.Content[0].Text != want || r.Details != (GrepDetails{"content", 1, 1}) {
		t.Errorf("%q %+v", r.Content[0].Text, r.Details)
	}
	if _, err := NewGrep(call(t, map[string]any{"pattern": "("})); err == nil {
		t.Error("a bad expression")
	}

	f, err := NewGlob(call(t, map[string]any{"pattern": "/srv/app/{a.go,*.ts}"}))
	if err != nil || f.Path != "/srv/app" || !f.Wants("b.ts") || !slices.Equal(f.Literals(), []string{"a.go"}) {
		t.Fatalf("%+v %v", f, err)
	}
	now := time.Now()
	f.Add("/srv/app/unknown.ts", time.Time{})
	f.Add("/srv/app/b.ts", now)
	f.Add("/srv/app/a.go", now)
	if got := f.Result("").Details.(GlobDetails); fmt.Sprint(got.Files) != "[/srv/app/a.go /srv/app/b.ts /srv/app/unknown.ts]" || got.Total != 3 {
		t.Errorf("%+v", got)
	}
}

func TestExpandBraces(t *testing.T) {
	for in, want := range map[string][]string{
		"a":           {"a"},
		"*.{ts,tsx}":  {"*.ts", "*.tsx"},
		"{a,b}/{c,d}": {"a/c", "b/c", "a/d", "b/d"},
		"x{a,{b,c}}":  {"xa", "xb", "xc"},
		"broken{a,b":  {"broken{a,b"},
	} {
		got, err := expandBraces(in)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", in, got)
		}
	}
}

// Braces stand for a limited number of patterns, which are counted before they
// are made.
func TestExpandBracesLimit(t *testing.T) {
	list := func(n int) string { return "{" + strings.Repeat("a,", n-1) + "a}" }
	for in, ok := range map[string]bool{
		list(1000): true, list(1001): false, list(25) + list(40): true, list(26) + list(40): false,
		strings.Repeat("{a,b}", 40): false, strings.Repeat("{a,", 40) + "b" + strings.Repeat("}", 40): true,
		strings.Repeat("{", 2000) + strings.Repeat("{a,b}", 10) + strings.Repeat("}", 2000): false,
		strings.Repeat("a", 4096): true, strings.Repeat("a", 4097): false, strings.Repeat("{a}", 1000): true,
	} {
		g, err := NewGlob(call(t, map[string]any{"pattern": in}))
		if (err == nil) != ok || ok && len(g.patterns) > maxGlobPatterns {
			t.Errorf("Glob %.60q: %v", in, err)
		}
		if _, err := NewGrep(call(t, map[string]any{"pattern": "x", "glob": in})); (err == nil) != ok {
			t.Errorf("Grep %.60q: %v", in, err)
		}
	}
}

func TestParseIgnore(t *testing.T) {
	for line, want := range map[string]string{
		"":        "",
		"# c":     "",
		"/":       "",
		"a/b/":    "a/b anchored dir",
		"!x":      "x negate",
		`\!x`:     "!x",
		`\#x`:     "#x",
		"trail  ": "trail",
		`sp\ `:    "sp ",
		"/root":   "root anchored",
		"**/deep": "**/deep anchored",
		"win\r":   "win",
	} {
		r, ok := parseIgnore("", line)
		got := ""
		if ok {
			got = strings.Join(r.segs, "/")
			if r.anchored {
				got += " anchored"
			}
			if r.dirOnly {
				got += " dir"
			}
			if r.negate {
				got += " negate"
			}
		}
		if got != want {
			t.Errorf("%q: %q, want %q", line, got, want)
		}
	}
	for pat, cases := range map[string]map[string]bool{
		"a/**/b": {"a/b": true, "a/x/y/b": true, "a/b/c": false},
		"**/z":   {"z": true, "q/z": true, "q/zz": false},
		"a/**":   {"a/x": true, "a/x/y": true},
		"/x":     {"x": true, "y/x": false},
	} {
		r, _ := parseIgnore("", pat)
		for name, want := range cases {
			if got := r.match(name); got != want {
				t.Errorf("%s ~ %s: %v", pat, name, got)
			}
		}
	}
}
