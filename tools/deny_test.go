package tools_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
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
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	o := tools.Options{}
	m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call(name, string(b))}}, keeltest.Reply{Text: "ok"})
	a := &keel.Agent{Model: m, Tools: append(tools.Files(o), tools.ApplyPatch(o)), Dir: dir,
		Policy: keel.Policy{Mode: keel.ModeBypass, Rules: rules, Approver: approver}}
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
			checkAsked(t, "Grep "+mode, r, 2, "4 files", "Read(.env)", "Read(secrets/**)")
		}
		r := askedCall(t, dir, ask, approver, "Glob", args{"pattern": "**"})
		checkAsked(t, "Glob", r, 3, "8 files", "Read(.env)", "Read(secrets/**)") // with links
		r = askedCall(t, dir, ask, approver, "Grep", args{"pattern": denySecret, "path": "sub"})
		checkAsked(t, "Grep sub", r, 1, "1 file ", "Read(.env)")
	}
	// Also when nothing else is found, but only for files the search wants.
	for _, tc := range []struct {
		tool string
		args args
		want bool
	}{
		{"Grep", args{"pattern": denySecret, "glob": ".env"}, true},
		{"Grep", args{"pattern": denySecret, "glob": "*.go"}, false},
		{"Glob", args{"pattern": "**/.en*"}, true},
		{"Glob", args{"pattern": "**/*.go"}, false},
	} {
		r := askedCall(t, dir, ask, never, tc.tool, tc.args)
		if text := resultText(r); r.IsError || !strings.HasPrefix(text, "No ") || strings.Contains(text, "Read(.env)") != tc.want || strings.Contains(text, "secrets") {
			t.Errorf("%s %v: %s", tc.tool, tc.args, text)
		}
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
		{"Glob", args{"pattern": ".env"}, "Read(.env)", "/.env", 1, false},
		{"Glob", args{"pattern": "./sub/{.env,x}"}, "Read(.env)", "/.env", 1, false},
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
				a := &keel.Agent{Model: m, Tools: []keel.Tool{g}, Dir: dir, Policy: keel.Policy{Mode: keel.ModeBypass, Rules: denyRules(b, rc.rules...)}}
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
