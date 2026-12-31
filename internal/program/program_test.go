package program

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIn(t *testing.T) {
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	for _, d := range []string{"work", "bin", "work/sub"} {
		if err := os.Mkdir(in(d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(in(d), "a"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"bin/to-work": "work/a", "work/to-bin": "bin/a", "alias": "work", "sub": "work/sub"} {
		if err := os.Symlink(in(target), in(link)); err != nil {
			t.Skip(err)
		}
	}
	for file, want := range map[string]bool{
		"bin/a": false, "work/a": true, "bin/to-work": true, "work/to-bin": true, "alias/a": true, "bin/none": false, "work/none": true,
	} {
		if _, got := In(in(file), []string{in("work")}); got != want {
			t.Errorf("In(%s) = %v", file, got)
		}
	}
	// A system directory with a link, as /usr/bin/ls is on Ubuntu 26.04.
	system := SystemDirs
	SystemDirs = []string{in("bin")}
	defer func() { SystemDirs = system }()
	for root, want := range map[string]bool{"/": false, dir: false, in("work"): true} {
		if _, got := In(in("bin/to-work"), []string{root}); got != want {
			t.Errorf("In with root %s = %v", root, got)
		}
	}
	if _, got := In(in("bin/to-work"), []string{"/", in("work")}); !got {
		t.Error("In misses the second root")
	}
	SystemDirs = system
	for d, want := range map[string]bool{"work": true, "work/sub": true, "alias/sub": true, "sub": true, "bin": false, "none": false} {
		if got := DirIn(in(d), []string{in("work")}); got != want {
			t.Errorf("DirIn(%s) = %v", d, got)
		}
	}
	for d, want := range map[string]bool{"": true, ".": true, "bin": true, "/usr/bin": false, "/bin/": false, in("bin"): true} {
		if got := DirIn(d, []string{"/"}); got != want {
			t.Errorf("DirIn(%q) = %v", d, got)
		}
	}
}
