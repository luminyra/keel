package tools_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/keel/project"
	"github.com/luminyra/keel/sandbox"
	"github.com/luminyra/keel/tools"
	"github.com/luminyra/loom"
)

const denySecret = "TOPSECRET"

// denyTree returns a project with secrets, reached by name, by links and
// from outside, and its directory.
func denyTree(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "proj")
	for name, text := range map[string]string{
		".env": denySecret, "sub/.env": denySecret, "secrets/key.txt": denySecret, "secrets/deep/key.txt": denySecret,
		"ok.txt": denySecret + " fine", "sub/ok.txt": denySecret + " fine", "../beside/key.txt": denySecret,
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"env-link": ".env", "dir-link": "secrets", "ok-link": "ok.txt", "sub/up": "../secrets/deep", "sub/odd": "up/../key.txt",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func denyRules(t testing.TB, rules ...string) []keel.Rule {
	t.Helper()
	return parseRules(t, keel.Deny, rules...)
}

func parseRules(t testing.TB, effect keel.Effect, rules ...string) []keel.Rule {
	t.Helper()
	var out []keel.Rule
	for _, s := range rules {
		r, err := keel.ParseRule(effect, s)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// toolCall runs one call through a session with deny rules, in the mode
// that lets everything run that no deny rule forbids.
func toolCall(t testing.TB, dir string, rules []keel.Rule, name string, args any) *keel.ToolResult {
	t.Helper()
	return askedCall(t, dir, rules, nil, name, args)
}

// askedCall is toolCall with someone to ask.
func askedCall(t testing.TB, dir string, rules []keel.Rule, approver keel.Approver, name string, args any) *keel.ToolResult {
	t.Helper()
	return policyCall(t, dir, keel.Policy{Mode: keel.ModeBypass, Rules: rules, Approver: approver}, name, args)
}

func policyCall(t testing.TB, dir string, policy keel.Policy, name string, args any) *keel.ToolResult {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	o := tools.Options{}
	m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call(name, string(b))}}, keeltest.Reply{Text: "ok"})
	a := &keel.Agent{Model: m, Tools: append(tools.Files(o), tools.ApplyPatch(o)), Dir: dir, Policy: policy}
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
	for _, e := range s.Entries() {
		if e.Kind == keel.KindToolResult {
			return e.Result
		}
	}
	t.Fatal("no tool result")
	return nil
}

func resultText(r *keel.ToolResult) string {
	var b strings.Builder
	for _, p := range r.Content {
		b.WriteString(p.Text)
	}
	return b.String()
}

type args = map[string]any

// A search leaves out the files that Read rules deny and returns the rest.
func TestDenySearch(t *testing.T) {
	dir := denyTree(t)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	via := filepath.Join(t.TempDir(), "via")
	if err := os.Symlink(dir, via); err != nil {
		t.Fatal(err)
	}
	for name, rules := range map[string][]string{
		"relative": {"Read(.env)", "Read(secrets/**)"},
		"dot":      {"Read(.env)", "Read(./secrets/)"},
		"names":    {"Read(.env)", "Read(secrets)"},
		"dirs":     {"Read(.env)", "Read(./secrets)"},
		"stars":    {"Read(.env)", "Read(se*s)"},
		"dotdot":   {"Read(sub/../.env)", "Read(sub/.env)", "Read(../proj/secrets/**)"},
		"absolute": {"Read(/" + dir + "/**/.env)", "Read(/" + dir + "/secrets/**)"},
		"real":     {"Read(/" + real + "/**/.env)", "Read(/" + real + "/secrets/**)"},
		"abs dir":  {"Read(.env)", "Read(/" + real + "/secrets)"},
		"linked":   {"Read(/" + via + "/**/.env)", "Read(/" + via + "/secrets/**)"},
	} {
		for _, root := range []string{"", ".", "./sub/..", dir, real, via} {
			for _, wd := range []string{dir, via} {
				id := fmt.Sprintf("%s from %q in %s", name, root, filepath.Base(wd))
				for _, mode := range []string{"files_with_matches", "content", "count"} {
					r := toolCall(t, wd, denyRules(t, rules...), "Grep", args{"pattern": denySecret, "path": root, "output_mode": mode})
					checkSearch(t, "Grep "+mode+" "+id, r, 2)
				}
				r := toolCall(t, wd, denyRules(t, rules...), "Glob", args{"pattern": "**", "path": root})
				checkSearch(t, "Glob "+id, r, 3) // ok-link too
			}
		}
	}
}

func checkSearch(t *testing.T, id string, r *keel.ToolResult, ok int) {
	t.Helper()
	text := resultText(r)
	if r.IsError {
		t.Errorf("%s: failed: %s", id, text)
		return
	}
	for _, leak := range []string{".env", "secrets", "key.txt", "env-link", "dir-link", "sub/up", "sub/odd"} {
		if strings.Contains(text, leak) || strings.Contains(string(r.Details), leak) {
			t.Errorf("%s: shows %s:\n%s", id, leak, text)
		}
	}
	if n := strings.Count(text, "ok"); n != ok {
		t.Errorf("%s: %d results, want %d:\n%s", id, n, ok, text)
	}
}

// Only what the rule covers is left out.
func TestDenySearchExact(t *testing.T) {
	dir := denyTree(t)
	r := toolCall(t, dir, denyRules(t, "Read(secrets/*.txt)", "Read(sub/secrets)", "Read(ok)", "Glob(ok.txt)"), "Grep", args{"pattern": denySecret})
	if text := resultText(r); strings.Contains(text, "secrets/key.txt") || !strings.Contains(text, "secrets/deep/key.txt") || !strings.Contains(text, "ok.txt") {
		t.Errorf("Grep:\n%s", text)
	}
	// All that is in the directory is covered, but not the directory.
	r = toolCall(t, dir, denyRules(t, "Read(secrets/*)"), "Glob", args{"pattern": "**"})
	if text := resultText(r); strings.Contains(text, "secrets/") || !strings.Contains(text, "dir-link") {
		t.Errorf("Glob:\n%s", text)
	}
	r = toolCall(t, dir, denyRules(t, "Glob(ok.txt)"), "Glob", args{"pattern": "**/*.txt"})
	if text := resultText(r); strings.Contains(text, "ok.txt") || !strings.Contains(text, "key.txt") {
		t.Errorf("a rule for Glob itself:\n%s", text)
	}
}

// A call that names a denied file or directory is denied.
func TestDenyNamed(t *testing.T) {
	dir := denyTree(t)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	rules := denyRules(t, "Read(.env)", "Read(secrets/**)", "Read(../beside/**)")
	for _, p := range []string{
		".env", "./.env", "sub/../.env", "sub/.env", dir + "/.env", real + "/.env", "env-link", "secrets/key.txt", "dir-link/key.txt",
		"sub/up/key.txt", "sub/odd", "../beside/key.txt", dir + "/../beside/key.txt",
	} {
		for tool, a := range map[string]args{
			"Read": {"file_path": p},
			"Grep": {"path": p, "pattern": denySecret, "output_mode": "content"},
		} {
			r := toolCall(t, dir, rules, tool, a)
			if text := resultText(r); !r.IsError || !strings.Contains(text, "denied by rule Read(") || strings.Contains(text, denySecret) {
				t.Errorf("%s %s: %s", tool, p, text)
			}
		}
	}
	for _, p := range []string{"secrets", "./secrets/", "dir-link", "sub/up", dir + "/secrets", "secrets/deep"} {
		for _, tool := range []string{"Grep", "Glob"} {
			r := toolCall(t, dir, rules, tool, args{"path": p, "pattern": "T*"})
			if text := resultText(r); !r.IsError || !strings.Contains(text, "denied by rule Read(") {
				t.Errorf("%s %s: %s", tool, p, text)
			}
		}
	}
	r := toolCall(t, dir, rules, "Glob", args{"pattern": dir + "/secrets/*"})
	if !r.IsError {
		t.Errorf("Glob with an absolute pattern: %s", resultText(r))
	}
}

// A search of a directory above files that an ask rule covers leaves them
// out without asking, and says so. Nothing is said about denied files.
func TestAskSearch(t *testing.T) {
	dir := denyTree(t)
	never := keel.ApproverFunc(func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
		t.Error("asked")
		return keel.Decision{}, nil
	})
	ask := parseRules(t, keel.Ask, "Read(.env)", "Read(secrets/**)")
	for _, approver := range []keel.Approver{nil, never} {
		for _, mode := range []string{"files_with_matches", "content", "count"} {
			r := askedCall(t, dir, ask, approver, "Grep", args{"pattern": denySecret, "output_mode": mode})
			checkAsked(t, "Grep "+mode, r, 2, "Read(.env)", "Read(secrets/**)")
		}
		r := askedCall(t, dir, ask, approver, "Glob", args{"pattern": "**"})
		checkAsked(t, "Glob", r, 3, "Read(.env)", "Read(secrets/**)") // with links
		r = askedCall(t, dir, ask, approver, "Grep", args{"pattern": denySecret, "path": "sub"})
		checkAsked(t, "Grep sub", r, 1, "Read(.env)")
	}
	// The note does not depend on what the search looks for: it would tell,
	// letter by letter, what the files are called.
	for tool, param := range map[string]string{"Grep": "glob", "Glob": "pattern"} {
		var texts []string
		for _, p := range []string{".env", "**/.e*", "**/.x*", "secrets/key.tx?", "**/*.go"} {
			a := args{"pattern": "nothing"}
			a[param] = p
			approver := never
			if tool == "Glob" && p == ".env" {
				continue // names the file
			}
			texts = append(texts, resultText(askedCall(t, dir, ask, approver, tool, a)))
		}
		if tool == "Grep" {
			texts = append(texts, resultText(askedCall(t, dir, ask, never, tool, args{"pattern": "nothing", "type": "go"})))
		}
		for _, text := range texts {
			if text != texts[0] || !strings.HasPrefix(text, "No ") || !strings.Contains(text, "Read(.env)") {
				t.Errorf("%s: %q, but also %q", tool, texts[0], text)
			}
		}
	}
	if r := askedCall(t, dir, ask, never, "Grep", args{"pattern": "nothing", "path": "ok.txt"}); strings.Contains(resultText(r), "Read(") {
		t.Errorf("a search of one file: %s", resultText(r))
	}
	// A file under both kinds of rule is denied, in either order and also
	// when the deny rule covers only where a link leads.
	for _, rules := range [][]keel.Rule{
		append(parseRules(t, keel.Ask, "Read(.env)", "Read(env-link)", "Read(**/key.txt)", "Read(sub/**)"), denyRules(t, "Read(.env)", "Read(secrets/**)", "Read(sub/**)")...),
		append(denyRules(t, "Read(.env)", "Read(secrets/**)", "Read(sub/**)"), parseRules(t, keel.Ask, "Read(.env)", "Read(env-link)", "Read(**/key.txt)", "Read(sub/**)")...),
	} {
		for _, tool := range []string{"Grep", "Glob"} {
			pattern := map[string]string{"Grep": denySecret, "Glob": "**"}[tool]
			r := askedCall(t, dir, rules, never, tool, args{"pattern": pattern})
			if text := resultText(r); r.IsError || strings.Contains(text, "Read(") || strings.Contains(text, ".env") || !strings.Contains(text, "ok.txt") {
				t.Errorf("%s with both kinds of rule: %s", tool, text)
			}
		}
		if r := askedCall(t, dir, rules, never, "Grep", args{"pattern": ".", "path": ".env"}); !strings.Contains(resultText(r), "denied by rule") {
			t.Errorf("Grep .env: %s", resultText(r))
		}
	}
}

// Rules hold for all the paths a search and Read have in common: as given,
// beneath the working directory as named, and where links lead.
func TestDenySearchLinkedDir(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"real/secrets/k", "real/sub/secrets/k"} {
		p = filepath.Join(top, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(denySecret), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("real", filepath.Join(top, "via")); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{"Read(//**/via/secrets)", "Read(//**/via/**/secrets/**)", "Read(/" + top + "/v*/secrets)", "Read(/" + filepath.Dir(top) + "/*/via/secrets/**)", "Read(//**/real/secrets)"} {
		for _, effect := range []keel.Effect{keel.Deny, keel.Ask} {
			rules := parseRules(t, effect, rule)
			for _, wd := range []string{"via", "real", "via/sub"} {
				wd := filepath.Join(top, wd)
				for _, root := range []string{"", filepath.Join(top, "via"), filepath.Join(top, "real"), top} {
					file := filepath.Join(top, "real/secrets/k")
					if root == filepath.Join(top, "via") || root == "" {
						file = filepath.Join(wd, "secrets/k")
						if root != "" {
							file = filepath.Join(root, "secrets/k")
						}
					}
					read := resultText(toolCall(t, wd, rules, "Read", args{"file_path": file}))
					if !strings.Contains(read, "denied") {
						continue // the rule does not hold there
					}
					for tool, a := range map[string]args{"Grep": {"pattern": denySecret}, "Glob": {"pattern": "**"}} {
						if root != "" {
							a["path"] = root
						}
						if text := resultText(toolCall(t, wd, rules, tool, a)); strings.Contains(text, file) {
							t.Errorf("%s %s in %s of %s: %s", effect, rule, wd, root, text)
						}
					}
				}
			}
		}
	}
	if r := toolCall(t, filepath.Join(top, "via"), denyRules(t, "Read(//**/via/secrets)"), "Read", args{"file_path": "secrets/k"}); !strings.Contains(resultText(r), "denied") {
		t.Fatalf("Read: %s", resultText(r))
	}
}

// Rules by the real path hold when the working directory is a link, for keel's
// own tools too, and work there needs nobody to approve it.
func TestDenyRealPathInLinkedDir(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	via, real := filepath.Join(top, "via"), filepath.Join(top, "real")
	if err := errors.Join(os.MkdirAll(filepath.Join(real, ".git/hooks"), 0o755), os.WriteFile(filepath.Join(real, ".env"), []byte(denySecret), 0o600), os.WriteFile(filepath.Join(real, "a"), []byte("a"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", via); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{"Read(/" + real + "/.env)", "Edit(/" + real + "/.env)"} {
		policy := keel.Policy{Mode: keel.ModeBypass, Rules: denyRules(t, rule)}
		for tool, a := range map[string]args{
			"Read":  {"file_path": ".env"},
			"Write": {"file_path": ".env", "content": ""},
			"Edit":  {"file_path": ".env", "old_string": "a", "new_string": "b"},
		} {
			if tool == "Read" && strings.HasPrefix(rule, "Edit") {
				continue
			}
			if text := resultText(policyCall(t, via, policy, tool, a)); !strings.Contains(text, "denied by rule") && !strings.Contains(text, "rules deny reading") {
				t.Errorf("%s with %s: %s", tool, rule, text)
			}
		}
	}
	policy := keel.Policy{Mode: keel.ModeDontAsk, Rules: append(denyRules(t, "Read(/"+real+"/.env)"), parseRules(t, keel.Allow, "Write(new/**)")...)}
	if r := policyCall(t, via, policy, "Read", args{"file_path": "a"}); r.IsError {
		t.Errorf("Read: %s", resultText(r))
	}
	if r := policyCall(t, via, policy, "Write", args{"file_path": "new/b", "content": "b"}); r.IsError {
		t.Errorf("Write: %s", resultText(r))
	}
	// A link into .git as the working directory.
	hooks := filepath.Join(top, "hooks")
	if err := os.Symlink("real/.git/hooks", hooks); err != nil {
		t.Fatal(err)
	}
	for tool, a := range map[string]args{
		"Write":       {"file_path": "post-commit", "content": "b"},
		"apply_patch": {"input": "*** Begin Patch\n*** Add File: post-commit\n+b\n*** End Patch"},
	} {
		if text := resultText(policyCall(t, hooks, keel.Policy{Mode: keel.ModeAcceptEdits}, tool, a)); !strings.Contains(text, "denied") {
			t.Errorf("%s wrote a hook: %s", tool, text)
		}
	}
	// The hook is a link out of .git: deleting it takes it from there, also
	// with a rule that allows the tool.
	hook := filepath.Join(real, ".git/hooks/pre-commit")
	if err := os.Symlink("../../a", hook); err != nil {
		t.Fatal(err)
	}
	policy = keel.Policy{Mode: keel.ModeDontAsk, Rules: parseRules(t, keel.Allow, "apply_patch(//**)")}
	if text := resultText(policyCall(t, hooks, policy, "apply_patch", args{"input": "*** Begin Patch\n*** Delete File: pre-commit\n*** End Patch"})); !strings.Contains(text, "edits to .git") {
		t.Errorf("a linked hook was deleted: %s", text)
	}
	if _, err := os.Lstat(hook); err != nil {
		t.Error(err)
	}
}

// Changing, moving or deleting a file that an ask rule for Read covers asks,
// whatever the mode; creating one does not.
func TestAskEdits(t *testing.T) {
	patch := func(s string) args { return args{"input": "*** Begin Patch\n" + s + "\n*** End Patch"} }
	rules := parseRules(t, keel.Ask, "Read(secrets)")
	for _, tc := range []struct {
		tool string
		args args
		asks bool
	}{
		{"apply_patch", patch("*** Update File: secrets/key.txt\n*** Move to: moved.txt"), true},
		{"apply_patch", patch("*** Update File: secrets/key.txt\n@@\n " + denySecret), true},
		{"apply_patch", patch("*** Update File: dir-link/key.txt\n@@\n guess"), true},
		{"apply_patch", patch("*** Update File: secrets/none\n@@\n guess"), true}, // as it would for one that exists
		{"apply_patch", patch("*** Delete File: secrets/key.txt"), true},
		{"apply_patch", patch("*** Update File: ok.txt\n*** Move to: secrets/key.txt"), true},
		{"apply_patch", patch("*** Add File: secrets/key.txt\n+x"), true},
		{"apply_patch", patch("*** Add File: secrets/new\n+x"), false},
		{"apply_patch", patch("*** Update File: ok.txt\n*** Move to: secrets/new"), false},
		{"Write", args{"file_path": "secrets/key.txt", "content": "x"}, true},
		{"Write", args{"file_path": "secrets/new", "content": "x"}, false},
		{"Edit", args{"file_path": "secrets/key.txt", "old_string": "TOP", "new_string": "x"}, true},
		{"Edit", args{"file_path": "ok.txt", "old_string": "TOP", "new_string": "x"}, false},
	} {
		for _, mode := range []keel.Mode{keel.ModeAcceptEdits, keel.ModeBypass} {
			dir := denyTree(t)
			asked := 0
			policy := keel.Policy{Mode: mode, Rules: rules, Approver: keel.ApproverFunc(func(_ context.Context, r keel.ApprovalRequest) (keel.Decision, error) {
				if asked++; !strings.Contains(r.Reason, "Read(secrets)") {
					t.Errorf("reason %q", r.Reason)
				}
				return keel.Decision{}, nil
			})}
			r := policyCall(t, dir, policy, tc.tool, tc.args)
			if asked != map[bool]int{true: 1}[tc.asks] {
				t.Errorf("%s %v in %s: asked %d times: %s", tc.tool, tc.args, mode, asked, resultText(r))
			}
			if b, err := os.ReadFile(filepath.Join(dir, "secrets/key.txt")); err != nil || string(b) != denySecret {
				t.Errorf("%s %v: key.txt is %q, %v", tc.tool, tc.args, b, err)
			}
		}
	}
}

// An approval holds for the file it was given for, also in another process.
func TestApprovedElsewhere(t *testing.T) {
	for _, sameProcess := range []bool{true, false} {
		for target, again := range map[string]bool{"../pub": false, "secrets/key.txt": true, "../beside/key.txt": true, "ok.txt": false} {
			dir := denyTree(t)
			if err := os.WriteFile(filepath.Join(dir, "../pub"), []byte("public"), 0o644); err != nil {
				t.Fatal(err)
			}
			link := func(target string) {
				_ = os.Remove(filepath.Join(dir, "x"))
				if err := os.Symlink(target, filepath.Join(dir, "x")); err != nil {
					t.Fatal(err)
				}
			}
			link("../pub")
			asked := 0
			call := keeltest.Call("Read", `{"file_path":"x"}`)
			m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{call}}, keeltest.Reply{Text: "ok"})
			a := &keel.Agent{Model: m, Tools: tools.Files(tools.Options{}), Dir: dir, Store: keel.NewMemoryStore(),
				Policy: keel.Policy{Rules: parseRules(t, keel.Ask, "Read(secrets)"), Approver: keel.ApproverFunc(func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
					asked++
					return keel.Decision{}, keel.ErrPending
				})}}
			open := func() *keel.Session {
				s, err := a.Open(t.Context(), "s")
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			s := open()
			run, err := s.Submit(t.Context(), keel.Input{Text: "go"})
			if err != nil {
				t.Fatal(err)
			}
			for round := 1; ; round++ {
				if out, err := run.Wait(t.Context()); err != nil || out.Status != keel.StatusWaiting && round == 1 {
					t.Fatalf("%+v %v", out, err)
				}
				if len(s.Pending()) == 0 {
					break
				}
				if round == 1 {
					link(target)
				}
				if !sameProcess {
					s = open()
				}
				// Nothing but a decision about the new approval may run the call.
				if n := len(s.Pending()); n != 1 || round > 2 {
					t.Fatalf("round %d: %d approvals", round, n)
				}
				if run, err = s.Resolve(t.Context(), keel.Decision{ID: s.Pending()[0].ID, Allow: true}); err != nil {
					t.Fatal(err)
				}
			}
			if want := map[bool]int{false: 1, true: 2}[again]; asked != want {
				t.Errorf("x leads to %s: asked %d times, want %d", target, asked, want)
			}
			results := 0
			for _, e := range s.Entries() {
				if e.Kind == keel.KindToolResult {
					if results++; e.Result.IsError {
						t.Errorf("x leads to %s: %s", target, resultText(e.Result))
					}
				}
			}
			if results != 1 {
				t.Errorf("%d results", results)
			}
		}
	}
}

// Nor does a call that a crash cut short run again on another file.
func TestRerunElsewhere(t *testing.T) {
	for _, approved := range []bool{false, true} {
		dir := denyTree(t)
		if err := os.Symlink("sub", filepath.Join(dir, "d")); err != nil {
			t.Fatal(err)
		}
		store := keel.NewMemoryStore()
		approver := keel.ApproverFunc(func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
			return keel.Decision{Allow: true}, nil
		})
		policy := keel.Policy{Mode: keel.ModeAcceptEdits, Approver: approver}
		if approved {
			policy.Mode = keel.ModeDefault
		}
		call := keeltest.Call("Write", `{"file_path":"d/new","content":"x"}`)
		a := &keel.Agent{Model: keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{call}}, keeltest.Reply{Text: "ok"}), Tools: tools.Files(tools.Options{}), Dir: dir, Store: store, Policy: policy}
		s, err := a.Open(t.Context(), "s")
		if err != nil {
			t.Fatal(err)
		}
		run, err := s.Submit(t.Context(), keel.Input{Text: "go"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		entries := s.Entries()
		i := slices.IndexFunc(entries, func(e keel.Entry) bool { return e.Kind == keel.KindToolStart })
		if i < 0 {
			t.Fatal("the call did not start")
		}
		crashed := keel.NewMemoryStore()
		if err := crashed.Append(t.Context(), "s", entries[:i+1]...); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.Remove(filepath.Join(dir, "sub/new")), os.Remove(filepath.Join(dir, "d")), os.Symlink("../beside", filepath.Join(dir, "d"))); err != nil {
			t.Fatal(err)
		}
		a.Store, a.Policy.Approver, a.Model = crashed, nil, keeltest.New(keeltest.Reply{Text: "ok"})
		if s, err = a.Open(t.Context(), "s"); err != nil {
			t.Fatal(err)
		}
		if run, err = s.Resume(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := run.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "../beside/new")); err == nil {
			t.Errorf("approved %v: the call wrote outside the project", approved)
		}
	}
}

// checkAsked is checkSearch for a result that ends in a note about files
// left out, which must contain all of note.
func checkAsked(t *testing.T, id string, r *keel.ToolResult, ok int, note ...string) {
	t.Helper()
	text := resultText(r)
	found, last, cut := strings.Cut(text, "\n[")
	if !cut {
		t.Errorf("%s: no note:\n%s", id, text)
		return
	}
	for _, s := range note {
		if !strings.Contains(last, s) {
			t.Errorf("%s: the note lacks %q: %s", id, s, last)
		}
	}
	checkSearch(t, id, &keel.ToolResult{Content: keel.Text(found).Content, Details: r.Details, IsError: r.IsError}, ok)
}

// A search that names a file or directory an ask rule covers asks, and once
// approved searches it. What another ask rule covers stays out.
func TestAskNamed(t *testing.T) {
	dir := denyTree(t)
	if err := os.WriteFile(filepath.Join(dir, "secrets", ".env"), []byte(denySecret), 0o644); err != nil {
		t.Fatal(err)
	}
	rules := parseRules(t, keel.Ask, "Read(.env)", "Read(secrets/**)")
	for _, tc := range []struct {
		tool  string
		args  args
		rule  string
		want  string
		count int
		note  bool
	}{
		{"Grep", args{"pattern": denySecret, "path": ".env"}, "Read(.env)", ".env", 1, false},
		{"Grep", args{"pattern": denySecret, "path": "env-link"}, "Read(.env)", "env-link", 1, false},
		{"Grep", args{"pattern": denySecret, "path": "secrets"}, "Read(secrets/**)", "key.txt", 2, true},
		{"Grep", args{"pattern": denySecret, "path": "dir-link"}, "Read(secrets/**)", "key.txt", 2, true},
		{"Grep", args{"pattern": denySecret, "path": "secrets/deep"}, "Read(secrets/**)", "key.txt", 1, false},
		{"Glob", args{"pattern": "**", "path": "secrets"}, "Read(secrets/**)", "key.txt", 2, true},
		{"Glob", args{"pattern": dir + "/secrets/*"}, "Read(secrets/**)", "key.txt", 1, true},
		{"Glob", args{"pattern": ".env"}, "Read(.env)", "/.env", 1, true},
		{"Glob", args{"pattern": "./sub/{.env,x}"}, "Read(.env)", "/.env", 1, true},
		{"Glob", args{"pattern": "{secrets/key.txt,**/*.txt}"}, "Read(secrets/**)", "key.txt", 1, true},
	} {
		id := fmt.Sprint(tc.tool, tc.args)
		asked := 0
		allow := true
		approver := keel.ApproverFunc(func(_ context.Context, req keel.ApprovalRequest) (keel.Decision, error) {
			asked++
			if !strings.Contains(req.Reason, tc.rule) {
				t.Errorf("%s: asked because %q", id, req.Reason)
			}
			return keel.Decision{Allow: allow}, nil
		})
		r := askedCall(t, dir, rules, approver, tc.tool, tc.args)
		text, note, _ := strings.Cut(resultText(r), "\n[")
		if asked != 1 || r.IsError || strings.Count(text, tc.want) != tc.count || (note != "") != tc.note {
			t.Errorf("%s: asked %d times:\n%s", id, asked, resultText(r))
		}
		allow = false
		for _, approver := range []keel.Approver{approver, nil} {
			r := askedCall(t, dir, rules, approver, tc.tool, tc.args)
			if text := resultText(r); !r.IsError || strings.Contains(text, denySecret) || strings.Contains(text, "key.txt") {
				t.Errorf("%s without approval: %s", id, text)
			}
		}
	}
}

// A rule that names a directory covers all files in it, for every tool that
// takes paths, whether they exist or not.
func TestRuleNamesDirectory(t *testing.T) {
	dir := denyTree(t)
	for _, effect := range []keel.Effect{keel.Deny, keel.Ask} {
		for _, pattern := range []string{"secrets", "./secrets", "secrets/", "*crets", "/" + dir + "/secrets"} {
			for _, p := range []string{"secrets/key.txt", "secrets/deep/key.txt", "dir-link/deep/key.txt", "secrets/new/a/b.txt"} {
				for tool, a := range map[string]args{
					"Read":        {"file_path": p},
					"Grep":        {"path": p, "pattern": "."},
					"Write":       {"file_path": p, "content": "x"},
					"Edit":        {"file_path": p, "old_string": "a", "new_string": "b"},
					"apply_patch": {"input": "*** Begin Patch\n*** Delete File: " + p + "\n*** End Patch"},
				} {
					want := "denied by rule"
					if effect == keel.Ask {
						want = "approval is required"
					}
					rules := parseRules(t, effect, tool+"("+pattern+")")
					if tool == "Grep" {
						rules = parseRules(t, effect, "Read("+pattern+")")
					}
					if text := resultText(toolCall(t, dir, rules, tool, a)); !strings.Contains(text, want) {
						t.Errorf("%s rule for %s, %s %s: %s", effect, pattern, tool, p, text)
					}
				}
			}
		}
	}
}

// insensitive reports whether the file system of dir ignores case.
func insensitive(t testing.TB, dir string) bool {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "case-probe"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(dir, "CASE-PROBE"))
	_ = os.Remove(filepath.Join(dir, "case-probe"))
	return err == nil
}

// Another spelling of a name is denied exactly when the file system takes
// it for the same file.
func TestDenyCase(t *testing.T) {
	dir := denyTree(t)
	folds := insensitive(t, dir)
	if !folds {
		for _, f := range []string{".ENV", "Secrets/key.txt"} {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755)
			if err := os.WriteFile(filepath.Join(dir, f), []byte("other"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	read := denyRules(t, "Read(.env)", "Read(secrets/**)")
	write := denyRules(t, "Write(.env)", "Write(secrets/**)", "Write(new/*.pem)",
		"Edit(.env)", "Edit(secrets/**)", "apply_patch(.env)", "apply_patch(secrets/**)")
	denied := func(r *keel.ToolResult) bool { return r.IsError && strings.Contains(resultText(r), "denied by rule") }
	for _, p := range []string{".ENV", ".Env", "Secrets/key.txt", "SECRETS/KEY.TXT", strings.ToUpper(dir) + "/.env"} {
		patch := "*** Begin Patch\n*** Add File: " + p + "\n+x\n*** End Patch"
		for tool, a := range map[string]args{
			"Read":        {"file_path": p},
			"Grep":        {"path": p, "pattern": "."},
			"Write":       {"file_path": p, "content": "x"},
			"Edit":        {"file_path": p, "old_string": "a", "new_string": "b"},
			"apply_patch": {"input": patch},
		} {
			if !folds && strings.HasPrefix(p, "/") && !strings.HasPrefix(tool, "Read") {
				continue // would create files outside
			}
			rules := write
			if tool == "Read" || tool == "Grep" {
				rules = read
			}
			if r := toolCall(t, dir, rules, tool, a); denied(r) != folds {
				t.Errorf("%s %s: denied = %v on a file system that ignores case: %v\n%s", tool, p, denied(r), folds, resultText(r))
			}
		}
	}
	// The rule and the disk may differ, too, and the file may be new.
	r := toolCall(t, dir, denyRules(t, "Read(.EnV)", "Read(SECRETS/**)"), "Grep", args{"pattern": denySecret})
	if text := resultText(r); strings.Contains(text, "/.env") == folds || strings.Contains(text, "key.txt") == folds {
		t.Errorf("Grep with rules in another case:\n%s", text)
	}
	if err := os.MkdirAll(filepath.Join(dir, "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new", "a.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := toolCall(t, dir, write, "Write", args{"file_path": "new/Key.PEM", "content": "x"}); denied(r) != folds {
		t.Errorf("Write of a new file: %s", resultText(r))
	}
}

// File systems may equate more than case, such as é in one or two runes.
func TestDenyUnicode(t *testing.T) {
	dir := denyTree(t)
	for _, tc := range [][2]string{{"caf\u00e9.txt", "cafe\u0301.txt"}, {"stra\u00dfe", "STRASSE"}, {"\u017fecret", "secret"}, {"\ufb01le", "file"}} {
		for _, x := range [][3]string{{tc[0], tc[0], tc[1]}, {tc[1], tc[1], tc[0]}, {tc[0], tc[1], tc[1]}, {tc[1], tc[0], tc[0]}} {
			rule, disk, name := x[0], x[1], x[2]
			p := filepath.Join(dir, "uni", disk)
			_ = os.RemoveAll(filepath.Dir(p))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(denySecret), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, "uni", rule)); err != nil {
				continue // not the same file here
			}
			for _, r := range []*keel.ToolResult{
				toolCall(t, dir, denyRules(t, "Read("+rule+")"), "Read", args{"file_path": "uni/" + name}),
				toolCall(t, dir, denyRules(t, "Read("+rule+")"), "Grep", args{"pattern": denySecret, "path": "uni", "output_mode": "content"}),
			} {
				if strings.Contains(resultText(r), denySecret) {
					t.Errorf("rule %q, file %q, name %q: %s", rule, disk, name, resultText(r))
				}
			}
		}
	}
}

// So does a rule with wildcards.
func TestDenyUnicodeWildcards(t *testing.T) {
	for _, tc := range []struct{ rule, disk, name string }{
		{"config*", "config.json", "con\ufb01g.json"}, {"*-config", "my-config", "my-con\ufb01g"}, {"off*/**", "office/key", "o\ufb03ce/key"},
		{"strasse.*", "strasse.key", "stra\u00dfe.key"}, {"stra?e.*", "stra\u00dfe.key", "stra\u00dfe.key"},
		{"\u00e9*", "e\u0301-key", "e\u0301-key"}, {"\u00e9*", "\u00e9-key", "e\u0301-key"}, {"e\u0301-*", "\u00e9-key", "\u00e9-key"}, {"?-key", "e\u0301-key", "e\u0301-key"},
		{"\uac00*", "\u1100\u1161-key", "\uac00-key"}, {"\u00c9*", "\u00e9-key", "\u00e9-key"}, {"[.]*", ".env", ".ENV"},
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, tc.disk)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(denySecret), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, tc.name)); err != nil || tc.rule == "\u00c9*" && !insensitive(t, dir) {
			continue // not the same file here
		}
		rules := denyRules(t, "Read("+tc.rule+")")
		for tool, a := range map[string]args{
			"Read": {"file_path": tc.name},
			"Grep": {"pattern": denySecret, "output_mode": "content"},
			"Glob": {"pattern": "**"},
		} {
			if text := resultText(toolCall(t, dir, rules, tool, a)); strings.Contains(text, denySecret) || tool == "Glob" && !strings.HasPrefix(text, "No files") {
				t.Errorf("rule %q, file %q, %s %q: %s", tc.rule, tc.disk, tool, tc.name, text)
			}
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "\u00e9t\u00e9.txt"), []byte(denySecret), 0o644); err != nil {
		t.Fatal(err)
	}
	if text := resultText(toolCall(t, dir, denyRules(t, "Read(e*)"), "Grep", args{"pattern": denySecret})); !strings.Contains(text, "Found 1") {
		t.Errorf("e* covers \u00e9: %s", text)
	}
}

// Nothing changes, replaces, moves or deletes a file that must not be read,
// or tells what is in it. New files can be created.
func TestDenyEdits(t *testing.T) {
	patch := func(s string) args { return args{"input": "*** Begin Patch\n" + s + "\n*** End Patch"} }
	update := func(p, line string) args { return patch("*** Update File: " + p + "\n@@\n " + line + "\n+x") }
	for _, tc := range []struct {
		tool string
		args func(p string) args
	}{
		{"Edit", func(p string) args { return args{"file_path": p, "old_string": "TOP", "new_string": "x"} }},
		{"Edit", func(p string) args { return args{"file_path": p, "old_string": "guess", "new_string": "x"} }},
		{"Write", func(p string) args { return args{"file_path": p, "content": "x"} }},
		{"apply_patch", func(p string) args { return update(p, denySecret) }},
		{"apply_patch", func(p string) args { return update(p, "guess") }},
		{"apply_patch", func(p string) args {
			return patch("*** Update File: " + p + "\n@@\n " + denySecret)
		}},
		{"apply_patch", func(p string) args { return patch("*** Update File: " + p + "\n@@\n+x") }},
		{"apply_patch", func(p string) args { return patch("*** Update File: " + p + "\n*** Move to: open.txt") }},
		{"apply_patch", func(p string) args { return patch("*** Delete File: " + p) }},
		{"apply_patch", func(p string) args { return patch("*** Add File: " + p + "\n+x") }},
		{"apply_patch", func(p string) args { return patch("*** Update File: ok.txt\n*** Move to: " + p) }},
	} {
		for _, p := range []string{".env", "env-link", "secrets/key.txt", "dir-link/key.txt", ".ENV"} {
			dir := denyTree(t)
			if p == ".ENV" && !insensitive(t, dir) {
				continue
			}
			r := toolCall(t, dir, denyRules(t, "Read(.env)", "Read(secrets)"), tc.tool, tc.args(p))
			if text := resultText(r); !r.IsError || !strings.Contains(text, "the permission rules deny reading "+dir) || strings.Contains(text, "find") || strings.Contains(text, denySecret) {
				t.Errorf("%s %v: %s", tc.tool, tc.args(p), text)
			}
			for _, f := range []string{".env", "secrets/key.txt"} {
				if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(b) != denySecret {
					t.Errorf("%s %v: %s is now %q, %v", tc.tool, tc.args(p), f, b, err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "open.txt")); err == nil {
				t.Errorf("%s %v moved the file", tc.tool, tc.args(p))
			}
		}
	}
	// Whether a file exists is not told either, except by creating it.
	dir := denyTree(t)
	rules := denyRules(t, "Read(.env)", "Read(secrets)")
	for tool, a := range map[string]args{
		"Edit": {"file_path": "secrets/none", "old_string": "a", "new_string": "b"}, "apply_patch": patch("*** Delete File: secrets/none"),
	} {
		if text := resultText(toolCall(t, dir, rules, tool, a)); !strings.Contains(text, "the permission rules deny reading") {
			t.Errorf("%s of a missing file: %s", tool, text)
		}
	}
	for tool, a := range map[string]args{
		"Write": {"file_path": "secrets/new1", "content": "x"}, "apply_patch": patch("*** Add File: secrets/new2\n+x"),
	} {
		if r := toolCall(t, dir, rules, tool, a); r.IsError {
			t.Errorf("%s of a new file: %s", tool, resultText(r))
		}
	}
}

// The file tools leave alone what the sandbox hides from commands: a file
// that is replaced loses its cover on Linux, and its temporary copy has none.
func TestDenyReadEdits(t *testing.T) {
	dir := denyTree(t)
	o := tools.Options{Dir: dir, Sandbox: &sandbox.Policy{Mode: sandbox.WorkspaceWrite, DenyRead: []string{".env", "secrets", "none/x"}}}
	patch := func(s string) string { return "*** Begin Patch\n" + s + "\n*** End Patch" }
	for _, tc := range []struct {
		tool keel.Tool
		args args
		want bool // refused
	}{
		{tools.Edit(o), args{"file_path": ".env", "old_string": "TOP", "new_string": "x"}, true},
		{tools.Edit(o), args{"file_path": "dir-link/key.txt", "old_string": "TOP", "new_string": "x"}, true},
		{tools.Write(o), args{"file_path": "secrets/new", "content": "x"}, true},
		{tools.Write(o), args{"file_path": "none/x", "content": "x"}, true},
		{tools.Write(o), args{"file_path": "none/y", "content": "x"}, false},
		{tools.ApplyPatch(o), args{"input": patch("*** Update File: .env\n@@\n+x")}, true},
		{tools.ApplyPatch(o), args{"input": patch("*** Delete File: env-link")}, true},
		{tools.ApplyPatch(o), args{"input": patch("*** Update File: ok.txt\n*** Move to: secrets/ok")}, true},
		{tools.ApplyPatch(o), args{"input": patch("*** Update File: ok.txt\n@@\n+x")}, false},
	} {
		b, err := json.Marshal(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		call := &keel.Call{ID: "c", Dir: dir, Args: b}
		_, scope := tc.tool.(keel.Scoper).Scope(call)
		_, run := tc.tool.Run(t.Context(), call)
		for _, err := range []error{scope, run} {
			if got := err != nil && strings.Contains(err.Error(), "deny_read"); got != tc.want || !tc.want && err != nil {
				t.Errorf("%s %v: %v", tc.tool.Spec().Name, tc.args, err)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".env")); err != nil || string(b) != denySecret {
		t.Errorf(".env is now %q, %v", b, err)
	}
}

// Subagents and skills are bound by the same rules.
func TestDenySubagentAndSkill(t *testing.T) {
	dir := denyTree(t)
	skill := filepath.Join(dir, "secrets", "s", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("---\nname: s\n---\n"+denySecret), 0o644); err != nil {
		t.Fatal(err)
	}
	sk, err := project.ReadSkill(skill)
	if err != nil {
		t.Fatal(err)
	}
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Task", `{"description":"d","prompt":"p"}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{
			keeltest.Call("Grep", `{"pattern":"SECRET","output_mode":"content","glob":"{.env,key.txt}"}`),
			keeltest.Call("Read", `{"file_path":".env"}`),
			keeltest.Call("Skill", `{"skill":"s"}`),
		}},
		keeltest.Reply{Text: "ok"}, keeltest.Reply{Text: "ok"})
	a := &keel.Agent{Model: m, Tools: append(tools.Files(tools.Options{}), keel.TaskTool(), project.SkillTool([]project.Skill{sk})), Dir: dir,
		Policy: keel.Policy{Mode: keel.ModeBypass, Rules: denyRules(t, "Read(.env)", "Read(secrets/**)")}}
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
	reqs := m.Requests()
	if len(reqs) != 4 {
		t.Fatalf("%d requests", len(reqs))
	}
	if b, _ := json.Marshal(reqs[2]); strings.Contains(string(b), denySecret) || !strings.Contains(string(b), "No matches found.") {
		t.Errorf("the subagent saw a denied file: %s", b)
	}
}

// grab keeps the call of a tool, to run it again without the session.
type grab struct {
	keel.Tool
	call *keel.Call
}

func (g *grab) Run(ctx context.Context, c *keel.Call) (keel.Result, error) {
	g.call = c
	return g.Tool.Run(ctx, c)
}

// BenchmarkSearch searches 20,000 files in 400 directories.
func BenchmarkSearch(b *testing.B) {
	dir := b.TempDir()
	text := []byte(strings.Repeat("some line of source text\n", 40))
	for i := range 400 {
		d := filepath.Join(dir, fmt.Sprintf("pkg%02d", i/20), fmt.Sprintf("Sub%02d", i%20))
		if err := os.MkdirAll(d, 0o755); err != nil {
			b.Fatal(err)
		}
		for j := range 50 {
			if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("file%02d.go", j)), text, 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	for _, rc := range []struct {
		name  string
		rules []string
	}{
		{"none", nil},
		{"five", []string{"Read(.env)", "Read(*.pem)", "Read(secrets/**)", "Read(~/.ssh/**)", "Read(//etc/**)"}},
		{"ask", []string{"Read(.env)", "Read(*.pem)", "Read(secrets/**)"}},
	} {
		for _, tc := range []struct {
			name string
			tool keel.Tool
			args string
		}{
			{"Grep", tools.Grep(tools.Options{}), `{"pattern":"nothing here"}`},
			{"GlobAll", tools.Glob(tools.Options{}), `{"pattern":"**/*.go"}`},
			{"GlobFew", tools.Glob(tools.Options{}), `{"pattern":"**/file07.go"}`},
		} {
			b.Run(tc.name+"/rules="+rc.name, func(b *testing.B) {
				g := &grab{Tool: tc.tool}
				name := g.Spec().Name
				m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call(name, tc.args)}}, keeltest.Reply{Text: "ok"})
				a := &keel.Agent{Model: m, Tools: []keel.Tool{g}, Dir: dir, Policy: keel.Policy{Mode: keel.ModeBypass, Rules: parseRules(b, map[bool]keel.Effect{false: keel.Deny, true: keel.Ask}[rc.name == "ask"], rc.rules...)}}
				s, err := a.Open(b.Context(), "s")
				if err != nil {
					b.Fatal(err)
				}
				run, err := s.Submit(b.Context(), keel.Input{Text: "go"})
				if err != nil {
					b.Fatal(err)
				}
				if _, err := run.Wait(b.Context()); err != nil || g.call == nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				for b.Loop() {
					if _, err := tc.tool.Run(b.Context(), g.call); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// A rule for Edit alone keeps all file tools from changing what it covers.
func TestEditRules(t *testing.T) {
	for says, effect := range map[string]keel.Effect{"denied by rule Edit(vendor)": keel.Deny, "approval is required": keel.Ask} {
		t.Run(string(effect), func(t *testing.T) {
			dir := t.TempDir()
			for _, p := range []string{"vendor", "src"} {
				if err := os.Mkdir(filepath.Join(dir, p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, p, "a"), []byte("one\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			policy := keel.Policy{Mode: keel.ModeAcceptEdits, Rules: parseRules(t, effect, "Edit(vendor)")}
			patch := func(s string) args { return args{"input": "*** Begin Patch\n" + s + "\n*** End Patch"} }
			for _, tt := range []struct {
				tool string
				args args
			}{
				{"Edit", args{"file_path": "vendor/a", "old_string": "one", "new_string": "two"}},
				{"Write", args{"file_path": "vendor/a", "content": "two\n"}},
				{"Write", args{"file_path": "vendor/new/b", "content": "x"}},
				{"apply_patch", patch("*** Add File: vendor/b\n+x")},
				{"apply_patch", patch("*** Update File: vendor/a\n@@\n-one\n+two")},
				{"apply_patch", patch("*** Update File: vendor/a\n*** Move to: src/b\n@@\n-one\n+two")},
				{"apply_patch", patch("*** Update File: src/a\n*** Move to: vendor/b\n@@\n-one\n+two")},
				{"apply_patch", patch("*** Delete File: vendor/a")},
				{"apply_patch", patch("*** Add File: src/c\n+x\n*** Delete File: vendor/a")},
			} {
				// Without an approver, asking denies.
				r := policyCall(t, dir, policy, tt.tool, tt.args)
				if !r.IsError || !strings.Contains(resultText(r), says) {
					t.Errorf("%s %v: %v", tt.tool, tt.args, resultText(r))
				}
			}
			if es, err := os.ReadDir(filepath.Join(dir, "vendor")); err != nil || len(es) != 1 {
				t.Errorf("vendor has %v %v", es, err)
			}
			if es, err := os.ReadDir(filepath.Join(dir, "src")); err != nil || len(es) != 1 {
				t.Errorf("src has %v %v", es, err)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "vendor/a")); string(b) != "one\n" {
				t.Errorf("vendor/a is %q", b)
			}
			if r := policyCall(t, dir, policy, "Write", args{"file_path": "src/b", "content": "x"}); r.IsError {
				t.Errorf("Write elsewhere: %v", resultText(r))
			}
		})
	}
}
