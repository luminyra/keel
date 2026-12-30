package tools

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/fspath"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

func TestCheckpointsRewind(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.txt": "one\n"})
	cp := NewCheckpoints(filepath.Join(t.TempDir(), "cp"))
	o := Options{Dir: dir, Checkpoints: cp}
	m := keeltest.New(
		// First prompt: read and edit a.txt.
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Read", `{"file_path":"a.txt"}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Edit", `{"file_path":"a.txt","old_string":"one","new_string":"two"}`)}},
		keeltest.Reply{Text: "edited"},
		// Second prompt: edit again and create b.txt.
		keeltest.Reply{Calls: []loom.ToolCall{
			keeltest.Call("Edit", `{"file_path":"a.txt","old_string":"two","new_string":"three"}`),
			keeltest.Call("Write", `{"file_path":"b.txt","content":"new"}`),
		}},
		keeltest.Reply{Text: "more"},
	)
	agent := &keel.Agent{Model: m, Tools: Files(o), Store: keel.NewFileStore(t.TempDir()), Dir: dir,
		Policy: keel.Policy{Mode: keel.ModeAcceptEdits}}
	s, err := agent.Open(ctx, "cp")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"first", "second"} {
		r, err := s.Submit(ctx, keel.Input{Text: p})
		if err != nil {
			t.Fatal(err)
		}
		if out, _ := r.Wait(ctx); out.Status != keel.StatusDone {
			t.Fatalf("%s: %+v", p, out)
		}
	}
	if len(Changes(s.Entries())) != 3 || readFile(t, filepath.Join(dir, "a.txt")) != "three\n" {
		t.Fatalf("changes %+v", Changes(s.Entries()))
	}
	if id, text := LastPrompt(s.Entries()); id == "" || text != "second" {
		t.Fatalf("last prompt %q %q", id, text)
	}

	ns, rep, err := cp.Rewind(ctx, s, "cp-rewound", false)
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(dir, "a.txt")) != "two\n" || len(rep.Restored) != 1 || len(rep.Removed) != 1 {
		t.Fatalf("report %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); !os.IsNotExist(err) {
		t.Error("b.txt not removed")
	}
	if _, text := LastPrompt(ns.Entries()); text != "first" || ns.Busy() {
		t.Fatalf("fork ends with prompt %q", text)
	}
	// The original session is untouched.
	if _, text := LastPrompt(s.Entries()); text != "second" {
		t.Fatal("original changed")
	}

	// A file changed by something else is a conflict: nothing happens,
	// unless forced.
	write(t, dir, map[string]string{"a.txt": "edited by hand\n"})
	if _, rep, err := cp.Rewind(ctx, ns, "cp-rewound-2", false); !errors.Is(err, ErrConflict) || len(rep.Conflicts) != 1 ||
		readFile(t, filepath.Join(dir, "a.txt")) != "edited by hand\n" {
		t.Fatalf("conflict %+v %v", rep, err)
	}
	ns2, rep, err := cp.Rewind(ctx, ns, "cp-rewound-3", true)
	if err != nil || len(rep.Restored) != 1 || len(rep.Conflicts) != 1 || readFile(t, filepath.Join(dir, "a.txt")) != "one\n" {
		t.Fatalf("forced %+v %v", rep, err)
	}
	if _, text := LastPrompt(ns2.Entries()); text != "" {
		t.Fatalf("second fork ends with %q", text)
	}
	if _, _, err := cp.Rewind(ctx, ns2, "x", false); err == nil {
		t.Error("rewound a session without prompts")
	}
}

func TestCheckpointStoreErrors(t *testing.T) {
	cp := NewCheckpoints(t.TempDir())
	if _, err := cp.get("short"); err == nil {
		t.Error("bad ID read")
	}
	id, err := cp.put([]byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := cp.put([]byte("x")); again != id {
		t.Error("content stored twice")
	}
	if err := os.WriteFile(cp.path(id), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.get(id); err == nil {
		t.Error("corrupt content read")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "f")
	write(t, dir, map[string]string{"f": "now"})
	// Restoring corrupt content fails and leaves the file.
	nowID := contentID([]byte("now"))
	if _, err := cp.Restore([]FileChange{{Path: target, Before: id, After: nowID}}, false); err == nil || readFile(t, target) != "now" {
		t.Fatalf("restore with corrupt content: %v", err)
	}
	// A file already as it was is left alone.
	if rep, err := cp.Restore([]FileChange{{Path: target, Before: nowID, After: id}}, false); err != nil || len(rep.Restored)+len(rep.Conflicts) != 0 {
		t.Fatalf("no-op restore %+v %v", rep, err)
	}
	// Restoring a deleted file recreates it with its directory.
	gone := filepath.Join(dir, "sub", "g")
	gid, _ := cp.put([]byte("g"))
	if rep, err := cp.Restore([]FileChange{{Path: gone, Before: gid}}, false); err != nil || len(rep.Restored) != 1 || readFile(t, gone) != "g" {
		t.Fatalf("recreate %+v %v", rep, err)
	}
	// Without a store nothing is recorded.
	var none *Checkpoints
	if ch, err := none.record("p", pin{}, nil, []byte("x")); ch != nil || err != nil {
		t.Error("nil store recorded")
	}
}

// Only the tools that change files say what they changed.
func TestChangesOfOtherTools(t *testing.T) {
	details := []byte(`{"changes":[{"path":"/work/a","before":"` + contentID([]byte("x")) + `"}]}`)
	var entries []keel.Entry
	for _, name := range []string{"mcp__docs__search", "Bash", "Task", "Write", "Edit", "apply_patch"} {
		entries = append(entries, keel.Entry{Kind: keel.KindToolResult, Result: &keel.ToolResult{Name: name, Details: details}})
	}
	if got := Changes(entries[:3]); len(got) != 0 {
		t.Errorf("other tools: %+v", got)
	}
	if got := Changes(entries); len(got) != 3 {
		t.Errorf("own tools: %+v", got)
	}
}

// A file is restored where it was changed, not where its path leads now.
func TestRestoreThroughLinks(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	cp := NewCheckpoints(t.TempDir())
	o := Options{Dir: dir, Checkpoints: cp}
	write(t, dir, map[string]string{"d/gone": "old", "d/f": "one", "real/f": "one"})
	if err := os.Symlink("real/f", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	change := func(tool keel.Tool, args string) []FileChange {
		t.Helper()
		c := &keel.Call{ID: args, Name: tool.Spec().Name, Args: []byte(args), Dir: dir}
		res, err := tool.Run(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		details, err := json.Marshal(res.Details)
		if err != nil {
			t.Fatal(err)
		}
		return Changes([]keel.Entry{{Kind: keel.KindToolResult, Result: &keel.ToolResult{Name: c.Name, Details: details}}})
	}
	deleted := change(ApplyPatch(o), `{"input":"*** Begin Patch\n*** Delete File: d/gone\n*** End Patch"}`)
	edited := change(Edit(o), `{"file_path":"d/f","old_string":"one","new_string":"two"}`)
	if err := os.Rename(filepath.Join(dir, "d"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	write(t, outside, map[string]string{"f": "two"})
	for _, force := range []bool{false, true} {
		for _, ch := range [][]FileChange{deleted, edited, {{Path: deleted[0].Path, Before: deleted[0].Before}}} {
			rep, err := cp.Restore(ch, force)
			if err == nil || !strings.Contains(err.Error(), "symbolic link") || len(rep.Restored)+len(rep.Removed) != 0 {
				t.Errorf("restore through a link: %+v %v", rep, err)
			}
		}
	}
	if _, err := os.Lstat(filepath.Join(outside, "gone")); err == nil || readFile(t, filepath.Join(outside, "f")) != "two" {
		t.Error("a file outside was changed")
	}
	// With the directory back in place, both work.
	if err := os.Remove(filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "moved"), filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	if rep, err := cp.Restore(append(deleted, edited...), false); err != nil || len(rep.Restored) != 2 || readFile(t, filepath.Join(dir, "d/gone")) != "old" || readFile(t, filepath.Join(dir, "d/f")) != "one" {
		t.Errorf("restore: %+v %v", rep, err)
	}
	// A file that is a link stays one, and another target is not written.
	linked := change(Edit(o), `{"file_path":"link","old_string":"one","new_string":"two"}`)
	if rep, err := cp.Restore(linked, false); err != nil || len(rep.Restored) != 1 || readFile(t, filepath.Join(dir, "real/f")) != "one" || fspath.Canonical(filepath.Join(dir, "link")) != fspath.Canonical(filepath.Join(dir, "real/f")) {
		t.Errorf("restore a link's file: %+v %v", rep, err)
	}
	again := change(Edit(o), `{"file_path":"link","old_string":"one","new_string":"two"}`)
	again[0].Real = filepath.Join(outside, "f")
	if _, err := cp.Restore(append(linked, again...), true); err == nil {
		t.Error("restored a link that led to two files")
	}
}
