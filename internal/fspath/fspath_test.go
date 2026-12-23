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
