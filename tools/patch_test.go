package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/keel"
)

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestApplyPatch(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"main.go":  "package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n\nfunc other() {\n\tprintln(\"hi\")\n}\n",
		"old.txt":  "bye\n",
		"crlf.txt": "a\r\nb\r\nc\r\n",
		"move.txt": "one\ntwo\n",
	})
	cp := NewCheckpoints(filepath.Join(t.TempDir(), "cp"))
	tool := ApplyPatch(Options{Checkpoints: cp})
	patch := `*** Begin Patch
*** Add File: sub/new.txt
+hello
+world
*** Delete File: old.txt
*** Update File: main.go
@@ func other() {
-	println("hi")
+	println("other")
*** Update File: crlf.txt
 a
-b
+B
*** Update File: move.txt
*** Move to: moved.txt
 one
-two
+2
*** End of File
*** End Patch`
	res, text, err := run(t, tool, dir, nil, map[string]string{"input": patch})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"A " + filepath.Join(dir, "sub/new.txt"), "D " + filepath.Join(dir, "old.txt"), "M " + filepath.Join(dir, "main.go"), "D " + filepath.Join(dir, "move.txt"), "A " + filepath.Join(dir, "moved.txt")} {
		if !strings.Contains(text, want) {
			t.Errorf("result lacks %q:\n%s", want, text)
		}
	}
	if got := readFile(t, filepath.Join(dir, "main.go")); !strings.Contains(got, "func main() {\n\tprintln(\"hi\")") || !strings.Contains(got, "println(\"other\")") {
		t.Errorf("main.go:\n%s", got)
	}
	if got := readFile(t, filepath.Join(dir, "crlf.txt")); got != "a\r\nB\r\nc\r\n" {
		t.Errorf("crlf.txt = %q", got)
	}
	if got := readFile(t, filepath.Join(dir, "moved.txt")); got != "one\n2\n" {
		t.Errorf("moved.txt = %q", got)
	}
	if readFile(t, filepath.Join(dir, "sub/new.txt")) != "hello\nworld\n" {
		t.Error("new.txt")
	}
	if _, err := os.Stat(filepath.Join(dir, "old.txt")); !os.IsNotExist(err) {
		t.Error("old.txt not deleted")
	}
	d := res.Details.(PatchDetails)
	if len(d.Files) != 5 || d.Files[4].MovedTo != filepath.Join(dir, "moved.txt") || len(d.Changes) != 6 {
		t.Fatalf("details %+v", d)
	}

	// Undo everything.
	rep, err := cp.Restore(d.Changes, false)
	if err != nil || len(rep.Conflicts) != 0 {
		t.Fatalf("restore %+v %v", rep, err)
	}
	if readFile(t, filepath.Join(dir, "old.txt")) != "bye\n" || readFile(t, filepath.Join(dir, "move.txt")) != "one\ntwo\n" ||
		readFile(t, filepath.Join(dir, "crlf.txt")) != "a\r\nb\r\nc\r\n" {
		t.Error("files not restored")
	}
	for _, gone := range []string{"sub/new.txt", "moved.txt"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s not removed", gone)
		}
	}
}

func TestApplyPatchFuzzyAndErrors(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.txt": "x  \n“quoted”\nz\n", "b.txt": "b\n"})
	tool := ApplyPatch(Options{})
	// Trailing spaces and typographic quotes are tolerated; the first hunk
	// needs no @@ line.
	if _, _, err := run(t, tool, dir, nil, map[string]string{"input": "*** Begin Patch\n*** Update File: a.txt\n x\n-\"quoted\"\n+plain\n z\n*** End Patch"}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, "a.txt")); got != "x  \nplain\nz\n" {
		t.Errorf("a.txt = %q", got)
	}
	for name, patch := range map[string]string{
		"no begin":       "*** Update File: a.txt\n-x\n",
		"empty":          "*** Begin Patch\n*** End Patch",
		"bad section":    "*** Begin Patch\nhello\n*** End Patch",
		"bad hunk line":  "*** Begin Patch\n*** Update File: a.txt\n@@\n?x\n*** End Patch",
		"no hunk":        "*** Begin Patch\n*** Update File: a.txt\n*** End Patch",
		"eof outside":    "*** Begin Patch\n*** Update File: a.txt\n*** End of File\n*** End Patch",
		"missing lines":  "*** Begin Patch\n*** Update File: a.txt\n@@\n-nope\n+x\n*** End Patch",
		"missing anchor": "*** Begin Patch\n*** Update File: a.txt\n@@ nowhere\n-z\n*** End Patch",
		"add existing":   "*** Begin Patch\n*** Add File: b.txt\n+x\n*** End Patch",
		"delete missing": "*** Begin Patch\n*** Delete File: c.txt\n*** End Patch",
		"update missing": "*** Begin Patch\n*** Update File: c.txt\n@@\n-x\n*** End Patch",
		"move onto file": "*** Begin Patch\n*** Update File: a.txt\n*** Move to: b.txt\n*** End Patch",
	} {
		// A failing patch changes nothing, even after a good section.
		input := patch
		if name != "empty" {
			input = strings.Replace(patch, "*** Begin Patch\n", "*** Begin Patch\n*** Add File: first.txt\n+x\n", 1)
		}
		if _, _, err := run(t, tool, dir, nil, map[string]string{"input": input}); err == nil {
			t.Errorf("%s: applied", name)
		}
		if _, err := os.Stat(filepath.Join(dir, "first.txt")); !os.IsNotExist(err) {
			t.Fatalf("%s: wrote first.txt", name)
		}
	}
	if readFile(t, filepath.Join(dir, "b.txt")) != "b\n" {
		t.Error("b.txt changed")
	}
	// A missing *** End Patch is tolerated.
	if _, _, err := run(t, tool, dir, nil, map[string]string{"input": "*** Begin Patch\n*** Add File: c.txt\n+c"}); err != nil {
		t.Fatal(err)
	}
}

func TestApplyPatchScope(t *testing.T) {
	dir := t.TempDir()
	tool := ApplyPatch(Options{})
	sc, err := tool.(keel.Scoper).Scope(newCall(t, dir, nil, map[string]string{"input": "*** Begin Patch\n*** Update File: a.txt\n*** Move to: /elsewhere/b.txt\n*** End Patch"}))
	if err != nil || len(sc.Paths) != 2 || sc.Paths[1] != "/elsewhere/b.txt" || !tool.Spec().Edits {
		t.Fatalf("scope %+v %v", sc, err)
	}
	if _, err := tool.(keel.Scoper).Scope(newCall(t, dir, nil, map[string]string{"input": "nope"})); err == nil {
		t.Error("bad patch scoped")
	}
}

func TestApplyPatchArgumentForms(t *testing.T) {
	dir := t.TempDir()
	tool := ApplyPatch(Options{})
	body := "*** Begin Patch\n*** Add File: %s\n+x\n*** End Patch"
	for name, args := range map[string]map[string]any{
		"command string": {"command": "apply_patch <<'EOF'\n" + strings.ReplaceAll(body, "%s", "a.txt") + "\nEOF\n"},
		"command list":   {"command": []string{"apply_patch", strings.ReplaceAll(body, "%s", "b.txt")}},
		"patch":          {"patch": strings.ReplaceAll(body, "%s", "c.txt")},
	} {
		if _, _, err := run(t, tool, dir, nil, args); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, f := range []string{"a.txt", "b.txt", "c.txt"} {
		if readFile(t, filepath.Join(dir, f)) != "x\n" {
			t.Errorf("%s not added", f)
		}
	}
	if _, _, err := run(t, tool, dir, nil, map[string]any{"command": 3}); err == nil {
		t.Error("no patch accepted")
	}
}

func TestApplyPatchRollsBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to read-only directories")
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.txt": "one\n", "gone.txt": "keep\n", "ro/x": ""})
	ro := filepath.Join(dir, "ro")
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ro, 0o755) })
	patch := "*** Begin Patch\n*** Update File: a.txt\n@@\n-one\n+two\n*** Delete File: gone.txt\n*** Add File: new.txt\n+n\n*** Add File: ro/b.txt\n+b\n*** End Patch"
	if _, _, err := run(t, ApplyPatch(Options{}), dir, nil, m{"input": patch}); err == nil {
		t.Fatal("a patch writing to a read-only directory succeeded")
	}
	if got := readFile(t, filepath.Join(dir, "a.txt")); got != "one\n" {
		t.Errorf("a.txt = %q after a failed patch", got)
	}
	if got := readFile(t, filepath.Join(dir, "gone.txt")); got != "keep\n" {
		t.Errorf("gone.txt = %q after a failed patch", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); err == nil {
		t.Error("new.txt was left behind")
	}
}
