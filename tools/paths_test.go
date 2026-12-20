package tools

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/luminyra/keel"
)

func TestScopeFollowsLinks(t *testing.T) {
	ws, out := t.TempDir(), t.TempDir()
	write(t, ws, map[string]string{".git/config": "", "a.txt": ""})
	for name, target := range map[string]string{
		"out":     out,                                 // a directory outside
		"dangle":  filepath.Join(out, "new.txt"),       // a link to a file not yet there
		"cfg":     filepath.Join(ws, ".git", "config"), // a link into .git
		"rel":     "a.txt",                             // a link inside
		"rel-out": filepath.Join("..", filepath.Base(out), "x"),
	} {
		if err := os.Symlink(target, filepath.Join(ws, name)); err != nil {
			t.Fatal(err)
		}
	}
	scope := func(dir, p string) []string {
		t.Helper()
		sc, err := Write(Options{}).(keel.Scoper).Scope(newCall(t, dir, nil, m{"file_path": p, "content": ""}))
		if err != nil {
			t.Fatal(err)
		}
		return sc.Paths
	}
	j := filepath.Join
	for p, want := range map[string][]string{
		"a.txt":       {j(ws, "a.txt")},
		"new/b.txt":   {j(ws, "new/b.txt")},
		"out/x/y.txt": {j(ws, "out/x/y.txt"), realPath(j(out, "x/y.txt"))},
		"dangle":      {j(ws, "dangle"), realPath(j(out, "new.txt"))},
		"cfg":         {j(ws, "cfg"), j(ws, ".git/config")},
		"rel":         {j(ws, "rel"), j(ws, "a.txt")},
		"rel-out":     {j(ws, "rel-out"), realPath(j(out, "x"))},
	} {
		if got := scope(ws, p); !slices.Equal(got, want) {
			t.Errorf("scope of %s = %q, want %q", p, got, want)
		}
	}
	// Links the working directory is reached through do not matter.
	via := j(t.TempDir(), "via")
	if err := os.Symlink(ws, via); err != nil {
		t.Fatal(err)
	}
	if got := scope(via, "a.txt"); !slices.Equal(got, []string{j(via, "a.txt")}) {
		t.Errorf("scope through a linked directory = %q", got)
	}
	// A loop of links ends.
	if err := os.Symlink("loop", j(ws, "loop")); err != nil {
		t.Fatal(err)
	}
	_ = scope(ws, "loop")
}

func TestWriteAtomicKeepsLinks(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"target": "old"})
	link := filepath.Join(dir, "link")
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(link, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", err)
	}
	if read(t, filepath.Join(dir, "target")) != "new" {
		t.Error("the target was not written")
	}
}
