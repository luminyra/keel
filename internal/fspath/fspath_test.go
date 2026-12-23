package fspath

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestReal(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j := func(p string) string { return filepath.Join(top, p) }
	if err := os.MkdirAll(j("a/deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"dir": "a/deep", "abs": j("a"), "up": "dir/../x", "dangle": "a/none/../new", "loop": "loop", "a/deep/back": "../..",
	} {
		if err := os.Symlink(target, j(link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(j("a/x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		"a/x": "a/x", "dir": "a/deep", "dir/y/z": "a/deep/y/z", "abs/x": "a/x", "abs/deep/back/a": "a",
		"up": "a/x", // not x, as dir leads elsewhere
	} {
		if got := Real(j(p)); got != j(want) {
			t.Errorf("Real(%s) = %s, want %s", p, got, j(want))
		}
	}
	_ = Real(j("loop/x"))
	_ = Real(j("dangle"))
	if Real("/") != "/" || Real("/no/such/file") != "/no/such/file" {
		t.Error("paths without links changed")
	}
}

func TestFold(t *testing.T) {
	for _, v := range []string{"SECRET", "Secret", "\u017fecret", "secret"} {
		if Fold(v) != "secret" {
			t.Errorf("Fold(%q) = %q", v, Fold(v))
		}
	}
	if Fold("\u212aeel") != "keel" || Fold("ÀÉ") != Fold("àé") || Fold("Σ") != Fold("ς") || Fold("a.b") != "a.b" {
		t.Error("Fold misses a case variant")
	}
	if !ASCII("a") || ASCII("é") {
		t.Error("ASCII")
	}
}

func TestIgnoresCase(t *testing.T) {
	dir := t.TempDir()
	if !IgnoresCase(dir, "new") {
		t.Error("an empty directory, which cannot tell, is not strict")
	}
	if err := os.WriteFile(filepath.Join(dir, "name"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(dir, "NAME"))
	want := err == nil
	for _, n := range []string{"name", "other", "123"} {
		if IgnoresCase(dir, n) != want {
			t.Errorf("IgnoresCase(%s) = %v, want %v", n, !want, want)
		}
	}
	if IgnoresCase(filepath.Join(dir, "not", "there"), "x") != want {
		t.Error("a new directory differs from its parent")
	}
	if want {
		return
	}
	// Two files whose names differ only in case.
	if err := os.WriteFile(filepath.Join(dir, "NAME"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if IgnoresCase(dir, "name") || Same(dir, "name", "NAME") {
		t.Error("two files taken for one")
	}
}

func TestFoldForm(t *testing.T) {
	for _, tc := range []struct {
		a, b       string
		form, fold bool // whether they map to one string
	}{
		{"\u00e9", "e\u0301", true, true},
		{"\u00c9", "e\u0301", false, true},
		{"\u1e69", "s\u0307\u0323", true, true}, // marks in another order
		{"\uac01", "\u1100\u1161\u11a8", true, true},
		{"\u212b", "\u00c5", true, true}, // the angstrom sign
		{"stra\u00dfe", "STRASSE", false, true},
		{"con\ufb01g", "config", false, true},
		{"\u017fecret", "Secret", false, true},
		{"\u03a3", "\u03c2", false, true},
		{".ENV", ".env", false, true},
		{"e", "\u00e9", false, false},
		{"\xff\u00e9", "\xffe\u0301", false, false}, // not UTF-8
	} {
		if got := Form(tc.a) == Form(tc.b); got != tc.form {
			t.Errorf("Form(%q) == Form(%q) is %v", tc.a, tc.b, got)
		}
		if got := Fold(tc.a) == Fold(tc.b); got != tc.fold {
			t.Errorf("Fold(%q) == Fold(%q) is %v: %q %q", tc.a, tc.b, got, Fold(tc.a), Fold(tc.b))
		}
	}
	if Form("\u00e9") != "\u00e9" || Form("e\u0301x") != "\u00e9x" {
		t.Error("Form does not compose")
	}
}

func TestCanonicalLink(t *testing.T) {
	dir := tree(t, "a", "sub/b")
	a, link := filepath.Join(dir, "a"), filepath.Join(dir, "link")
	symlink(t, "a", link)
	if Canonical(link) != a || Canonical(filepath.Join(link, "none")) != filepath.Join(a, "none") {
		t.Errorf("Canonical(link) = %s", Canonical(link))
	}
	if !Within(a, []string{dir}) || Within(dir, []string{a}) || Within(a, nil) {
		t.Error("Within")
	}
	// A file keeps its name when it has others, whichever was used last.
	hard := filepath.Join(dir, "sub", "hard")
	if err := os.Link(a, hard); err != nil {
		t.Skip(err)
	}
	for range 2 {
		for p, want := range map[string]string{a: a, hard: hard, link: a} {
			_, _ = os.ReadFile(hard)
			if got := Canonical(p); got != want {
				t.Errorf("Canonical(%s) = %s, want %s", p, got, want)
			}
		}
	}
}

// tree returns the real path of a new directory with files, which contain
// their names.
func tree(t *testing.T, files ...string) string {
	t.Helper()
	dir := Canonical(t.TempDir())
	for _, n := range files {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
}

// Opening a file follows no link, wherever in the path it is and whatever
// other names the file has. The system's word on where a directory is and
// walking there must give the same.
func TestOpenFile(t *testing.T) {
	dir := tree(t, "d/k", "d/sub/k", "secrets/k", "secrets/sub/k")
	for _, n := range []string{"secrets/k", "secrets/sub/k"} {
		if err := os.Link(filepath.Join(dir, n), filepath.Join(dir, "other"+filepath.Base(filepath.Dir(n)))); err != nil {
			t.Skip(err)
		}
	}
	walk := func(p string) (*os.File, error) {
		d, err := walkDir(filepath.Dir(p))
		if err != nil {
			return nil, err
		}
		defer d.Close()
		return d.Open(filepath.Base(p))
	}
	for name, open := range map[string]func(string) (*os.File, error){"system": OpenFile, "walk": walk} {
		read := func(p string) string {
			f, err := open(filepath.Join(dir, p))
			if err != nil {
				return err.Error()
			}
			defer f.Close()
			b, _ := io.ReadAll(f)
			return string(b)
		}
		for _, p := range []string{"d/k", "d/sub/k"} {
			if got := read(p); got != p {
				t.Errorf("%s: %s has %q", name, p, got)
			}
		}
		if err := os.Rename(filepath.Join(dir, "d"), filepath.Join(dir, "d0")); err != nil {
			t.Fatal(err)
		}
		symlink(t, "secrets", filepath.Join(dir, "d"))
		symlink(t, "k", filepath.Join(dir, "d0/link"))
		for _, p := range []string{"d/k", "d/sub/k", "d0/link"} {
			if _, err := open(filepath.Join(dir, p)); !errors.Is(err, ErrMoved) {
				t.Errorf("%s: %s through a link: %v", name, p, err)
			}
		}
		if _, err := open(filepath.Join(dir, "none/k")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := open(filepath.Join(dir, "d0/k/x")); err == nil || errors.Is(err, ErrMoved) {
			t.Errorf("%s: a file as a directory: %v", name, err)
		}
		for _, p := range []string{"d", "d0/link"} {
			if err := os.Remove(filepath.Join(dir, p)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(filepath.Join(dir, "d0"), filepath.Join(dir, "d")); err != nil {
			t.Fatal(err)
		}
	}
	if f, err := OpenFile(filepath.VolumeName(dir) + sep); err != nil {
		t.Errorf("the root: %v", err)
	} else {
		f.Close()
	}
}

func TestMkdirAll(t *testing.T) {
	dir := tree(t, "file", "out/x")
	d, err := MkdirAll(filepath.Join(dir, "a/b/c"), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	f, err := d.Create("new", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := d.Create("new", 0o600); !errors.Is(err, fs.ErrExist) {
		t.Errorf("created twice: %v", err)
	}
	if err := errors.Join(d.Rename("new", "k"), d.Mkdir("s", 0o755)); err != nil {
		t.Fatal(err)
	}
	if es, err := d.ReadDir(); err != nil || len(es) != 2 {
		t.Errorf("%v %v", es, err)
	}
	if err := d.Remove("k"); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "a/b/c/s")); err != nil {
		t.Error(err)
	}
	d.Close()
	if d, err := MkdirAll(filepath.Join(dir, "a/b"), 0o755); err != nil {
		t.Error(err)
	} else {
		d.Close()
	}
	symlink(t, "out", filepath.Join(dir, "link"))
	for _, p := range []string{"link/new/deep", "link/new", "link", "file/new"} {
		if _, err := MkdirAll(filepath.Join(dir, p), 0o755); err == nil {
			t.Errorf("made %s", p)
		}
	}
	if es, _ := os.ReadDir(filepath.Join(dir, "out")); len(es) != 1 {
		t.Errorf("a directory was made through a link: %v", es)
	}
}

func TestList(t *testing.T) {
	dir := tree(t, "sub/a", "sub/b", "out/x")
	symlink(t, "out", filepath.Join(dir, "link"))
	d, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	sub, es, err := d.List("sub")
	if err != nil || len(es) != 2 {
		t.Fatalf("%v %v", es, err)
	}
	f, err := sub.Open("a")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := sub.Close(); err != nil {
		t.Error(err)
	}
	for _, name := range []string{"link", "sub/../none", "none"} {
		if _, _, err := d.List(name); err == nil {
			t.Errorf("listed %s", name)
		}
	}
}
