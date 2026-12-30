package keel

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestParseRule(t *testing.T) {
	for _, tc := range []struct {
		in, tool, pattern string
		ok                bool
	}{
		{"Bash", "Bash", "", true},
		{"Bash(go test *)", "Bash", "go test *", true},
		{" Edit(src/**) ", "Edit", "src/**", true},
		{"mcp__github__*", "mcp__github__*", "", true},
		{"Bash(go test", "", "", false},
		{"(x)", "", "", false},
	} {
		r, err := ParseRule(Allow, tc.in)
		if (err == nil) != tc.ok || (tc.ok && (r.Tool != tc.tool || r.Pattern != tc.pattern)) {
			t.Errorf("ParseRule(%q) = %+v, %v", tc.in, r, err)
		}
		if tc.ok && r.String() != stringsTrim(tc.in) {
			t.Errorf("String() = %q", r.String())
		}
	}
	if _, err := ParseRule("maybe", "Bash"); err == nil {
		t.Error("unknown effect accepted")
	}
}

func stringsTrim(s string) string {
	for len(s) > 0 && s[0] == ' ' {
		s = s[1:]
	}
	for len(s) > 0 && s[len(s)-1] == ' ' {
		s = s[:len(s)-1]
	}
	return s
}

func TestParseMode(t *testing.T) {
	for _, m := range []string{"", "default", "acceptEdits", "plan", "dontAsk", "bypassPermissions"} {
		if _, err := ParseMode(m); err != nil {
			t.Error(m, err)
		}
	}
	if _, err := ParseMode("yolo"); err == nil {
		t.Error("unknown mode accepted")
	}
}

func TestMatchCommand(t *testing.T) {
	for _, tc := range []struct {
		pattern, cmd string
		want         bool
	}{
		{"go test *", "go test ./...", true},
		{"go test *", "go test", true},
		{"go test *", "go   test  -v", true},
		{"go test:*", "go test -run X", true},
		{"go test *", "go testify", false},
		{"npm run *", "npm install", false},
		{"git * --dry-run", "git push --dry-run", true},
		{"ls", "ls", true},
		{"ls", "ls -la", false},
		{"*", "anything", true},
	} {
		if got := matchCommand(tc.pattern, tc.cmd); got != tc.want {
			t.Errorf("matchCommand(%q, %q) = %v", tc.pattern, tc.cmd, got)
		}
	}
}

func TestMatchPath(t *testing.T) {
	home, _ := os.UserHomeDir()
	dir := "/work/proj"
	for _, tc := range []struct {
		pattern, path string
		want          bool
	}{
		{"src/**", "/work/proj/src/a/b.go", true},
		{"src/**", "/work/proj/srcx/a.go", false},
		{"src/", "/work/proj/src/x.go", true},
		{"*.env", "/work/proj/deep/dir/.env", true},
		{"*.env", "/work/proj/deep/dir/env", false},
		{".env", "/work/proj/deep/dir/.env", true},
		{"*.go", "/work/proj/a/b/c.go", true},
		{"/docs/*.md", "/work/proj/docs/a.md", true},
		{"./docs/*.md", "/work/proj/docs/a.md", true},
		{"//etc/**", "/etc/passwd", true},
		{"~/.ssh/**", filepath.Join(home, ".ssh", "id_ed25519"), true},
		{"a/*/c", "/work/proj/a/b/c", true},
		{"a/*/c", "/work/proj/a/b/x/c", false},
		{"a/**/c", "/work/proj/a/b/x/c", true},
		// Only the prefix goes, not the dot of a dotfile.
		{"./.env", "/work/proj/.env", true},
		{"/.env", "/work/proj/.env", true},
		{"./.env", "/work/proj/env", false},
		{"/.env", "/work/proj/deep/.env", false},
		{"./.github/**", "/work/proj/.github/workflows/ci.yml", true},
		{"/.git/", "/work/proj/.git/config", true},
		{"./..data", "/work/proj/..data", true},
		{"./.*", "/work/proj/.env", true},
		// Repeated prefixes and dot segments are cleaned, as call paths are.
		{".//.env", "/work/proj/.env", true},
		{"././.env", "/work/proj/.env", true},
		{"././src/**", "/work/proj/src/a.go", true},
		{"src/./.env", "/work/proj/src/.env", true},
		{"../.env", "/work/.env", true},
		{"../.env", "/work/proj/.env", false},
		{"./../.env", "/work/.env", true},
		{"./../.env", "/work/proj/.env", false},
		{"../../.ssh/**", "/.ssh/id", true},
		{"//work/./proj/.env", "/work/proj/.env", true},
		{"~/./.ssh/**", filepath.Join(home, ".ssh", "id_ed25519"), true},
		// A trailing slash covers what is beneath, whatever the prefix.
		{"./.ssh/", "/work/proj/.ssh/id", true},
		{"~/.ssh/", filepath.Join(home, ".ssh", "id_ed25519"), true},
		{"//etc/", "/etc/passwd", true},
		{"./", "/work/proj/a/b", true},
		{"/", "/work/proj/a/b", true},
		{"/", "/work/other", false},
		{"/**", "/work/proj/.env", true},
		{"//", "/etc/passwd", true},
		{"//**", "/etc/passwd", true},
	} {
		if got := matchPath(tc.pattern, tc.path, dir); got != tc.want {
			t.Errorf("matchPath(%q, %q) = %v", tc.pattern, tc.path, got)
		}
	}
	if !Glob("/a/**", "/a") || Glob("/a/b", "/a") || !Glob("/a/**/z", "/a/z") {
		t.Error("Glob edge cases")
	}
}

func TestPolicyCheck(t *testing.T) {
	dir := "/work"
	call := &Call{Dir: dir}
	bash := ToolSpec{Name: "Bash"}
	read := ToolSpec{Name: "Read", ReadOnly: true}
	edit := ToolSpec{Name: "Edit", Edits: true}
	fetch := ToolSpec{Name: "WebFetch", ReadOnly: true}
	rules := func(effect Effect, rs ...string) []Rule {
		var out []Rule
		for _, s := range rs {
			r, err := ParseRule(effect, s)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	for i, tc := range []struct {
		mode  Mode
		rules []Rule
		spec  ToolSpec
		sc    Scope
		want  Effect
	}{
		{ModeDefault, nil, read, Scope{Paths: []string{"/work/a"}}, Allow},
		{ModeDefault, nil, read, Scope{Paths: []string{"/etc/passwd"}}, Ask},
		{ModeDefault, rules(Deny, "Read(.env)"), read, Scope{Paths: []string{"/work/x/.env"}}, Deny},
		{ModeDefault, nil, bash, Scope{Commands: []string{"rm -rf x"}}, Ask},
		{ModeDefault, nil, bash, Scope{Commands: []string{"ls"}, Safe: true}, Allow},
		{ModeDefault, rules(Allow, "Bash(go test *)"), bash, Scope{Commands: []string{"go test ./...", "rm x"}}, Ask},
		{ModeDefault, rules(Allow, "Bash(go test *)", "Bash(rm *)"), bash, Scope{Commands: []string{"go test ./...", "rm x"}}, Allow},
		{ModeDefault, append(rules(Allow, "Bash"), rules(Deny, "Bash(rm *)")...), bash, Scope{Commands: []string{"ls", "rm x"}}, Deny},
		{ModeDefault, rules(Ask, "Bash(git push *)"), bash, Scope{Commands: []string{"git push origin"}}, Ask},
		{ModeBypass, rules(Ask, "Bash(git push *)"), bash, Scope{Commands: []string{"git push"}}, Ask},
		{ModeBypass, nil, bash, Scope{Commands: []string{"rm -rf /"}}, Allow},
		{ModePlan, nil, edit, Scope{Paths: []string{"/work/a"}}, Deny},
		{ModePlan, nil, read, Scope{Paths: []string{"/etc/x"}}, Allow},
		{ModeAcceptEdits, nil, edit, Scope{Paths: []string{"/work/a"}}, Allow},
		{ModeAcceptEdits, nil, edit, Scope{Paths: []string{"/elsewhere/a"}}, Ask},
		{ModeDontAsk, nil, edit, Scope{Paths: []string{"/work/a"}}, Deny},
		{ModeDefault, nil, fetch, Scope{Domains: []string{"example.com"}}, Ask},
		{ModeDefault, rules(Allow, "WebFetch(domain:*.example.com)"), fetch, Scope{Domains: []string{"docs.example.com"}}, Allow},
		{ModeDefault, rules(Allow, "WebFetch(domain:example.com)"), fetch, Scope{Domains: []string{"evil.com"}}, Ask},
		{ModeDefault, rules(Allow, "mcp__gh__*"), ToolSpec{Name: "mcp__gh__issue"}, Scope{}, Allow},
		{ModeDefault, nil, ToolSpec{Name: "mcp__gh__list", ReadOnly: true}, Scope{}, Allow},
		{ModeDefault, rules(Allow, "Edit(src/**)"), edit, Scope{}, Ask},
		{"", nil, edit, Scope{Paths: []string{"/work/a"}}, Ask},
		{ModeDefault, rules(Allow, "Bash"), bash, Scope{Commands: []string{"ls"}, Unsandboxed: true}, Ask},
		{ModeBypass, nil, bash, Scope{Commands: []string{"ls"}, Unsandboxed: true}, Ask},
		{ModeDontAsk, nil, bash, Scope{Commands: []string{"ls"}, Unsandboxed: true}, Deny},
		{ModePlan, nil, bash, Scope{Commands: []string{"ls"}, Unsandboxed: true}, Deny},
		{ModeDefault, rules(Deny, "Bash(rm *)"), bash, Scope{Commands: []string{"rm x"}, Unsandboxed: true}, Deny},
		// Deny and ask rules see commands as the shell does, allow rules as written.
		{ModeBypass, rules(Deny, "Bash(rm *)"), bash, Scope{Commands: []string{`'rm' x`}}, Deny},
		{ModeBypass, rules(Deny, "Bash(rm *)"), bash, Scope{Commands: []string{"/bin/rm x"}}, Deny},
		{ModeBypass, rules(Ask, "Bash(rm *)"), bash, Scope{Commands: []string{"A=1 rm x"}}, Ask},
		{ModeBypass, rules(Deny, "Bash(rm *)"), bash, Scope{Commands: []string{"command rm x"}}, Deny},
		{ModeBypass, rules(Deny, "Bash(rm *)"), bash, Scope{Commands: []string{"/usr/bin/env -u A B=1 sudo -n /bin/rm x"}}, Deny},
		{ModeBypass, rules(Deny, "Bash(rm *)"), bash, Scope{Commands: []string{"echo rm x"}}, Allow},
		{ModeDefault, rules(Allow, "Bash(rm *)"), bash, Scope{Commands: []string{"env rm x"}}, Ask},
		{ModeDefault, rules(Allow, "Bash(rm *)"), bash, Scope{Commands: []string{"A=1 rm x"}}, Ask},
		{ModeDefault, rules(Allow, "Bash(rm *)"), bash, Scope{Commands: []string{"/tmp/rm x"}}, Ask},
		// The commands may not be all.
		{ModeDefault, nil, bash, Scope{Commands: []string{"ls"}, Safe: true, Unclear: true}, Ask},
		{ModePlan, nil, bash, Scope{Commands: []string{"ls"}, Safe: true, Unclear: true}, Deny},
		{ModeDefault, rules(Allow, "Bash(ls *)"), bash, Scope{Commands: []string{"ls"}, Unclear: true}, Ask},
		{ModeDefault, rules(Allow, "Bash"), bash, Scope{Commands: []string{"ls"}, Unclear: true}, Allow},
		{ModeBypass, nil, bash, Scope{Commands: []string{"ls"}, Unclear: true}, Allow},
		{ModeBypass, rules(Deny, "Bash(rm *)"), bash, Scope{Commands: []string{"ls"}, Unclear: true}, Ask},
		{ModeDontAsk, append(rules(Allow, "Bash"), rules(Ask, "Bash(rm *)")...), bash, Scope{Commands: []string{"ls"}, Unclear: true}, Deny},
		// .git and .keel edits always ask, except in bypass mode.
		{ModeAcceptEdits, nil, edit, Scope{Paths: []string{"/work/.git/config"}}, Ask},
		{ModeAcceptEdits, nil, edit, Scope{Paths: []string{"/work/.git/hooks/pre-commit"}}, Ask},
		{ModeAcceptEdits, nil, edit, Scope{Paths: []string{"/work/.keel/config.toml"}}, Ask},
		{ModeAcceptEdits, nil, edit, Scope{Paths: []string{"/work/sub/.git"}}, Ask},
		{ModeAcceptEdits, nil, edit, Scope{Paths: []string{"/work/link", "/work/.git/config"}}, Ask},
		{ModeAcceptEdits, rules(Allow, "Edit"), edit, Scope{Paths: []string{"/work/.keel/config.toml"}}, Ask},
		{ModeDontAsk, rules(Allow, "Edit"), edit, Scope{Paths: []string{"/work/.git/config"}}, Deny},
		{ModeBypass, nil, edit, Scope{Paths: []string{"/work/.git/config"}}, Allow},
		{ModeDefault, rules(Deny, "Edit(.git/**)"), edit, Scope{Paths: []string{"/work/.git/config"}}, Deny},
		{ModeAcceptEdits, nil, edit, Scope{Paths: []string{"/work/.github/x.yml", "/work/.gitignore", "/work/a.keel"}}, Allow},
		{ModeDefault, nil, read, Scope{Paths: []string{"/work/.git/config"}}, Allow},
		// A link inside the directory to a file outside it is outside.
		{ModeAcceptEdits, nil, edit, Scope{Paths: []string{"/work/link", "/elsewhere/a"}}, Ask},
		{ModeDefault, nil, read, Scope{Paths: []string{"/work/link", "/elsewhere/a"}}, Ask},
		{ModeDefault, rules(Deny, "Read(//elsewhere/**)"), read, Scope{Paths: []string{"/work/link", "/elsewhere/a"}}, Deny},
		{ModeDefault, rules(Allow, "Read(link)"), read, Scope{Paths: []string{"/work/link", "/elsewhere/a"}}, Ask},
	} {
		p := Policy{Mode: tc.mode}
		v := p.check(tc.spec, call, tc.sc, tc.rules)
		if v.effect != tc.want {
			t.Errorf("case %d: %s %+v = %v (%s), want %v", i, tc.spec.Name, tc.sc, v.effect, v.reason, tc.want)
		}
	}
}

// Rules naming a dotfile with a prefix must hold for every path tool, also
// in the mode where a missed deny rule lets the call run.
func TestPolicyDotfiles(t *testing.T) {
	for _, tool := range []ToolSpec{
		{Name: "Read", ReadOnly: true}, {Name: "Glob", ReadOnly: true}, {Name: "Grep", ReadOnly: true},
		{Name: "Edit", Edits: true}, {Name: "Write", Edits: true}, {Name: "apply_patch", Edits: true},
	} {
		for pattern, file := range map[string]string{
			"./.env": "/work/.env", "/.env": "/work/.env", ".//.env": "/work/.env", "././.env": "/work/.env",
			"./.github/**": "/work/.github/workflows/ci.yml", "/.github/": "/work/.github/workflows/ci.yml",
			"../.env": "/.env",
		} {
			for _, mode := range []Mode{ModeDefault, ModeBypass} {
				for _, effect := range []Effect{Deny, Ask} {
					p := Policy{Mode: mode, Rules: []Rule{{Effect: effect, Tool: tool.Name, Pattern: pattern}}}
					v := p.check(tool, &Call{Dir: "/work"}, Scope{Paths: []string{file}}, nil)
					if v.effect != effect || v.reason == "needs approval" {
						t.Errorf("%s: %s %s on %s = %s (%s)", mode, effect, p.Rules[0], file, v.effect, v.reason)
					}
				}
			}
		}
	}
}

// The working directory is a path, not a pattern.
func TestMatchPathDirWithWildcards(t *testing.T) {
	for _, dir := range []string{"/work/[app]", "/work/a*b", "/work/what?", `/work/a\b`} {
		for _, pattern := range []string{".env", "./.env", "x/../.env"} {
			if !matchPath(pattern, dir+"/.env", dir) {
				t.Errorf("matchPath(%q) misses .env in %s", pattern, dir)
			}
		}
	}
	if matchPath("./.env", "/work/axb/.env", "/work/a*b") {
		t.Error("the directory matched as a wildcard")
	}
}

func TestSuggest(t *testing.T) {
	for _, tc := range []struct {
		sc   Scope
		want string
	}{
		{Scope{Commands: []string{"go test ./... -v"}}, "Bash(go test *)"},
		{Scope{Commands: []string{"ls"}}, "Bash(ls *)"},
		{Scope{Commands: []string{"touch a.txt"}}, "Bash(touch *)"},
		{Scope{Commands: []string{"git -C x status"}}, "Bash(git *)"},
		{Scope{Commands: []string{"  "}}, ""},
		{Scope{Commands: []string{"ls"}, Unsandboxed: true}, ""},
		{Scope{Commands: []string{"ls"}, Unclear: true}, ""},
		{Scope{Domains: []string{"go.dev"}}, "Bash(domain:go.dev)"},
		{Scope{Paths: []string{"/a/b/c.txt"}}, "Bash(//a/b/**)"},
		{Scope{}, "Bash"},
		{Scope{Commands: []string{"a", "b"}}, ""},
	} {
		if got := suggest("Bash", tc.sc); got != tc.want {
			t.Errorf("suggest(%+v) = %q, want %q", tc.sc, got, tc.want)
		}
	}
	if allInside([]string{"/a"}, "") {
		t.Error("empty dir")
	}
}

// Deny and ask rules follow the file system in ignoring case; allow rules
// do not get wider.
func TestPolicyCase(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "probe"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(dir, "PROBE"))
	folds := err == nil
	read, edit := ToolSpec{Name: "Read", ReadOnly: true}, ToolSpec{Name: "Edit", Edits: true}
	check := func(effect Effect, rule string, spec ToolSpec, mode Mode, name string) Effect {
		r, err := ParseRule(effect, rule)
		if err != nil {
			t.Fatal(err)
		}
		p := Policy{Mode: mode, Rules: []Rule{r}}
		return p.check(spec, &Call{Dir: dir}, Scope{Paths: []string{filepath.Join(dir, name)}}, nil).effect
	}
	for _, tc := range []struct {
		rule, name string
	}{
		{"Read(*.pem)", "Key.PEM"}, {"Read([a-c]x)", "BX"}, {"Read(**/k?y)", "sub/KEY"}, {"Read(//" + dir[1:] + "/A/**)", "a/b"},
	} {
		want := Allow
		if folds {
			want = Deny
		}
		if got := check(Deny, tc.rule, read, ModeBypass, tc.name); got != want {
			t.Errorf("deny %s on %s = %s, want %s", tc.rule, tc.name, got, want)
		}
		if folds {
			want = Ask
		}
		if got := check(Ask, tc.rule, read, ModeBypass, tc.name); got != want {
			t.Errorf("ask %s on %s = %s, want %s", tc.rule, tc.name, got, want)
		}
	}
	// A negated class matches as written, too.
	if check(Deny, "Read([^A]x)", read, ModeBypass, "ax") != Deny {
		t.Error("a negated class lost a match")
	}
	if got := check(Allow, "Edit(src/**)", edit, ModeDefault, "SRC/a.go"); got != Ask {
		t.Errorf("an allow rule covers another case: %s", got)
	}
	want := Allow
	if folds {
		want = Ask
	}
	if got := check(Allow, "Read(x)", edit, ModeAcceptEdits, ".GIT/config"); got != want {
		t.Errorf("edit of .GIT/config = %s, want %s", got, want)
	}
}

// A rule that could never match is an error that says what to write.
func TestParseRuleMistakes(t *testing.T) {
	for rule, hint := range map[string]string{
		"Read([.env)": "[", `Read(.env\)`: "\\", "Read({.env,x})": "Read(.env), Read(x)", "Edit(src/*.{ts,tsx})": "Edit(src/*.ts), Edit(src/*.tsx)", "Read(a{b)": "\\{",
		"Read( .env )": "Read(.env)", "Read(.env, secrets)": "Read(.env), Read(secrets)", "Grep(.env,secrets)": "Grep(.env), Grep(secrets)",
		`Read(".env")`: "Read(.env)", "Write('.env')": "Write(.env)", "Read(!.env)": "no exceptions", "Read(.env:*)": "Read(.env)",
		"Read(domain:go.dev)": "WebFetch", "WebFetch(go.dev)": "WebFetch(domain:go.dev)", "WebFetch(https://go.dev/x)": "WebFetch(domain:go.dev)",
		"WebFetch(domain:https://go.dev)": "WebFetch(domain:go.dev)", "WebFetch(domain:)": "domain:", "WebFetch(domain:*)": "WebFetch, without", "WebFetch(*)": "WebFetch, without",
		"Read(a,b.txt)": `Read(a\,b.txt)`, "Edit(app/{id}/**)": `Edit(app/\{id\}/**)`, `Read(a\,b,c)`: `Read(a\,b\,c)`, "WebFetch(domain:go.dev:80)": "host",
		"WebFetch(domain:a,b)": "host", "WebFetch(domain:a.*.b)": "host",
	} {
		for _, effect := range []Effect{Allow, Ask, Deny} {
			if _, err := ParseRule(effect, rule); err == nil || !strings.Contains(err.Error(), hint) {
				t.Errorf("%s: %v, want a hint at %q", rule, err, hint)
			}
		}
	}
	for _, rule := range []string{
		"Read", "Read()", "Read(app/[slug]/*.tsx)", `Read(a\{b\,c)`, `Read(\!x)`, "Read(**.env)", "Read(a b.txt)", "Read(//C:/x)", `Bash(echo {a,b}, "c" *)`, "Bash(go test:*)", "mine({a,b)", "*(.env)",
		"WebFetch(domain:*.go.dev)", "WebFetch(domain:127.0.0.1)", "WebFetch(domain:::1)", "WebFetch(domain:[::1])", "WebFetch(domain:b\u00fccher.example)", "mcp__x__*",
	} {
		if _, err := ParseRule(Deny, rule); err != nil {
			t.Errorf("%s: %v", rule, err)
		}
	}
}

// What an error says to write is itself accepted, and no rule for all calls.
func TestParseRuleAdvice(t *testing.T) {
	rules := regexp.MustCompile(`(?:Read|WebFetch)\((?:[^()\\]|\\.)*\)`)
	for p, want := range map[string]string{
		"a{b": `write Read(a\{b) if`, "a}b": `write Read(a\}b) if`, "x,{y": `write Read(x\,\{y) if`, "a{b,c": `write Read(a\{b\,c) if`,
		"app/{id}/x": `write Read(app/id/x), or Read(app/\{id\}/x) if`, ".env,": `write Read(.env), or Read(.env\,) if`, "a,a": "write Read(a), or",
		",": `write Read(\,) if`, "{}": `write Read(\{\}) if`, "{[,x}": `write "\" before`, "a{b[": `write "\" before`, "a{,b}": "Read(a), Read(ab), or",
		" {a ": "write it without", `""`: "write it without", `"[a"`: "write it without", " ": "write it without", ":*": "write a pattern without", "{a:*": "write a pattern without",
	} {
		_, err := ParseRule(Deny, "Read("+p+")")
		if err == nil {
			t.Errorf("Read(%s) is no error", p)
			continue
		}
		_, says, _ := strings.Cut(err.Error(), ": ") // "keel: rule ...: ..."
		says = strings.TrimPrefix(says, "rule Read("+p+"): ")
		if !strings.Contains(says, want) {
			t.Errorf("Read(%s): %s, want %s", p, says, want)
		}
		for _, r := range rules.FindAllString(says, -1) {
			if got, err := ParseRule(Deny, r); err != nil || got.Pattern == "" {
				t.Errorf("Read(%s): %s suggests %s: %v", p, says, r, err)
			}
		}
	}
	for _, s := range []string{"WebFetch({a,b})", "WebFetch(http://:80)", "WebFetch(domain:http://:80)", "WebFetch(domain:http://a_b,c)"} {
		_, err := ParseRule(Deny, s)
		if err == nil || !strings.Contains(err.Error(), "WebFetch(domain:go.dev), with the name") {
			t.Errorf("%s: %v", s, err)
		}
	}
}

// Deny and ask rules for Edit with a path cover all tools that edit.
func TestEditRulesCoverEdits(t *testing.T) {
	sc := func(p string) Scope { return Scope{Paths: []string{p}} }
	for _, tt := range []struct {
		rule   string
		effect Effect
		spec   ToolSpec
		path   string
		want   Effect
	}{
		{"Edit(vendor)", Deny, ToolSpec{Name: "Write", Edits: true}, "/work/vendor/a", Deny},
		{"Edit(vendor)", Deny, ToolSpec{Name: "apply_patch", Edits: true}, "/work/x/vendor/a", Deny},
		{"Edit(vendor)", Deny, ToolSpec{Name: "mine", Edits: true}, "/work/vendor", Deny},
		{"Edit(vendor)", Ask, ToolSpec{Name: "Write", Edits: true}, "/work/vendor/a", Ask},
		{"Edit(//**)", Deny, ToolSpec{Name: "Write", Edits: true}, "/etc/x", Deny},
		{"Edit(vendor)", Deny, ToolSpec{Name: "Write", Edits: true}, "/work/src/a", Allow},
		{"Edit(vendor)", Deny, ToolSpec{Name: "Read", ReadOnly: true}, "/work/vendor/a", Allow},
		{"Edit(vendor)", Deny, ToolSpec{Name: "other"}, "/work/vendor/a", Allow},
		{"Edit", Deny, ToolSpec{Name: "Write", Edits: true}, "/work/a", Allow},
		{"Write(vendor)", Deny, ToolSpec{Name: "Edit", Edits: true}, "/work/vendor/a", Allow},
		{"apply_patch(vendor)", Deny, ToolSpec{Name: "Write", Edits: true}, "/work/vendor/a", Allow},
	} {
		r, err := ParseRule(tt.effect, tt.rule)
		if err != nil {
			t.Fatal(err)
		}
		p := Policy{Mode: ModeBypass, Rules: []Rule{r}}
		if got := p.check(tt.spec, &Call{Dir: "/work"}, sc(tt.path), nil).effect; got != tt.want {
			t.Errorf("%s %s: %s of %s = %s, want %s", tt.effect, tt.rule, tt.spec.Name, tt.path, got, tt.want)
		}
	}
	// An allow rule is for one tool.
	p := Policy{Rules: []Rule{{Effect: Allow, Tool: "Edit", Pattern: "src/**"}}}
	if got := p.check(ToolSpec{Name: "Write", Edits: true}, &Call{Dir: "/work"}, sc("/work/src/a"), nil).effect; got != Ask {
		t.Errorf("Write with Edit allowed = %s", got)
	}
}

// TestAliases: the working directory /w is a link to /work in a place that
// keel cannot look at. The names there restrict a call, and allow none.
func TestAliases(t *testing.T) {
	read, edit := ToolSpec{Name: "Read", ReadOnly: true}, ToolSpec{Name: "Edit", Edits: true}
	at := func(rest string) Scope {
		sc := Scope{Paths: []string{"/w/" + rest}, Aliases: []string{"/work/" + rest}}
		sc.Reads = sc.all()
		return sc
	}
	for _, tt := range []struct {
		mode   Mode
		effect Effect
		rule   string
		spec   ToolSpec
		sc     Scope
		want   Effect
	}{
		{ModeBypass, Deny, "Read(//work/.env)", read, at(".env"), Deny},
		{ModeBypass, Deny, "Read(//work/.env)", edit, at(".env"), Deny},
		{ModeBypass, Deny, "Edit(//work/secrets)", edit, at("secrets/a"), Deny},
		{ModeBypass, Deny, "Edit(//work/secrets)", ToolSpec{Name: "Write", Edits: true}, at("secrets/a"), Deny},
		{ModeBypass, Ask, "Read(//work/.env)", read, at(".env"), Ask},
		{ModeBypass, Ask, "Edit(//work/.env)", edit, at(".env"), Ask},
		{ModeDontAsk, Deny, "Read(//work/.env)", read, at(".env"), Deny},
		{ModeBypass, Deny, "Read(/.env)", read, at(".env"), Deny},
		// Work in the directory goes on without anybody to ask.
		{ModeDontAsk, Deny, "Read(//work/.env)", read, at("a"), Allow},
		{ModeDontAsk, Allow, "Edit(src/**)", edit, at("src/a"), Allow},
		{ModeAcceptEdits, Deny, "Edit(//work/.env)", edit, at("a"), Allow},
		{ModeDefault, Deny, "Read(//work/.env)", read, at("a"), Allow},
		// Nothing is allowed because of an alias.
		{ModeDontAsk, Allow, "Edit(//work/**)", edit, at("a"), Deny},
		{ModeDefault, Allow, "Edit(//work/**)", edit, at("a"), Ask},
		{ModeAcceptEdits, Allow, "Read", edit, Scope{Paths: []string{"/elsewhere/a"}, Aliases: []string{"/w/a"}}, Ask},
		{ModeDefault, Allow, "Edit", read, Scope{Paths: []string{"/elsewhere/a"}, Aliases: []string{"/w/a"}}, Ask},
		{ModeAcceptEdits, Allow, "Read", edit, Scope{Paths: []string{"/w/hooks/a"}, Aliases: []string{"/work/.git/hooks/a"}}, Ask},
	} {
		r, err := ParseRule(tt.effect, tt.rule)
		if err != nil {
			t.Fatal(err)
		}
		p := Policy{Mode: tt.mode, Rules: []Rule{r}}
		if got := p.check(tt.spec, &Call{Dir: "/w"}, tt.sc, nil); got.effect != tt.want {
			t.Errorf("%s with %s %s: %s of %v = %s (%s), want %s", tt.mode, tt.effect, tt.rule, tt.spec.Name, tt.sc.Paths, got.effect, got.reason, tt.want)
		}
	}
}

// TestAliasesOnlyRestrict compares calls with and without aliases: with them
// none is decided more freely.
func TestAliasesOnlyRestrict(t *testing.T) {
	strict := map[Effect]int{Allow: 0, Ask: 1, Deny: 2}
	paths := []string{"/w/a", "/work/a", "/w/.git/a", "/work/src/b", "/etc/c"}
	n := 0
	for _, mode := range []Mode{ModeDefault, ModeAcceptEdits, ModePlan, ModeDontAsk, ModeBypass} {
		for _, spec := range []ToolSpec{{Name: "Read", ReadOnly: true}, {Name: "Edit", Edits: true}, {Name: "other"}} {
			for _, rule := range []string{"Read(//work/**)", "Read(a)", "Read", "Edit(//work/**)", "Edit(src/**)", "Edit(//w/**)", "other", "other(//work/**)"} {
				for _, effect := range []Effect{Allow, Ask, Deny} {
					r, err := ParseRule(effect, rule)
					if err != nil {
						t.Fatal(err)
					}
					p := Policy{Mode: mode, Rules: []Rule{r}}
					for _, sc := range []Scope{{}, {Paths: paths[:1]}, {Paths: paths[1:2]}, {Paths: paths[4:]}, {Paths: paths[:1], Safe: true}, {Commands: []string{"ls"}}, {Domains: []string{"example.com"}}} {
						was := p.check(spec, &Call{Dir: "/w"}, sc, nil)
						for _, alias := range paths {
							sc.Aliases = []string{alias}
							if is := p.check(spec, &Call{Dir: "/w"}, sc, nil); strict[is.effect] < strict[was.effect] {
								t.Errorf("%s with %s %s: %s of %+v went from %s to %s", mode, effect, rule, spec.Name, sc, was.effect, is.effect)
							}
							n++
						}
					}
				}
			}
		}
	}
	if n < 10_000 {
		t.Errorf("only %d cases", n)
	}
}

// The rule offered for a call covers it, whatever its path contains.
func TestSuggestCovers(t *testing.T) {
	for _, dir := range []string{"/w/app/[slug]", "/w/{a,b}", "/w/ a, b ", `/w/"q"`, "/w/a*?", "/w/!x", "/w/b\u00e9:*"} {
		sc := Scope{Paths: []string{dir + "/f"}}
		s := suggest("Edit", sc)
		r, err := ParseRule(Allow, s)
		if err != nil {
			t.Errorf("%s: %v", s, err)
		} else if !r.match("Edit", sc, "/elsewhere") || r.match("Edit", Scope{Paths: []string{"/w/other/f"}}, "/elsewhere") {
			t.Errorf("%s does not cover %s alone", s, sc.Paths)
		}
	}
}

// What the error for a comma or brace says to write for a name that has it
// matches that name.
func TestRuleWithCommasAndBraces(t *testing.T) {
	for pattern, file := range map[string]string{"a,b.txt": "/work/a,b.txt", "app/{id}/**": "/work/app/{id}/x", `{x,y}\*`: "/work/{x,y}*"} {
		_, err := ParseRule(Deny, "Edit("+pattern+")")
		_, rule, ok := strings.Cut(fmt.Sprint(err), ", or ")
		rule, _, cut := strings.Cut(rule, " if the name")
		if !ok || !cut {
			t.Fatalf("%s: %v", pattern, err)
		}
		for _, effect := range []Effect{Allow, Deny} {
			r, err := ParseRule(effect, rule)
			if err != nil {
				t.Fatal(err)
			}
			p := Policy{Mode: ModeDefault, Rules: []Rule{r}}
			if got := p.check(ToolSpec{Name: "Edit", Edits: true}, &Call{Dir: "/work"}, Scope{Paths: []string{file}}, nil).effect; got != effect {
				t.Errorf("%s %s: %s for %s", effect, rule, got, file)
			}
		}
	}
}

// Domains compare in the form connections use.
func TestMatchDomain(t *testing.T) {
	for _, tc := range []struct {
		pattern, host string
		want          bool
	}{
		{"go.dev", "GO.dev.", true}, {"go.dev.", "go.dev", true}, {"*.go.dev", "pkg.go.dev.", true}, {"*.go.dev", "go.dev", true}, {"go.dev", "ago.dev", false},
		{"b\u00fccher.example", "xn--bcher-kva.example", true}, {"*.b\u00fccher.example", "a.xn--bcher-kva.example", true},
		{"xn--bcher-kva.example", "BU\u0308CHER.example", true}, {"127.0.0.1", "\uff11\uff12\uff17.0.0.1", true},
		{"[::1]", "::1", true}, {"::1", "0:0::1", true}, {"2606:4700::1111", "2606:4700:0::1111", true}, {"[2606:4700:0:0::1111]", "2606:4700::1111", true},
		{"1.1.1.1", "::ffff:1.1.1.1", true}, {"::ffff:101:101", "1.1.1.1", true}, {"fe80::1", "fe80::1%25en0", true}, {"::1", "::2", false}, {"*.1.1.1", "1.1.1.1", true},
	} {
		if got := matchDomain(tc.pattern, tc.host); got != tc.want {
			t.Errorf("matchDomain(%q, %q) = %v", tc.pattern, tc.host, got)
		}
	}
}

// Naming a directory in an allow rule does not allow what is in it.
func TestPolicyDirectory(t *testing.T) {
	edit := ToolSpec{Name: "Edit", Edits: true}
	for _, tc := range []struct {
		rule, path string
		covers     Effect // by a deny or ask rule; "" for not
		allows     bool
	}{
		{"Edit(src)", "/work/src/a.go", Deny, false},
		{"Edit(src)", "/work/x/src/y/a.go", Deny, false},
		{"Edit(src)", "/work/src", Deny, true},
		{"Edit(./src)", "/work/x/src/a.go", "", false},
		{"Edit(src/*)", "/work/src/a.go", Deny, true},
		{"Edit(src/*)", "/work/src/x/a.go", Deny, false},
		{"Edit(src/*.go)", "/work/src/x/a.go", "", false},
		{"Edit(src/**)", "/work/src/x/a.go", Deny, true},
		{"Edit(src/)", "/work/src/x/a.go", Deny, true},
		{"Edit(src)", "/work/srcs/a.go", "", false},
		{"Edit(//work/src)", "/work/src/x/a.go", Deny, false},
		{"Edit(//work)", "/work/src/x/a.go", Deny, false},
		{"Edit(work)", "/work/src/x/a.go", "", false},
		{"Edit(../lib)", "/lib/x/a.go", Deny, false},
	} {
		for _, effect := range []Effect{Deny, Ask, Allow} {
			r, err := ParseRule(effect, tc.rule)
			if err != nil {
				t.Fatal(err)
			}
			p := Policy{Mode: ModeBypass, Rules: []Rule{r}}
			want := Allow
			if tc.covers != "" {
				want = effect
			}
			if effect == Allow {
				p.Mode = ModeDefault
				if !tc.allows {
					want = Ask
				}
			}
			if got := p.check(edit, &Call{Dir: "/work"}, Scope{Paths: []string{tc.path}}, nil).effect; got != want {
				t.Errorf("%s rule %s on %s: %s, want %s", effect, tc.rule, tc.path, got, want)
			}
		}
	}
}

// Deny and ask rules for Read cover the paths of other read-only tools, not
// those of tools that write, nor commands.
func TestPolicyReadCoversReaders(t *testing.T) {
	p := Policy{Mode: ModeBypass, Rules: []Rule{{Effect: Deny, Tool: "Read", Pattern: ".env"}, {Effect: Deny, Tool: "Read", Pattern: "domain:x"}}}
	env := Scope{Paths: []string{"/work/.env"}}
	for _, tc := range []struct {
		spec ToolSpec
		sc   Scope
		want Effect
	}{
		{ToolSpec{Name: "Outline", ReadOnly: true}, env, Deny},
		{ToolSpec{Name: "Write", Edits: true}, env, Allow},
		{ToolSpec{Name: "Bash"}, Scope{Commands: []string{"cat .env"}, Safe: true}, Allow},
	} {
		if got := p.check(tc.spec, &Call{Dir: "/work"}, tc.sc, nil).effect; got != tc.want {
			t.Errorf("%s: %s, want %s", tc.spec.Name, got, tc.want)
		}
	}
	p.Rules[0].Effect = Ask
	if got := p.check(ToolSpec{Name: "Outline", ReadOnly: true}, &Call{Dir: "/work"}, env, nil).effect; got != Ask {
		t.Errorf("an ask rule: %s", got)
	}
	if got := p.check(ToolSpec{Name: "Write", Edits: true}, &Call{Dir: "/work"}, env, nil).effect; got != Allow {
		t.Errorf("an ask rule for Read on Write: %s", got)
	}
	if p.ReadDenied("/work") != nil {
		t.Error("an ask rule denies")
	}
	p.Rules[0].Effect = Deny
	if f := p.ReadDenied("/work"); !f("/work/a/.env") || f("/work/a/env") {
		t.Error("ReadDenied")
	}
	p.Rules = []Rule{{Effect: Deny, Tool: "Read"}, {Effect: Allow, Tool: "Read", Pattern: "x"}}
	if p.ReadDenied("/work") != nil {
		t.Error("a function without a rule for files")
	}
}

// globRecursive is the plain definition of what [globSegs] matches.
func globRecursive(pat, name []string, prefix bool) bool {
	switch {
	case len(pat) == 0:
		return len(name) == 0 || prefix
	case pat[0] == "**":
		if len(pat) == 1 || globRecursive(pat[1:], name, prefix) {
			return true
		}
		return len(name) > 0 && globRecursive(pat, name[1:], prefix)
	}
	return len(name) > 0 && matchSeg(pat[0], name[0], 0) && globRecursive(pat[1:], name[1:], prefix)
}

func TestGlobSegs(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(from []string, n int) []string {
		out := make([]string, r.IntN(n+1))
		for i := range out {
			out[i] = from[r.IntN(len(from))]
		}
		return out
	}
	matched := 0
	for range 200000 {
		pat, name, prefix := pick([]string{"**", "**", "a", "b", "*", "a*"}, 7), pick([]string{"a", "b", "ab"}, 8), r.IntN(2) == 0
		want := globRecursive(pat, name, prefix)
		if got := globSegs(pat, name, 0, prefix, matchSeg); got != want {
			t.Fatalf("%q on %q, prefix %v: %v, want %v", pat, name, prefix, got, want)
		}
		if want {
			matched++
		}
	}
	if matched < 1000 {
		t.Errorf("only %d matched", matched)
	}
	start := time.Now()
	if Glob(strings.Repeat("**/a/", 40)+"b", strings.Repeat("a/", 200)+"c") {
		t.Error("matched")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}
