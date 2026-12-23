package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/keel/internal/fspath"
	"time"

	"github.com/luminyra/keel"
)

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	st := &keel.State{}
	tool := Write(Options{})
	res, text, err := run(t, tool, dir, st, m{"file_path": "new/dir/a.txt", "content": "hello"})
	if err != nil || !strings.Contains(text, "Created") || !res.Details.(WriteDetails).Created {
		t.Fatalf("create: %v %q", err, text)
	}
	p := filepath.Join(dir, "new/dir/a.txt")
	if read(t, p) != "hello" {
		t.Fatal("content")
	}
	// Written files count as read.
	if _, text, err = run(t, tool, dir, st, m{"file_path": p, "content": "again"}); err != nil || !strings.Contains(text, "Updated") {
		t.Fatalf("overwrite own: %v", err)
	}

	write(t, dir, map[string]string{"b.sh": "old"})
	b := filepath.Join(dir, "b.sh")
	if err := os.Chmod(b, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run(t, tool, dir, st, m{"file_path": "b.sh", "content": "x"}); err == nil || !strings.Contains(err.Error(), "has not been read") {
		t.Fatalf("unread: %v", err)
	}
	if _, _, err := run(t, Read(Options{}), dir, st, m{"file_path": "b.sh"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run(t, tool, dir, st, m{"file_path": "b.sh", "content": "new"}); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(b); info.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v", info.Mode())
	}

	// A change on disk after the read is refused.
	if err := os.WriteFile(b, []byte("changed by someone"), 0o755); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	_ = os.Chtimes(b, future, future)
	if _, _, err := run(t, tool, dir, st, m{"file_path": "b.sh", "content": "z"}); err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Fatalf("stale: %v", err)
	}

	if _, _, err := run(t, tool, dir, st, m{"file_path": ".", "content": "z"}); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("dir: %v", err)
	}
	if _, _, err := run(t, tool, dir, st, m{"content": "z"}); err == nil {
		t.Fatal("no path")
	}
	// Without session state, writes are not gated.
	call := newCall(t, dir, nil, m{"file_path": "b.sh", "content": "free"})
	call.State = nil
	if _, err := tool.Run(t.Context(), call); err != nil {
		t.Fatal(err)
	}
}

func TestWriteErrors(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"file": "x"})
	// A parent that is a file cannot hold a directory.
	if _, _, err := run(t, Write(Options{}), dir, nil, m{"file_path": "file/sub/a", "content": "x"}); err == nil {
		t.Fatal("mkdir under file")
	}
	real := fspath.Canonical(dir)
	if _, err := writeAtomic(filepath.Join(real, "file", "a"), nil, 0o644); err == nil {
		t.Fatal("temp beneath a file")
	}
	if _, err := writeAtomic(filepath.Join(real, "missing", "a"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ro := filepath.Join(dir, "ro")
	if err := os.Mkdir(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ro, 0o700) })
	if os.Getuid() != 0 {
		if _, _, err := run(t, Write(Options{}), ro, nil, m{"file_path": "a", "content": "x"}); err == nil {
			t.Fatal("write in read-only dir")
		}
	}
	// Stat errors other than not-exist surface.
	if _, _, err := run(t, Write(Options{}), dir, nil, m{"file_path": "file/x", "content": "x"}); err == nil {
		t.Fatal("stat through file")
	}
}
