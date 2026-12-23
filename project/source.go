package project

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/luminyra/keel/internal/fspath"
)

// source reads the files that go into a prompt: only those of the project
// and those the user allows, by where their paths really lead, so that a
// repository cannot put other files there.
type source struct {
	// root holds the project root. allowed are the paths outside it that
	// the project may load files from.
	root, allowed []string
	skip          func(path string) bool
	refused       func(path, importedBy string)
	told          map[string]bool
}

func newSource(root string, allow []string, skip func(string) bool, refused func(path, importedBy string)) (*source, error) {
	s := &source{root: []string{root}, skip: skip, refused: refused, told: map[string]bool{}}
	for _, p := range allow {
		abs, err := expandHome(p)
		if err != nil {
			return nil, err
		}
		s.allowed = append(s.allowed, abs)
	}
	return s, nil
}

// ours reports whether path is in the project, and so not the user's own.
func (s *source) ours(path string) bool { return fspath.Within(path, s.root) }

// read returns the content of the file at the absolute path, and where it
// really is. free reports that the user's own files led to it, so that it
// may be anywhere; by is the file that names it. ok is false when the file
// is left out, or is no regular file.
func (s *source) read(path, by string, free bool) (data []byte, real string, ok bool, err error) {
	real = fspath.Canonical(path)
	// This follows no link, so it is the file that is checked.
	f, err := fspath.OpenFile(real)
	if err != nil {
		return nil, real, false, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, real, false, nil
	}
	if s.skip != nil && (s.skip(path) || real != path && s.skip(real)) {
		return nil, real, false, nil
	}
	if !(free && !s.ours(path)) && !s.ours(real) && !fspath.Within(real, s.allowed) {
		if s.refused != nil && !s.told[real] {
			s.refused(path, by)
		}
		s.told[real] = true
		return nil, real, false, nil
	}
	data, err = io.ReadAll(f)
	return data, real, err == nil, err
}

// readSmall returns the content of a small regular file that git keeps.
func readSmall(path string) ([]byte, error) {
	f, err := fspath.Open(path)
	if err != nil {
		return nil, err
	}
	return readRegular(f)
}

// readRegular is readSmall for an open file, which it closes.
func readRegular(f *os.File) ([]byte, error) {
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: filepath.Base(f.Name()), Err: os.ErrInvalid}
	}
	return io.ReadAll(io.LimitReader(f, 4096))
}
