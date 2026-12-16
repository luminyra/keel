package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/loom"
)

func TestReadLines(t *testing.T) {
	dir := t.TempDir()
	var long []string
	for i := 1; i <= 2500; i++ {
		long = append(long, fmt.Sprintf("line %d", i))
	}
	write(t, dir, map[string]string{
		"a.txt":     "\uFEFFone\r\ntwo\nthree",
		"long.txt":  strings.Join(long, "\n") + "\n",
		"empty.txt": "",
		"wide.txt":  strings.Repeat("x", 3000) + "\n",
	})
	tool := Read(Options{})
	tests := []struct {
		name string
		args m
		want []string
		not  []string
		err  string
	}{
		{"numbered", m{"file_path": "a.txt"}, []string{"     1\tone\n", "     2\ttwo\n", "     3\tthree\n"}, []string{"\r", "\uFEFF", "Showing"}, ""},
		{"offset", m{"file_path": "a.txt", "offset": 2, "limit": 1}, []string{"     2\ttwo\n", "Showing lines 2-2 of 3. Use offset=3"}, []string{"one"}, ""},
		{"default limit", m{"file_path": "long.txt"}, []string{"  2000\tline 2000\n", "Showing lines 1-2000 of 2500. Use offset=2001"}, []string{"line 2001\n"}, ""},
		{"empty", m{"file_path": "empty.txt"}, []string{"empty"}, nil, ""},
		{"wide", m{"file_path": "wide.txt"}, []string{"[line truncated]"}, nil, ""},
		{"past end", m{"file_path": "a.txt", "offset": 9}, nil, nil, "past the end"},
		{"missing", m{"file_path": "nope.txt"}, nil, nil, "does not exist"},
		{"directory", m{"file_path": "."}, nil, nil, "is a directory"},
		{"no path", m{}, nil, nil, "file_path is required"},
		{"negative", m{"file_path": "a.txt", "offset": -1}, nil, nil, "negative"},
		{"negative limit", m{"file_path": "a.txt", "limit": -1}, nil, nil, "negative"},
		{"unknown arg", m{"file_path": "a.txt", "x": 1}, nil, nil, "invalid arguments"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, text, err := run(t, tool, dir, nil, tt.args)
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
					t.Errorf("missing %q in\n%.300s", w, text)
				}
			}
			for _, n := range tt.not {
				if strings.Contains(text, n) {
					t.Errorf("unexpected %q", n)
				}
			}
		})
	}
}

func TestReadOutputCap(t *testing.T) {
	dir := t.TempDir()
	line := strings.Repeat("y", 1000)
	var b strings.Builder
	for range 200 {
		b.WriteString(line + "\n")
	}
	write(t, dir, map[string]string{"big.txt": b.String()})
	_, text, err := run(t, Read(Options{}), dir, nil, m{"file_path": "big.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(text) > maxOutputBytes+200 || !strings.Contains(text, "of 200. Use offset=") {
		t.Fatalf("len %d, tail %q", len(text), text[len(text)-80:])
	}
}

func TestReadBinaryAndImage(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"x.bin":   "abc",
		"nul.dat": "ab\x00cd",
		"p.png":   "\x89PNG fake",
	})
	tool := Read(Options{Dir: dir})
	if _, _, err := run(t, tool, "", nil, m{"file_path": "x.bin"}); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("bin: %v", err)
	}
	if _, _, err := run(t, tool, "", nil, m{"file_path": "nul.dat"}); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("nul: %v", err)
	}
	st := &keel.State{}
	res, _, err := run(t, tool, "", st, m{"file_path": "p.png"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content) != 2 || res.Content[1].Kind != loom.PartImage || res.Content[1].Media.MIMEType != "image/png" {
		t.Fatalf("content %+v", res.Content)
	}
	if _, ok := st.Load(readKey(filepath.Join(dir, "p.png"))); !ok {
		t.Fatal("image read not recorded")
	}
	big := filepath.Join(dir, "big.jpg")
	if err := os.WriteFile(big, make([]byte, maxImageBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run(t, tool, "", nil, m{"file_path": big}); err == nil {
		t.Fatal("big image read")
	}
}

func TestReadRecords(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.txt": "1\n2\n3\n"})
	p := filepath.Join(dir, "a.txt")
	st := &keel.State{}
	if _, _, err := run(t, Read(Options{}), dir, st, m{"file_path": "a.txt", "limit": 2}); err != nil {
		t.Fatal(err)
	}
	v, _ := st.Load(readKey(p))
	if v.(readRecord).full {
		t.Fatal("partial read recorded as full")
	}
	if _, _, err := run(t, Read(Options{}), dir, st, m{"file_path": p}); err != nil {
		t.Fatal(err)
	}
	v, _ = st.Load(readKey(p))
	if !v.(readRecord).full {
		t.Fatal("full read recorded as partial")
	}
}

func TestReadCanceled(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.txt": "x\n"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Read(Options{}).Run(ctx, newCall(t, dir, nil, m{"file_path": "a.txt"})); err == nil {
		t.Fatal("no error")
	}
}

func TestScopes(t *testing.T) {
	dir := t.TempDir()
	for _, tt := range []struct {
		tool keel.Tool
		args m
		want string
	}{
		{Read(Options{}), m{"file_path": "a/b.txt"}, filepath.Join(dir, "a/b.txt")},
		{Write(Options{}), m{"file_path": "/etc/../tmp/x", "content": ""}, "/tmp/x"},
		{Edit(Options{}), m{"file_path": "x", "old_string": "a", "new_string": "b"}, filepath.Join(dir, "x")},
		{Glob(Options{}), m{"pattern": "**/*.go", "path": "sub"}, filepath.Join(dir, "sub")},
		{Glob(Options{}), m{"pattern": "/var/log/*.log"}, "/var/log"},
		{Grep(Options{}), m{"pattern": "x"}, dir},
		{Grep(Options{}), m{"pattern": "x", "path": "f.go"}, filepath.Join(dir, "f.go")},
	} {
		sc, err := tt.tool.(keel.Scoper).Scope(newCall(t, dir, nil, tt.args))
		if err != nil {
			t.Fatal(err)
		}
		if len(sc.Paths) != 1 || sc.Paths[0] != tt.want {
			t.Errorf("%s %v: %v, want %s", tt.tool.Spec().Name, tt.args, sc.Paths, tt.want)
		}
	}
	for _, tool := range Files(Options{}) {
		if _, err := tool.(keel.Scoper).Scope(newCall(t, dir, nil, m{"bogus": 1})); err == nil {
			t.Errorf("%s: no error for bad args", tool.Spec().Name)
		}
	}
	home, _ := os.UserHomeDir()
	sc, err := Read(Options{}).(keel.Scoper).Scope(newCall(t, dir, nil, m{"file_path": "~/x"}))
	if err != nil || sc.Paths[0] != filepath.Join(home, "x") {
		t.Fatalf("home: %v %v", sc, err)
	}
}

func TestSpecs(t *testing.T) {
	want := map[string][3]bool{ // read-only, edits, idempotent
		"Read": {true, false, true}, "Write": {false, true, true}, "Edit": {false, true, false},
		"Glob": {true, false, true}, "Grep": {true, false, true},
	}
	for _, tool := range Files(Options{}) {
		s := tool.Spec()
		w, ok := want[s.Name]
		if !ok || s.ReadOnly != w[0] || s.Edits != w[1] || s.Idempotent != w[2] {
			t.Errorf("%s: %+v", s.Name, s)
		}
		if s.Description == "" || len(s.Schema) == 0 {
			t.Errorf("%s: no description or schema", s.Name)
		}
	}
}

func TestBaseDir(t *testing.T) {
	wd, _ := os.Getwd()
	if got := (Options{}).baseDir(nil); got != wd {
		t.Fatalf("%s", got)
	}
	if _, err := (Options{}).resolve(nil, ""); err == nil {
		t.Fatal("empty path accepted")
	}
	if _, tracked, ok := recall(nil, "/x"); tracked || !ok {
		t.Fatal("recall without state")
	}
	remember(nil, "/x", nil, true)
}
