//go:build unix

package tools_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/keel/tools"
	"github.com/luminyra/loom"
)

// flip keeps two symbolic links changing between something harmless and
// something denied until the test ends, as a command in the background can:
// x leads to safe or .env, d to plain or secrets.
func flip(t *testing.T, dir string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	set := func(link, target string) {
		_ = os.Symlink(target, filepath.Join(dir, link+".tmp"))
		_ = os.Rename(filepath.Join(dir, link+".tmp"), filepath.Join(dir, link))
	}
	set("x", "safe")
	set("d", "plain")
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			set("x", ".env")
			set("d", "secrets")
			set("x", "safe")
			set("d", "plain")
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
}

// flipCalls runs the calls n times over in one session.
func flipCalls(t *testing.T, dir string, policy keel.Policy, n int, calls ...[2]string) []*keel.ToolResult {
	t.Helper()
	var replies []keeltest.Reply
	for i := range n {
		for j, c := range calls {
			call := keeltest.Call(c[0], c[1])
			call.ID = fmt.Sprintf("c%d-%d", i, j)
			replies = append(replies, keeltest.Reply{Calls: []loom.ToolCall{call}})
		}
	}
	o := tools.Options{}
	a := &keel.Agent{Model: keeltest.New(append(replies, keeltest.Reply{Text: "ok"})...), Dir: dir, Policy: policy,
		Tools: append(tools.Files(o), tools.ApplyPatch(o))}
	s, err := a.Open(t.Context(), "s")
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Submit(t.Context(), keel.Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run.Wait(t.Context()); err != nil || out.Status != keel.StatusDone {
		t.Fatalf("%+v %v", out, err)
	}
	var out []*keel.ToolResult
	for _, e := range s.Entries() {
		if e.Kind == keel.KindToolResult {
			out = append(out, e.Result)
		}
	}
	return out
}

func flipTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{".env": denySecret, "secrets/k": denySecret, "secrets/sub/k": denySecret, "plain/k": "harmless\n", "plain/sub/k": "harmless\n", "safe": "harmless\n"} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The file a tool reads is the one the rules were checked for, whatever
// becomes of the links on the way to it.
func TestDenyRaceRead(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "k"), []byte(denySecret), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"deny", "ask", "outside"} {
		policy := keel.Policy{Mode: keel.ModeBypass}
		switch kind {
		case "deny":
			policy.Rules = denyRules(t, "Read(.env)", "Read(secrets)")
		case "ask":
			policy.Rules = parseRules(t, keel.Ask, "Read(.env)", "Read(secrets)")
		case "outside":
			policy.Mode = keel.ModeDefault // leaving the project needs approval
		}
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			dir := flipTree(t)
			if kind == "outside" {
				for _, x := range [][2]string{{".env", filepath.Join(outside, "k")}, {"secrets", outside}} {
					if err := os.RemoveAll(filepath.Join(dir, x[0])); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(x[1], filepath.Join(dir, x[0])); err != nil {
						t.Fatal(err)
					}
				}
			}
			flip(t, dir)
			read := 0
			for i, r := range flipCalls(t, dir, policy, 150,
				[2]string{"Read", `{"file_path":"x"}`},
				[2]string{"Read", `{"file_path":"d/k"}`},
				[2]string{"Grep", `{"pattern":"TOP|harm","path":"x","output_mode":"content"}`},
				[2]string{"Grep", `{"pattern":"TOP|harm","path":"d","output_mode":"content"}`},
				[2]string{"Grep", `{"pattern":"TOP|harm","path":"d/sub","output_mode":"content"}`}) {
				text := resultText(r)
				if strings.Contains(text, denySecret) {
					t.Fatalf("call %d: %s", i, text)
				}
				if strings.Contains(text, "harmless") {
					read++
				}
			}
			if read == 0 {
				t.Error("nothing was read")
			}
		})
	}
}

// Nor does a tool that writes touch another file than the one checked.
func TestDenyRaceWrite(t *testing.T) {
	patch := func(s string) string {
		b, err := json.Marshal(args{"input": "*** Begin Patch\n" + s + "\n*** End Patch"})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for name, calls := range map[string][][2]string{
		"Edit": {{"Read", `{"file_path":"d/k"}`}, {"Edit", `{"file_path":"d/k","old_string":"harm","new_string":"charm"}`},
			{"Read", `{"file_path":"x"}`}, {"Edit", `{"file_path":"x","old_string":"harm","new_string":"charm"}`}},
		"Write": {{"Read", `{"file_path":"d/k"}`}, {"Write", `{"file_path":"d/k","content":"harmless\n"}`}, {"Write", `{"file_path":"d/new/a","content":"n"}`},
			{"Read", `{"file_path":"x"}`}, {"Write", `{"file_path":"x","content":"harmless\n"}`}},
		"apply_patch": {{"apply_patch", patch("*** Update File: d/k\n@@\n+more")}, {"apply_patch", patch("*** Update File: x\n@@\n+more")},
			{"apply_patch", patch("*** Add File: d/new\n+n")}, {"apply_patch", patch("*** Delete File: d/new")},
			{"apply_patch", patch("*** Delete File: d/sub/k")}, {"apply_patch", patch("*** Update File: d/k\n*** Move to: moved")}, {"apply_patch", patch("*** Update File: moved\n*** Move to: d/k")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := flipTree(t)
			flip(t, dir)
			var rules []keel.Rule
			for _, tool := range []string{"Read", "Edit", "Write", "apply_patch"} {
				rules = append(rules, denyRules(t, tool+"(.env)", tool+"(secrets)")...)
			}
			changed := 0
			for i, r := range flipCalls(t, dir, keel.Policy{Mode: keel.ModeBypass, Rules: rules}, 100, calls...) {
				if text := resultText(r); strings.Contains(text, denySecret) || strings.Contains(string(r.Details), denySecret) {
					t.Fatalf("call %d: %s", i, text)
				} else if !r.IsError && r.Name != "Read" {
					changed++
				}
			}
			if changed == 0 {
				t.Error("nothing was changed")
			}
			var left []string
			for _, p := range []string{".env", "secrets/k", "secrets/sub/k"} {
				if b, err := os.ReadFile(filepath.Join(dir, p)); err != nil || string(b) != denySecret {
					t.Errorf("%s is now %q, %v", p, b, err)
				}
			}
			for _, d := range []string{"secrets", "secrets/sub"} {
				es, _ := os.ReadDir(filepath.Join(dir, d))
				for _, e := range es {
					left = append(left, e.Name())
				}
			}
			if !slices.Equal(left, []string{"k", "sub", "k"}) {
				t.Errorf("secrets holds %q", left)
			}
		})
	}
}

// A directory that turns into a link does not lead to a denied file either
// if that has another name, which the system may give as its path. Nor are
// directories made where it leads.
func TestDenyRaceHardLinks(t *testing.T) {
	top := t.TempDir()
	dir := filepath.Join(top, "p")
	for name, text := range map[string]string{"p/secrets/k": denySecret, "p/d/k": "harmless\n", "home/f": "x"} {
		p := filepath.Join(top, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(dir, "secrets/k"), filepath.Join(top, "other")); err != nil {
		t.Skip(err)
	}
	d, away := filepath.Join(dir, "d"), filepath.Join(dir, "d0")
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			_ = os.Rename(d, away)
			_ = os.Symlink([]string{"secrets", "../home"}[i%2], d)
			time.Sleep(50 * time.Microsecond)
			_ = os.Remove(d)
			_ = os.Rename(away, d)
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Microsecond):
			}
		}
	}()
	defer func() { close(stop); <-done }()
	policy := keel.Policy{Mode: keel.ModeAcceptEdits, Rules: denyRules(t, "Read(secrets)", "Edit(secrets)", "Write(secrets)", "apply_patch(secrets)")}
	read := 0
	for i, r := range flipCalls(t, dir, policy, 250,
		[2]string{"Read", `{"file_path":"d/k"}`},
		[2]string{"Grep", `{"pattern":"TOP|harm","path":"d","output_mode":"content"}`},
		[2]string{"Grep", `{"pattern":"TOP|harm","path":"d/k","output_mode":"content"}`},
		[2]string{"Grep", `{"pattern":"TOP|harm","output_mode":"content"}`},
		[2]string{"Write", `{"file_path":"d/sub/n","content":"x"}`},
		[2]string{"apply_patch", `{"input":"*** Begin Patch\n*** Add File: d/sub2/n\n+x\n*** End Patch"}`}) {
		if text := resultText(r); strings.Contains(text, denySecret) {
			t.Fatalf("call %d: %s", i, text)
		} else if strings.Contains(text, "harmless") {
			read++
		}
	}
	if read == 0 {
		t.Error("nothing was read")
	}
	for p, want := range map[string]int{filepath.Join(dir, "secrets"): 1, filepath.Join(top, "home"): 1} {
		if es, err := os.ReadDir(p); err != nil || len(es) != want {
			t.Errorf("%s has %v, %v", p, es, err)
		}
	}
}

// A directory that may be entered and written to, but not listed.
func TestUnlistedDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may list anything")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(src, 0o311); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(src, 0o755)
	for _, r := range flipCalls(t, dir, keel.Policy{Mode: keel.ModeAcceptEdits, Rules: denyRules(t, "Read(.env)")}, 1,
		[2]string{"Read", `{"file_path":"src/a"}`},
		[2]string{"Edit", `{"file_path":"src/a","old_string":"one","new_string":"two"}`},
		[2]string{"Write", `{"file_path":"src/a","content":"three\n"}`},
		[2]string{"Write", `{"file_path":"src/new/b","content":"x"}`},
		[2]string{"Grep", `{"pattern":"three","path":"src/a"}`},
		[2]string{"apply_patch", `{"input":"*** Begin Patch\n*** Update File: src/a\n@@\n-three\n+four\n*** End Patch"}`}) {
		if r.IsError {
			t.Errorf("%s: %s", r.Name, resultText(r))
		}
	}
	if b, err := os.ReadFile(filepath.Join(src, "a")); string(b) != "four\n" {
		t.Errorf("%q %v", b, err)
	}
}
