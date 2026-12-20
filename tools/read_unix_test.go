//go:build unix

package tools

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestReadRefusesFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600); err != nil {
		t.Skip(err)
	}
	if _, _, err := run(t, Read(Options{}), dir, nil, m{"file_path": "fifo"}); err == nil {
		t.Error("read a FIFO")
	}
}
