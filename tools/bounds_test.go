package tools

import (
	"bufio"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/luminyra/keel/internal/lines"
	"github.com/luminyra/keel/tools/search"
)

// oldReadLines reads whole lines. It defines what Read shows.
func oldReadLines(content string) (out []string) {
	r := bufio.NewReader(strings.NewReader(content))
	for {
		line, err := r.ReadString('\n')
		if len(line) == 0 && err != nil {
			return out
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if len(out) == 0 {
			line = strings.TrimPrefix(line, "\uFEFF")
		}
		out = append(out, lines.Cut(line, maxLineBytes))
	}
}

func TestReadLineSame(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	pieces := []string{"a", "\n", "\r\n", "\r", "\uFEFF", "é", "", strings.Repeat("b", 15), strings.Repeat("é", 999), strings.Repeat("c", 1998), strings.Repeat("d", 5000)}
	for range 8000 {
		var b strings.Builder
		for range r.IntN(9) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		want := oldReadLines(b.String())
		// A small buffer puts its edge everywhere.
		in := bufio.NewReaderSize(strings.NewReader(b.String()), 16+r.IntN(8))
		for i := 0; ; i++ {
			line, err := readLine(t.Context(), in, maxLineBytes+len("\uFEFF")+1)
			if err == io.EOF {
				if i != len(want) {
					t.Fatalf("%d lines, want %d in %q", i, len(want), b.String())
				}
				break
			}
			if i == 0 {
				line = strings.TrimPrefix(line, "\uFEFF")
			}
			if err != nil || i >= len(want) || lines.Cut(line, maxLineBytes) != want[i] {
				t.Fatalf("line %d: %q, %v in %q", i, line, err, b.String())
			}
		}
	}
}

// sparse creates a file of text without a line end, followed by a hole.
func sparse(t *testing.T, name string, size int64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(strings.Repeat("x", 9000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, size); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHugeLineMemory(t *testing.T) {
	p := sparse(t, "huge.txt", 256<<20)
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	res, text, err := run(t, Read(Options{}), filepath.Dir(p), nil, m{"file_path": p})
	if err != nil {
		t.Fatal(err)
	}
	_, found, err := run(t, Grep(Options{}), filepath.Dir(p), nil, m{"pattern": "x"})
	if err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&b)
	if n := b.TotalAlloc - a.TotalAlloc; n > 4<<20 {
		t.Errorf("allocated %d MiB", n>>20)
	}
	if d := res.Details.(ReadDetails); d.Total != 1 || d.End != 1 || !strings.Contains(text, "[line truncated]") || !strings.Contains(found, "No matches") {
		t.Errorf("%+v %q", d, found)
	}
}

// A file can grow after its size was checked.
func TestReadUpTo(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(p, []byte("start"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, 64<<20); err != nil {
		t.Fatal(err)
	}
	if b, err := readUpTo(f, info, search.MaxFileBytes); err == nil {
		t.Fatalf("read %d bytes", len(b))
	}
	if at, err := f.Seek(0, io.SeekCurrent); err != nil || at > search.MaxFileBytes+1 {
		t.Fatalf("read on to %d, %v", at, err)
	}
}

func TestHugeIgnoreFile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.txt": "x", "b.txt": "x", "half": "x"})
	// The pattern at the limit must not count as a shorter one.
	head := "a.txt\n"
	content := head + strings.Repeat("#", maxIgnoreBytes-len(head)-5) + "\nhalf-a-name\nb.txt\n"
	write(t, dir, map[string]string{".gitignore": content})
	_, text, err := run(t, Glob(Options{}), dir, nil, m{"pattern": "*"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"a.txt": false, "b.txt": true, "half": true} {
		if strings.Contains(text, name) != want {
			t.Errorf("%s in result: %v\n%s", name, !want, text)
		}
	}
}
