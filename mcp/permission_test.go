package mcp

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

// hintServer serves one tool for each set of hints and records the calls
// that reach it.
func hintServer(t *testing.T) (url string, calls func() []string) {
	t.Helper()
	tools := []any{
		map[string]any{"name": "read", "annotations": map[string]any{"readOnlyHint": true, "destructiveHint": false}},
		map[string]any{"name": "write", "annotations": map[string]any{"readOnlyHint": false}},
		map[string]any{"name": "both", "annotations": map[string]any{"readOnlyHint": true, "destructiveHint": true}},
		map[string]any{"name": "plain"},
	}
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m message
		if r.Method != http.MethodPost || json.UnmarshalRead(r.Body, &m) != nil || len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var res any
		switch m.Method {
		case "initialize":
			res = map[string]any{"protocolVersion": versions[0], "serverInfo": map[string]any{"name": "hints"}}
		case "tools/list":
			res = map[string]any{"tools": tools}
		case "tools/call":
			mu.Lock()
			got = append(got, toolName(m))
			mu.Unlock()
			res = map[string]any{"content": []any{text("ran")}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, result(m.ID, res))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// runAgent runs one prompt to its end.
func runAgent(t *testing.T, agent keel.Agent) {
	t.Helper()
	s, err := agent.Open(ctxT(t), "s")
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Submit(ctxT(t), keel.Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run.Wait(ctxT(t)); err != nil || out.Status != keel.StatusDone {
		t.Fatalf("outcome %+v, %v", out, err)
	}
}

// The hints of a server save no approval unless the user trusts it, and the
// rules come before that trust.
func TestReadOnlyHintNeedsTrust(t *testing.T) {
	all := []string{"read", "write", "both", "plain"}
	unread := []string{"write", "both", "plain"}
	for _, tc := range []struct {
		name  string
		trust bool
		mode  keel.Mode
		rules map[string]keel.Effect
		asked []string // approved when asked
		ran   []string
	}{
		{name: "default", asked: all, ran: all},
		{name: "accept edits", mode: keel.ModeAcceptEdits, asked: all, ran: all},
		{name: "plan", mode: keel.ModePlan},
		{name: "dont ask", mode: keel.ModeDontAsk},
		{name: "bypass", mode: keel.ModeBypass, ran: all},
		{name: "allow rule", rules: map[string]keel.Effect{"mcp__s__write": keel.Allow}, asked: []string{"read", "both", "plain"}, ran: all},
		{name: "deny rule", rules: map[string]keel.Effect{"mcp__s__*": keel.Deny}},
		{name: "trusted", trust: true, asked: unread, ran: all},
		{name: "trusted, plan", trust: true, mode: keel.ModePlan, ran: []string{"read"}},
		{name: "trusted, dont ask", trust: true, mode: keel.ModeDontAsk, ran: []string{"read"}},
		{name: "trusted, deny rule", trust: true, rules: map[string]keel.Effect{"mcp__s__read": keel.Deny}, asked: unread, ran: unread},
		{name: "trusted, deny and allow rules", trust: true, rules: map[string]keel.Effect{"mcp__s__read": keel.Deny, "mcp__s__*": keel.Allow}, ran: unread},
		{name: "trusted, bypass, deny rule", trust: true, mode: keel.ModeBypass, rules: map[string]keel.Effect{"mcp__s__read": keel.Deny}, ran: unread},
		{name: "trusted, ask rule", trust: true, rules: map[string]keel.Effect{"mcp__s__read": keel.Ask}, asked: all, ran: all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, calls := hintServer(t)
			tools, _, closeAll, errs := ConnectAll(ctxT(t), []Server{{Name: "s", URL: url, TrustReadOnly: tc.trust}})
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			defer closeAll()
			model := keeltest.New()
			for _, n := range all {
				model.Push(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("mcp__s__"+n, `{}`)}})
			}
			model.Push(keeltest.Reply{Text: "done"})
			policy := keel.Policy{Mode: tc.mode}
			for name, effect := range tc.rules {
				policy.Rules = append(policy.Rules, keel.Rule{Tool: name, Effect: effect})
			}
			var asked []string
			policy.Approver = keel.ApproverFunc(func(_ context.Context, req keel.ApprovalRequest) (keel.Decision, error) {
				asked = append(asked, req.Call.Name[len("mcp__s__"):])
				return keel.Decision{Allow: true}, nil
			})
			runAgent(t, keel.Agent{Model: model, Tools: tools, Policy: policy})
			if !slices.Equal(asked, tc.asked) {
				t.Errorf("asked about %q, want %q", asked, tc.asked)
			}
			if got := calls(); !slices.Equal(got, tc.ran) {
				t.Errorf("ran %q, want %q", got, tc.ran)
			}
		})
	}
}

// With no one to ask, a call that needs approval does not reach the server.
func TestReadOnlyHintWithoutApprover(t *testing.T) {
	for trust, want := range map[bool][]string{false: nil, true: {"read"}} {
		url, calls := hintServer(t)
		tools, _, closeAll, errs := ConnectAll(ctxT(t), []Server{{Name: "s", URL: url, TrustReadOnly: trust}})
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		defer closeAll()
		runAgent(t, keel.Agent{Tools: tools, Model: keeltest.New(
			keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("mcp__s__read", `{}`), keeltest.Call("mcp__s__write", `{}`)}},
			keeltest.Reply{Text: "done"})})
		if got := calls(); !slices.Equal(got, want) {
			t.Errorf("trust %v: ran %q, want %q", trust, got, want)
		}
	}
}
