package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
)

// readFirst reads the file into a fresh state, as the model would.
func readFirst(t *testing.T, dir, name string) *keel.State {
	t.Helper()
	st := &keel.State{}
	if _, _, err := run(t, Read(Options{}), dir, st, m{"file_path": name}); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestEdit(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		args     m
		want     string
		err      string
		fuzzy    bool
		contains string
	}{
		{name: "exact", content: "a\nb\nc\n", args: m{"old_string": "b", "new_string": "B"}, want: "a\nB\nc\n", contains: "-b\n+B"},
		{name: "not unique", content: "x x", args: m{"old_string": "x", "new_string": "y"}, err: "occurs 2 times"},
		{name: "replace all", content: "x x", args: m{"old_string": "x", "new_string": "y", "replace_all": true}, want: "y y", contains: "2 replacements"},
		{name: "missing", content: "abc", args: m{"old_string": "zzz", "new_string": "y"}, err: "not found"},
		{name: "same", content: "abc", args: m{"old_string": "a", "new_string": "a"}, err: "the same"},
		{name: "empty old", content: "abc", args: m{"old_string": "", "new_string": "a"}, err: "must not be empty"},
		{name: "crlf kept", content: "one\r\ntwo\r\nthree\r\n", args: m{"old_string": "two\nthree", "new_string": "2\n3"}, want: "one\r\n2\r\n3\r\n"},
		{name: "bom kept", content: "\uFEFFhello world", args: m{"old_string": "hello", "new_string": "bye"}, want: "\uFEFFbye world"},
		{name: "smart quotes", content: "say “hi” — now\n", args: m{"old_string": `say "hi" - now`, "new_string": "said"}, want: "said\n", fuzzy: true},
		{name: "trailing space", content: "func a() {  \n\treturn\n}\n", args: m{"old_string": "func a() {\n\treturn", "new_string": "func b() {\n\treturn"}, want: "func b() {\n\treturn\n}\n", fuzzy: true},
		{name: "fuzzy ambiguous", content: "‘a’ ‘a’", args: m{"old_string": "'a'", "new_string": "b"}, err: "normalized form occurs 2 times"},
		{name: "unchanged", content: "a b", args: m{"old_string": "a b", "new_string": "a b"}, err: "unchanged"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, map[string]string{"f.txt": tt.content})
			st := readFirst(t, dir, "f.txt")
			tt.args["file_path"] = "f.txt"
			res, text, err := run(t, Edit(Options{}), dir, st, tt.args)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := read(t, filepath.Join(dir, "f.txt")); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
			d := res.Details.(EditDetails)
			if d.Fuzzy != tt.fuzzy {
				t.Errorf("fuzzy = %v", d.Fuzzy)
			}
			if tt.contains != "" && !strings.Contains(text, tt.contains) {
				t.Errorf("missing %q in %q", tt.contains, text)
			}
		})
	}
}

func TestEditPreconditions(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"f.txt": "alpha beta", "bad.txt": "\xff\xfe"})
	p := filepath.Join(dir, "f.txt")
	tool := Edit(Options{})
	if _, _, err := run(t, tool, dir, nil, m{"file_path": "f.txt", "old_string": "alpha", "new_string": "x"}); err == nil || !strings.Contains(err.Error(), "has not been read") {
		t.Fatalf("unread: %v", err)
	}
	if _, _, err := run(t, tool, dir, nil, m{"file_path": "nope", "old_string": "a", "new_string": "x"}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing: %v", err)
	}
	if _, _, err := run(t, tool, dir, nil, m{"file_path": ".", "old_string": "a", "new_string": "x"}); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("dir: %v", err)
	}
	if _, _, err := run(t, tool, dir, nil, m{"old_string": "a", "new_string": "x"}); err == nil {
		t.Fatal("no path")
	}
	st := readFirst(t, dir, "bad.txt")
	if _, _, err := run(t, tool, dir, st, m{"file_path": "bad.txt", "old_string": "a", "new_string": "x"}); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("utf8: %v", err)
	}

	// Stale but still matching: applied with a note.
	st = readFirst(t, dir, "f.txt")
	future := time.Now().Add(time.Hour)
	if err := os.WriteFile(p, []byte("alpha beta gamma"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(p, future, future)
	_, text, err := run(t, tool, dir, st, m{"file_path": "f.txt", "old_string": "gamma", "new_string": "delta"})
	if err != nil || !strings.Contains(text, "changed on disk") {
		t.Fatalf("stale: %v %q", err, text)
	}
	// The edit refreshed the record: a second edit has no stale note.
	_, text, err = run(t, tool, dir, st, m{"file_path": "f.txt", "old_string": "delta", "new_string": "omega"})
	if err != nil || strings.Contains(text, "changed on disk") {
		t.Fatalf("refresh: %v %q", err, text)
	}
	// Stale and not matching: tells the model to read again.
	_ = os.WriteFile(p, []byte("rewritten"), 0o644)
	future = future.Add(time.Hour)
	_ = os.Chtimes(p, future, future)
	if _, _, err := run(t, tool, dir, st, m{"file_path": "f.txt", "old_string": "omega", "new_string": "x"}); err == nil || !strings.Contains(err.Error(), "read it again") {
		t.Fatalf("stale miss: %v", err)
	}
}

func TestNormalize(t *testing.T) {
	n := normalize("a—b  \n“q”\t\nend  ")
	if n.s != "a-b\n\"q\"\nend" {
		t.Fatalf("%q", n.s)
	}
	if len(n.starts) != len(n.s) || len(n.ends) != len(n.s) {
		t.Fatal("map length")
	}
	if _, _, c := fuzzyFind("abc", "   "); c != 0 {
		t.Fatal("blank old matched")
	}
	s, e, c := fuzzyFind("x ‘y’ z", "'y'")
	if c != 1 || "x ‘y’ z"[s:e] != "‘y’" {
		t.Fatalf("%d %d %d", s, e, c)
	}
}

func TestUnifiedDiff(t *testing.T) {
	a := "1\n2\n3\n4\n5\n6\n7\n8\n9\n"
	b := "1\n2\n3\n4\nFIVE\n6\n7\n8\n9\n"
	d := unifiedDiff("f", a, b)
	want := "--- f\n+++ f\n@@ -2,7 +2,7 @@\n 2\n 3\n 4\n-5\n+FIVE\n 6\n 7\n 8\n"
	if d != want {
		t.Fatalf("%q", d)
	}
	if got := cutDiff(strings.Repeat("line\n", 100), 20); !strings.HasPrefix(got, "line\nline\nline\nline\n…") {
		t.Fatalf("%q", got)
	}
	if cutDiff("short", 20) != "short" {
		t.Fatal("cut short diff")
	}
}
