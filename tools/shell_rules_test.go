package tools

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

// shOutcome runs one Bash call in a session without an approver and reports
// whether the call ran. echo stands for a command with effects: whether it
// needs approval is up to the rules.
func shOutcome(t *testing.T, mode keel.Mode, line string, rules ...keel.Rule) (ran bool) {
	t.Helper()
	args, err := json.Marshal(map[string]string{"command": line})
	if err != nil {
		t.Fatal(err)
	}
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Bash", string(args))}},
		keeltest.Reply{Text: "done"},
	)
	dir := t.TempDir()
	agent := &keel.Agent{Model: m, Tools: []keel.Tool{Bash(BashOptions{Dir: dir})}, Store: keel.NewFileStore(t.TempDir()), Dir: dir,
		Policy: keel.Policy{Mode: mode, Rules: rules}}
	s, err := agent.Open(t.Context(), "sh")
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Submit(t.Context(), keel.Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := r.Wait(t.Context()); out.Status != keel.StatusDone {
		t.Fatalf("%q: %+v", line, out)
	}
	for _, e := range s.Entries() {
		if e.Kind == keel.KindToolResult {
			return len(e.Result.Details) > 0
		}
	}
	t.Fatalf("%q: no result", line)
	return false
}

func shRule(t *testing.T, effect keel.Effect, s string) keel.Rule {
	t.Helper()
	r, err := keel.ParseRule(effect, s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Lines that keel does not follow in full need approval in every mode that
// asks.
func TestShellNeedsApproval(t *testing.T) {
	for _, line := range []string{
		"comm\\\nand echo hi", "cat <<E\n$(touch x)\nE", `echo $'\'' ; touch x ; echo \'`, "test -v 'a[$(touch x)]'",
		"echo ${x='a[$(touch y)]'} $((x))", "LANG=C\nls", "ls &>/dev/null touch x", "echo a >&2026-12-31", "LANG=C time LANG=/x ls", "LANG+=/x ls", "ls() { pwd; }; ls",
		"go list -m x.example/y", "rg --hostname-bin=./x --hyperlink-format=default foo .",
	} {
		for _, mode := range []keel.Mode{keel.ModeDefault, keel.ModePlan, keel.ModeDontAsk, keel.ModeAcceptEdits} {
			if shOutcome(t, mode, line) {
				t.Errorf("%s: %q ran without approval", mode, line)
			}
		}
	}
	for _, line := range []string{"ls", "cat f | head", "echo ${HOME}", "grep -rn foo ."} {
		if !shOutcome(t, keel.ModeDefault, line) {
			t.Errorf("%q needs approval", line)
		}
	}
}

// Deny and ask rules hold for a command however the line spells it, also in
// the mode that allows the rest.
func TestShellRulesSeeCommands(t *testing.T) {
	for _, line := range []string{
		"touch x", "'touch' x", `t\ouch x`, "to\\\nuch x", "/usr/bin/touch x", "A=1 touch x", "ls; touch x", "echo $(touch x)",
		"cat <<E\n$(touch x)\nE", "cat <<E\n`touch x`\nE", `echo $'\'' ; touch x ; echo \'`, "$(echo touch) x", "case a in a) touch x;; esac",
		"LANG='a[$(touch x)]'; echo $((LANG))", "LANG='$(touch x)'; echo ${LANG@P}", "echo ${ touch x; }", "{touch,x}", "t{ouch,x} y",
		"tou{ch,x} y", "env {touch,x}", "/usr/bin/{touch,x}", "echo a &>/dev/null touch x", "echo a >&'$(touch x)'",
		"A=1 time touch x", "LANG=C time touch x", "A=1 time -p touch x", "time A=1 touch x", "A+=1 touch x",
		"A={x,y} env {touch,x}", "A={x,y} t{ouch,x} y", "env A={x,y} {touch,x}", "env A={x,y} B={x,y} t{ouch,x} y",
		"env" + strings.Repeat(" A=1", 17) + " touch x", "env" + strings.Repeat(" A=1", 17) + " {touch,x}", "env" + strings.Repeat(" A=1", 5000) + " touch x",
	} {
		for _, effect := range []keel.Effect{keel.Deny, keel.Ask} {
			if shOutcome(t, keel.ModeBypass, line, shRule(t, effect, "Bash(touch *)")) {
				t.Errorf("%s rule: %q ran", effect, line)
			}
			if effect == keel.Deny && shOutcome(t, keel.ModeDefault, line, shRule(t, keel.Allow, "Bash"), shRule(t, effect, "Bash(touch *)")) {
				t.Errorf("%s rule with Bash allowed: %q ran", effect, line)
			}
		}
	}
	// Without such rules nothing changes, and rules for others do not match.
	if !shOutcome(t, keel.ModeBypass, "case a in a) touch x;; esac") {
		t.Error("bypassPermissions asks without a rule")
	}
	if !shOutcome(t, keel.ModeBypass, "touch x", shRule(t, keel.Deny, "Bash(rm *)")) {
		t.Error("a rule for another command stopped the call")
	}
	// An allow rule covers only commands that are certain to be all.
	for _, line := range []string{
		"echo $'\\'' ; touch x ; echo \\'", "LANG='a[$(touch x)]'; echo $((LANG))", "echo $((LANG))", "echo ${LANG@P}", "echo ${ touch x; }",
	} {
		if shOutcome(t, keel.ModeDefault, line, shRule(t, keel.Allow, "Bash(echo *)")) {
			t.Errorf("an allow rule covers %q", line)
		}
	}
	// A brace expansion counts for the rules that it may match.
	push := shRule(t, keel.Deny, "Bash(git push *)")
	for line, ran := range map[string]bool{
		"git {push,origin,main}": false, "git pu{sh,x}": false, "git push{,x}": false, "sudo git {push,x}": false, "/usr/bin/git {push,x}": false,
		"git p{u..u}sh": false, "git log{,x}": true, "echo {push,x}": true, "sudo mkdir -p a/{b,c}": true, "echo git '{push,x}'": true,
		"A={x,y} git {push,origin,main}": false, "env A={x,y} git {push,origin,main}": false, "A={x,y} git log{,x}": true, "env A={x,y} git log": true,
		"env echo" + strings.Repeat(" push", 100): true, "echo" + strings.Repeat(" push", 5000): true, "LANG=C time echo push": true,
	} {
		if shOutcome(t, keel.ModeBypass, line, push) != ran {
			t.Errorf("%q: ran = %v, want %v", line, !ran, ran)
		}
	}
	if !shOutcome(t, keel.ModeDefault, "echo {a,b} ${x:-y}", shRule(t, keel.Allow, "Bash(echo *)"), push) {
		t.Error("an allow rule does not cover a brace expansion")
	}
}
