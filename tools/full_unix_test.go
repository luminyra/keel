//go:build unix

package tools

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A search that runs out of open files says that it missed some.
func TestSearchTooManyOpen(t *testing.T) {
	dir := t.TempDir()
	const levels = 150
	write(t, dir, map[string]string{"top.txt": "needle\n", strings.Repeat("d/", levels) + "deep.txt": "needle\n", strings.Repeat("d/", levels-10) + "z.txt": ""})
	search := func() (grep, glob string) {
		_, grep, err := run(t, Grep(Options{}), dir, nil, map[string]any{"pattern": "needle"})
		if err != nil {
			t.Error(err)
		}
		_, glob, err = run(t, Glob(Options{}), dir, nil, map[string]any{"pattern": "**/*.txt"})
		if err != nil {
			t.Error(err)
		}
		return grep, glob
	}
	const note = "the system allows no more open files"
	grep, glob := search()
	for _, text := range []string{grep, glob} {
		if !strings.Contains(text, "deep.txt") || strings.Contains(text, note) {
			t.Errorf("a search of everything: %s", text)
		}
	}

	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &old); err != nil {
		t.Fatal(err)
	}
	low := old
	low.Cur = 100
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
		t.Skip(err)
	}
	grep, glob = search()
	_, missed, err := run(t, Grep(Options{}), dir, nil, map[string]any{"pattern": "nowhere"})
	_, deeper, _ := run(t, Grep(Options{}), filepath.Join(dir, strings.Repeat("d/", levels-10)), nil, map[string]any{"pattern": "needle"})
	if e := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &old); e != nil {
		t.Fatal(e)
	}
	for _, text := range []string{grep, glob} {
		if !strings.Contains(text, "top.txt") || strings.Contains(text, "deep.txt") || !strings.Contains(text, note) {
			t.Errorf("a search with few open files: %s", text)
		}
	}
	if err != nil || !strings.HasPrefix(missed, "No matches found.") || !strings.Contains(missed, note) {
		t.Errorf("no matches with few open files: %s %v", missed, err)
	}
	// As the note says.
	if !strings.Contains(deeper, "deep.txt") || strings.Contains(deeper, note) {
		t.Errorf("a search further down: %s", deeper)
	}
}
