package keel

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/luminyra/keel/internal/fspath"
	"github.com/luminyra/keel/internal/hostname"
	"github.com/luminyra/keel/internal/shell"
)

// Mode is a permission mode: how much the agent may do without asking.
type Mode string

// The permission modes.
const (
	// ModeDefault asks before anything that is not read-only inside the
	// working directory or allowed by a rule.
	ModeDefault Mode = "default"
	// ModeAcceptEdits also allows file edits inside the working directory,
	// except in .git and .keel directories.
	ModeAcceptEdits Mode = "acceptEdits"
	// ModePlan allows only read-only tools and denies the rest.
	ModePlan Mode = "plan"
	// ModeDontAsk denies whatever would need asking. For unattended runs.
	ModeDontAsk Mode = "dontAsk"
	// ModeBypass allows everything that no deny rule forbids. Use it only
	// inside a sandbox, container or virtual machine.
	ModeBypass Mode = "bypassPermissions"
)

// ParseMode checks a mode name.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(s); m {
	case ModeDefault, ModeAcceptEdits, ModePlan, ModeDontAsk, ModeBypass:
		return m, nil
	case "":
		return ModeDefault, nil
	}
	return "", fmt.Errorf("keel: unknown permission mode %q", s)
}

// Effect is what a matching [Rule] does.
type Effect string

// The rule effects. When several rules match a call, deny beats ask and
// ask beats allow, however specific the rules are.
const (
	Allow Effect = "allow"
	Ask   Effect = "ask"
	Deny  Effect = "deny"
)

// Rule is a permission rule in the notation of Claude Code settings:
// a tool name, optionally with a pattern in parentheses.
//
//	Bash                every call of Bash
//	Bash(go test *)     shell commands starting with "go test"
//	Edit(src/**)        files under src/ in the working directory
//	Read(~/.ssh/**)     files under the home directory's .ssh
//	Read(//etc/**)      files under the absolute path /etc
//	WebFetch(domain:example.com)
//	mcp__github__*      every tool of the MCP server "github"
//
// A command pattern matches a simple command; "*" matches any text and a
// trailing " *" also matches the bare command. A shell line made of several
// commands is allowed only when each of them is, and denied when any is.
// Allow rules go by a command as written. Deny and ask rules also see it as
// the shell does: without quotes and leading assignments, and by the name of
// a program given with its path, and look behind commands such as env, xargs
// and sudo. They do not see commands in the arguments of other programs, as in
// sh -c "...", nor the value of a variable or the output of a substitution
// among the arguments. Where a brace expansion such as git {push,x} may be a
// command that such a rule matches, the call asks for approval.
// A path pattern is a gitignore-style glob: relative to the working
// directory, with or without a leading "/" or "./", "~/" for the home
// directory, "//" for the file system root. A trailing "/" covers what is
// beneath a directory. A deny or ask rule that matches a directory covers
// everything in it, as in gitignore; an allow rule only what its pattern
// matches: Edit(src) denies all of src, but to allow it takes Edit(src/**).
//
// A deny or ask rule for Read also covers every other read-only tool that
// reports paths: Grep and Glob leave out the files it matches unless they
// were approved. It also covers the change of an existing file, see
// [Scope.Reads]. In the same way, a deny or ask rule for Edit with a path
// covers every tool with [ToolSpec.Edits], such as Write and apply_patch.
// Without a path, and in allow rules, Read and Edit are those tools alone.
//
// Deny and ask rules ignore case where the file system does; allow rules
// never do. Path rules do not cover Bash, whose commands are not searched for file names: what
// commands may read is up to the sandbox, see DenyRead of sandbox.Policy.
type Rule struct {
	Effect  Effect
	Tool    string
	Pattern string
}

// ParseRule parses a rule such as "Bash(go test *)" with the given effect.
// It fails for a pattern of a file tool or of WebFetch that cannot match
// anything, such as Read({.env,x}) or WebFetch(go.dev), and says what to
// write. "\\" before a character takes it as it is.
func ParseRule(effect Effect, s string) (Rule, error) {
	s = strings.TrimSpace(s)
	r := Rule{Effect: effect, Tool: s}
	if i := strings.IndexByte(s, '('); i >= 0 {
		if !strings.HasSuffix(s, ")") {
			return Rule{}, fmt.Errorf("keel: rule %q: missing closing parenthesis", s)
		}
		r.Tool, r.Pattern = s[:i], s[i+1:len(s)-1]
	}
	if r.Tool == "" {
		return Rule{}, fmt.Errorf("keel: rule %q: no tool name", s)
	}
	switch effect {
	case Allow, Ask, Deny:
	default:
		return Rule{}, fmt.Errorf("keel: rule %q: unknown effect %q", s, effect)
	}
	if err := r.check(); err != nil {
		return Rule{}, fmt.Errorf("keel: rule %s: %w", s, err)
	}
	return r, nil
}

// String returns the rule in the notation [ParseRule] reads.
func (r Rule) String() string {
	if r.Pattern == "" {
		return r.Tool
	}
	return r.Tool + "(" + r.Pattern + ")"
}

func (r Rule) matchTool(name string) bool {
	if r.Tool == name {
		return true
	}
	if prefix, ok := strings.CutSuffix(r.Tool, "*"); ok {
		return strings.HasPrefix(name, prefix)
	}
	return false
}

// match reports whether the rule covers the call, or any of its commands,
// paths or domains.
func (r Rule) match(name string, sc Scope, dir string) bool {
	if !r.matchTool(name) {
		return false
	}
	if r.Pattern == "" {
		return true
	}
	if domain, ok := strings.CutPrefix(r.Pattern, "domain:"); ok {
		return slices.ContainsFunc(sc.Domains, func(d string) bool { return matchDomain(domain, d) })
	}
	switch {
	case len(sc.Commands) > 0:
		return slices.ContainsFunc(sc.Commands, func(c string) bool { return matchCommand(r.Pattern, c) })
	case len(sc.Paths) > 0:
		return slices.ContainsFunc(sc.Paths, func(p string) bool { return matchPath(r.Pattern, p, dir) })
	}
	return false
}

func matchDomain(pattern, host string) bool {
	host = hostname.Same(host)
	if hostname.Same(pattern) == host {
		return true
	}
	name, below := strings.CutPrefix(pattern, "*.")
	name = hostname.Same(name)
	return below && (host == name || strings.HasSuffix(host, "."+name))
}

// matchCommand matches a command against a pattern where "*" matches any
// text. "go test *" (or the legacy "go test:*") also matches "go test".
func matchCommand(pattern, cmd string) bool {
	cmd = strings.Join(strings.Fields(cmd), " ")
	pattern = legacy(pattern)
	if p, ok := strings.CutSuffix(pattern, " *"); ok && cmd == strings.TrimSpace(p) {
		return true
	}
	return wildcard(pattern, cmd)
}

// legacy turns "go test:*" into "go test *".
func legacy(pattern string) string {
	if p, ok := strings.CutSuffix(pattern, ":*"); ok {
		return p + " *"
	}
	return pattern
}

// wildcard matches s against a pattern in which "*" matches any text,
// including none.
func wildcard(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

// matchPath matches an absolute, clean path against a gitignore-style
// pattern, exactly as spelled.
func matchPath(pattern, p, dir string) bool {
	base, rest, ok := splitPattern(pattern, dir)
	return ok && Glob(joinPattern(base, rest), filepath.ToSlash(p))
}

var globEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// plain escapes what ParseRule or a pattern would not take as it is.
var plain = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `{`, `\{`, `}`, `\}`, `,`, `\,`)

// literal returns a pattern that matches the directory itself, whatever
// characters its name has.
func literal(dir string) string { return globEscaper.Replace(filepath.ToSlash(dir)) }

// Glob reports whether name matches a slash-separated pattern where "*"
// matches within one segment, "**" matches any number of segments, and a
// trailing "/" or "/**" also matches everything beneath a directory.
func Glob(pattern, name string) bool {
	pattern = strings.TrimSuffix(pattern, "/")
	return globPath(strings.Split(pattern, "/"), strings.Split(name, "/"), matchSeg)
}

// matchSeg matches the i-th segment of a path.
func matchSeg(pat, name string, _ int) bool {
	ok, _ := path.Match(pat, name)
	return ok
}

// globPath is [Glob] on split paths, with match for the single segments.
func globPath(pat, name []string, match func(pat, name string, i int) bool) bool {
	if n := len(pat) - 1; n > 0 && pat[n] == "**" && globSegs(pat[:n], name, 0, true, match) {
		return true
	}
	return globSegs(pat, name, 0, false, match)
}

// globSegs matches path segments from the i-th name on; prefix reports a
// match when the pattern is used up before the name, so that a directory
// covers its contents.
func globSegs(pat, name []string, i int, prefix bool, match func(pat, name string, i int) bool) bool {
	// Only the last "**" ever has to take in more: what matched before it
	// did so as early as possible.
	p, star, from := 0, -1, 0
	for {
		switch {
		case p == len(pat):
			if prefix || i == len(name) {
				return true
			}
		case pat[p] == "**":
			if p == len(pat)-1 {
				return true
			}
			star, from = p, i
			p++
			continue
		case i < len(name) && match(pat[p], name[i], i):
			p, i = p+1, i+1
			continue
		}
		if star < 0 || from >= len(name) {
			return false
		}
		from++
		p, i = star+1, from
	}
}

// Policy decides which tool calls run, which are denied and which need a
// person's approval.
type Policy struct {
	Mode  Mode
	Rules []Rule
	// Approver is asked about calls that need approval. Nil denies them.
	Approver Approver
}

// Approver decides tool calls that need a person's approval.
type Approver interface {
	// Approve returns the decision about req. An interactive approver
	// asks and waits. A service that cannot wait returns [ErrPending]:
	// the run then stops with status waiting, the request stays in the
	// session, and [Session.Resolve] answers it later, even in another
	// process.
	Approve(ctx context.Context, req ApprovalRequest) (Decision, error)
}

// ApproverFunc adapts a function to [Approver].
type ApproverFunc func(ctx context.Context, req ApprovalRequest) (Decision, error)

// Approve calls f.
func (f ApproverFunc) Approve(ctx context.Context, req ApprovalRequest) (Decision, error) {
	return f(ctx, req)
}

// ErrPending is returned by an [Approver] that will decide later.
var ErrPending = errors.New("keel: approval pending")

// ApprovalRequest asks for a decision about one tool call.
type ApprovalRequest struct {
	Session string
	Call    *Call
	Spec    ToolSpec
	// Scope is what the call touches. An approver that shows its Paths should
	// show its Aliases too: the reason to ask may be one of them.
	Scope Scope
	// Reason says why approval is needed, such as the rule that matched.
	Reason string
	// Suggest is a rule that would allow calls like this one, offered as
	// "always allow".
	Suggest string
}

// Approval is a tool call waiting for a decision, as stored in the session.
type Approval struct {
	ID     string         `json:"id"`
	CallID string         `json:"call_id"`
	Tool   string         `json:"tool"`
	Args   jsontext.Value `json:"args,omitzero"`
	// Paths are the Paths and Aliases of the call's [Scope], among them
	// where symbolic links lead. If they lead elsewhere when the call runs,
	// the approval is void and the policy decides anew.
	Paths   []string `json:"paths,omitzero"`
	Reason  string   `json:"reason,omitzero"`
	Suggest string   `json:"suggest,omitzero"`
}

// Decision answers an approval request.
type Decision struct {
	// ID is the approval this answers, when stored in a session.
	ID    string `json:"id,omitzero"`
	Allow bool   `json:"allow"`
	// Reason is shown to the model when the call is denied, so it can do
	// something else.
	Reason string `json:"reason,omitzero"`
	// Always adds the request's suggested rule as an allow rule for the
	// rest of the session.
	Always bool `json:"always,omitzero"`
	// By names who decided, for the log.
	By string `json:"by,omitzero"`
}

// verdict is the outcome of the policy before asking anyone.
type verdict struct {
	effect Effect
	reason string
}

// check applies rules and mode to a call. Hooks ran before it. The call's
// Aliases can make the verdict stricter, and never more lenient.
func (p *Policy) check(spec ToolSpec, call *Call, sc Scope, extra []Rule) verdict {
	rules := append(p.Rules[:len(p.Rules):len(p.Rules)], extra...)
	known := sc
	var open []string
	known.Commands, open = spelled(sc.Commands)
	v := p.decide(spec, call, sc, known, open, rules)
	if len(sc.Aliases) > 0 {
		known.Paths = sc.all()
		if strict := p.decide(spec, call, sc, known, open, rules); v.effect == Allow || strict.effect == Deny {
			v = strict
		}
	}
	return v
}

// wrappers are commands that run the one in their arguments.
var wrappers = map[string]bool{
	"command": true, "builtin": true, "exec": true, "env": true, "nohup": true, "nice": true, "timeout": true,
	"setsid": true, "stdbuf": true, "time": true, "xargs": true, "sudo": true, "doas": true,
}

// maxSpelled is about how much text spelled returns for the arguments of
// wrappers beyond the first ones.
const maxSpelled = 256 << 10

// spelled returns commands and the other ways to spell them that deny and ask
// rules cover. For those with a brace expansion, open has the text before it.
// If out does not have all, open has an empty text, which may be any command.
func spelled(commands []string) (out, open []string) {
	out = slices.Clone(commands)
	size := 0
	add := func(list, words []string) []string {
		list = append(list, strings.Join(words, " "))
		if name := path.Base(words[0]); name != words[0] {
			list = append(list, strings.Join(append([]string{name}, words[1:]...), " "))
		}
		return list
	}
	for _, c := range commands {
		l, err := shell.Parse(c)
		if err != nil || len(l.Commands) == 0 || len(l.Commands[0].Words) == 0 {
			continue
		}
		// The others are those of substitutions, which are listed already.
		words, braces := l.Commands[0].Words, l.Commands[0].Braces
		for n := 0; ; n++ {
			out = add(out, words)
			size += len(out[len(out)-1])
			if i := slices.IndexFunc(braces, func(b int) bool { return b >= 0 }); i >= 0 {
				open = add(open, append(slices.Clone(words[:i]), words[i][:braces[i]]))
			}
			// Which argument is the command depends on the options before.
			if n == 0 && !wrappers[path.Base(words[0])] || len(words) == 1 {
				break
			}
			if n >= 16 && size > maxSpelled {
				open = append(open, "")
				break
			}
			words, braces = words[1:], braces[1:]
		}
	}
	return out, open
}

// mayMatch reports whether the pattern matches a command that starts with
// the text start.
func mayMatch(pattern, start string) bool {
	pattern, _, _ = strings.Cut(legacy(pattern), "*")
	return strings.HasPrefix(pattern, start) || strings.HasPrefix(start, pattern)
}

// decide is check for the paths of known in all that restricts a call, and
// those of sc in what allows it. Commands that start as one of open may be
// among those of known.
func (p *Policy) decide(spec ToolSpec, call *Call, sc, known Scope, open []string, rules []Rule) verdict {
	for _, r := range rules {
		if r.Effect == Deny && r.match(spec.Name, known, call.Dir) {
			return verdict{Deny, "denied by rule " + r.String()}
		}
	}
	if r, ok := pathRulesFor(rules, Deny, spec, call, known).find(known.Paths...); ok {
		return verdict{Deny, "denied by rule " + r.String()}
	}
	if r, ok := newPathRules(rules, "Read", "", call.Dir, Deny).find(sc.Reads...); ok {
		return verdict{Deny, "denied by rule " + r.String()}
	}
	mode := p.Mode
	if mode == "" {
		mode = ModeDefault
	}
	if sc.Unsandboxed {
		if mode == ModePlan || mode == ModeDontAsk {
			return verdict{Deny, "running outside the sandbox needs approval, and the agent runs without asking"}
		}
		return verdict{Ask, "wants to run outside the sandbox"}
	}
	for _, r := range rules {
		if r.Effect == Ask && r.match(spec.Name, known, call.Dir) {
			return verdict{Ask, "rule " + r.String() + " asks for approval"}
		}
	}
	if r, ok := pathRulesFor(rules, Ask, spec, call, known).find(known.Paths...); ok {
		return verdict{Ask, "rule " + r.String() + " asks for approval"}
	}
	if r, ok := newPathRules(rules, "Read", "", call.Dir, Ask).find(sc.Reads...); ok {
		return verdict{Ask, "rule " + r.String() + " asks for approval"}
	}
	if sc.Unclear || len(open) > 0 {
		may := func(r Rule) bool {
			return sc.Unclear || slices.ContainsFunc(open, func(s string) bool { return mayMatch(r.Pattern, s) })
		}
		for _, r := range rules {
			if r.Effect != Allow && r.Pattern != "" && r.matchTool(spec.Name) && may(r) {
				if mode == ModePlan || mode == ModeDontAsk {
					return verdict{Deny, "the command has syntax that rule " + r.String() + " cannot be checked against; write it in a simpler way"}
				}
				return verdict{Ask, "the command has syntax that rule " + r.String() + " cannot be checked against"}
			}
		}
	}
	inside := len(sc.Paths) > 0 && allInside(sc.Paths, call.Dir)
	if spec.Edits && mode != ModeBypass && slices.ContainsFunc(known.Paths, protected) {
		// Hooks, git configuration and keel's project configuration run
		// programs or grant permissions later; neither the accept-edits
		// mode nor allow rules cover editing them.
		if mode == ModePlan || mode == ModeDontAsk {
			return verdict{Deny, "edits to .git and .keel directories need approval, and the agent runs without asking"}
		}
		return verdict{Ask, "edits a .git or .keel directory"}
	}
	switch mode {
	case ModeBypass:
		return verdict{Allow, ""}
	case ModePlan:
		if spec.ReadOnly || sc.Safe && !sc.Unclear {
			return verdict{Allow, ""}
		}
		return verdict{Deny, "plan mode allows only read-only tools; present the plan instead"}
	case ModeAcceptEdits:
		if spec.Edits && inside {
			return verdict{Allow, ""}
		}
	}
	if allowed(rules, spec.Name, sc, call.Dir) {
		return verdict{Allow, ""}
	}
	if sc.Safe && !sc.Unclear || (spec.ReadOnly && (inside || len(sc.Paths) == 0 && len(sc.Domains) == 0)) {
		return verdict{Allow, ""}
	}
	if mode == ModeDontAsk {
		return verdict{Deny, "this call needs approval and the agent runs without asking"}
	}
	return verdict{Ask, "needs approval"}
}

// pathRulesFor returns the deny or ask rules for the paths of a call. Rules
// for Read cover everything that only reads, and rules for Edit everything
// that edits. A tool that reports commands is matched by those alone.
func pathRulesFor(rules []Rule, effect Effect, spec ToolSpec, call *Call, sc Scope) *pathRules {
	if len(sc.Commands) > 0 || len(sc.Paths) == 0 {
		return nil
	}
	as := ""
	switch {
	case spec.ReadOnly:
		as = "Read"
	case spec.Edits:
		as = "Edit"
	}
	return newPathRules(rules, spec.Name, as, call.Dir, effect)
}

// allowed reports whether allow rules cover the call: the tool as a whole,
// or each of its commands, paths and domains by some rule.
func allowed(rules []Rule, name string, sc Scope, dir string) bool {
	var allows []Rule
	for _, r := range rules {
		if r.Effect == Allow && r.matchTool(name) {
			if r.Pattern == "" {
				return true
			}
			allows = append(allows, r)
		}
	}
	if len(allows) == 0 || sc.Unclear {
		return false
	}
	covered := func(one Scope) bool {
		return slices.ContainsFunc(allows, func(r Rule) bool { return r.match(name, one, dir) })
	}
	items := 0
	for _, c := range sc.Commands {
		items++
		if !covered(Scope{Commands: []string{c}}) {
			return false
		}
	}
	if len(sc.Commands) == 0 {
		for _, p := range sc.Paths {
			items++
			if !covered(Scope{Paths: []string{p}}) {
				return false
			}
		}
	}
	for _, d := range sc.Domains {
		items++
		if !covered(Scope{Domains: []string{d}}) {
			return false
		}
	}
	return items > 0
}

// protected reports whether a path is in a .git or .keel directory, also
// under another spelling where the file system ignores case.
func protected(p string) bool {
	p = filepath.ToSlash(p)
	start := 0
	for seg := range strings.SplitSeq(p, "/") {
		if seg == ".git" || seg == ".keel" {
			return true
		}
		if f := fspath.Fold(seg); (f == ".git" || f == ".keel") && fspath.IgnoresCase(filepath.FromSlash(p[:max(start, 1)]), seg) {
			return true
		}
		start += len(seg) + 1
	}
	return false
}

func allInside(paths []string, dir string) bool {
	if dir == "" {
		return false
	}
	for _, p := range paths {
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return false
		}
	}
	return true
}

// subcommands are commands whose second word is a subcommand that rules
// should keep, such as "git status" or "npm run".
var subcommands = map[string]bool{
	"git": true, "go": true, "npm": true, "pnpm": true, "yarn": true, "bun": true, "npx": true, "cargo": true,
	"docker": true, "kubectl": true, "make": true, "pip": true, "uv": true, "gh": true, "mise": true, "brew": true,
	"dotnet": true, "mvn": true, "gradle": true, "terraform": true, "helm": true, "deno": true, "poetry": true,
}

func isWord(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == ':') || s[0] == '-' {
			return false
		}
	}
	return s != ""
}

// suggest proposes a rule that would allow calls like this one.
func suggest(name string, sc Scope) string {
	switch {
	case sc.Unsandboxed, sc.Unclear:
		return ""
	case len(sc.Commands) == 1:
		f := strings.Fields(sc.Commands[0])
		if len(f) == 0 {
			return ""
		}
		// "go test ./..." suggests "go test *"; "touch a.txt" suggests
		// "touch *".
		n := 1
		if len(f) > 1 && subcommands[f[0]] && isWord(f[1]) {
			n = 2
		}
		return name + "(" + strings.Join(f[:n], " ") + " *)"
	case len(sc.Domains) == 1:
		return name + "(domain:" + sc.Domains[0] + ")"
	case len(sc.Paths) == 1:
		return name + "(//" + strings.TrimPrefix(plain.Replace(filepath.ToSlash(filepath.Dir(sc.Paths[0]))), "/") + "/**)"
	case len(sc.Commands) == 0 && len(sc.Paths) == 0 && len(sc.Domains) == 0:
		return name
	}
	return ""
}
