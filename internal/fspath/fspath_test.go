package fspath

import (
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
		if got := Real(j(p), false); got != j(want) {
			t.Errorf("Real(%s) = %s, want %s", p, got, j(want))
		}
	}
	_ = Real(j("loop/x"), false)
	_ = Real(j("dangle"), false)
	if Real("/", false) != "/" || Real("/no/such/file", true) != "/no/such/file" {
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

func TestIsAt(t *testing.T) {
	dir := Canonical(t.TempDir())
	for _, n := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a, link := filepath.Join(dir, "a"), filepath.Join(dir, "link")
	if err := os.Symlink("a", link); err != nil {
		t.Skip(err)
	}
	if Canonical(link) != a || Canonical(filepath.Join(link, "none")) != filepath.Join(a, "none") {
		t.Errorf("Canonical(link) = %s", Canonical(link))
	}
	f, err := Open(link)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !IsAt(f, a) || IsAt(f, link) || IsAt(f, filepath.Join(dir, "b")) || IsAt(f, filepath.Join(dir, "none")) {
		t.Error("IsAt of a file opened through a link")
	}
	// Any of a file's hard links will do.
	if err := os.Link(a, filepath.Join(dir, "hard")); err != nil {
		t.Skip(err)
	}
	if !IsAt(f, filepath.Join(dir, "hard")) || !IsAt(f, a) {
		t.Error("IsAt of a hard link")
	}
	if !Within(a, []string{dir}) || Within(dir, []string{a}) || Within(a, nil) {
		t.Error("Within")
	}
}
