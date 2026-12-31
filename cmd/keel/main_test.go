package main

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/sandbox"
)

// turn is one scripted Anthropic response.
type turn struct {
	text  string
	calls [][2]string // name, JSON input
	err   int         // HTTP status to fail with
}

// fakeAnthropic serves the Messages API from a script and records the
// request bodies.
type fakeAnthropic struct {
	mu     sync.Mutex
	turns  []turn
	bodies []map[string]any
	srv    *httptest.Server
}

func newFake(t *testing.T, turns ...turn) *fakeAnthropic {
	f := &fakeAnthropic{turns: turns}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAnthropic) push(turns ...turn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turns = append(f.turns, turns...)
}

func (f *fakeAnthropic) requests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.bodies...)
}

func (f *fakeAnthropic) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	f.mu.Lock()
	f.bodies = append(f.bodies, m)
	if len(f.turns) == 0 {
		f.mu.Unlock()
		http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"no more turns"}}`, 400)
		return
	}
	tn := f.turns[0]
	f.turns = f.turns[1:]
	n := len(f.bodies)
	f.mu.Unlock()
	if tn.err != 0 {
		w.WriteHeader(tn.err)
		fmt.Fprintf(w, `{"type":"error","error":{"type":"authentication_error","message":"status %d"}}`, tn.err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(name string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
	}
	ev("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_%d", n),
		"type": "message", "role": "assistant", "model": "claude-sonnet-5-5", "content": []any{},
		"usage": map[string]any{"input_tokens": 50, "output_tokens": 1}}})
	idx := 0
	if tn.text != "" {
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{"type": "text", "text": ""}})
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "text_delta", "text": tn.text}})
		ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	for i, c := range tn.calls {
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{
			"type": "tool_use", "id": fmt.Sprintf("toolu_%d_%d", n, i), "name": c[0], "input": map[string]any{}}})
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "input_json_delta", "partial_json": c[1]}})
		ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	stop := "end_turn"
	if len(tn.calls) > 0 {
		stop = "tool_use"
	}
	ev("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": map[string]any{"output_tokens": 7}})
	ev("message_stop", map[string]any{"type": "message_stop"})
}

// env is a test environment: a keel home, a project and a fake provider.
type env struct {
	t    *testing.T
	home string
	dir  string
	fake *fakeAnthropic
	vars map[string]string
	// sandbox leaves the default sandbox on where the system has none.
	sandbox bool
}

func newEnv(t *testing.T, turns ...turn) *env {
	e := &env{t: t, home: t.TempDir(), dir: t.TempDir(), fake: newFake(t, turns...)}
	// Skills and global instructions are read from the real home.
	t.Setenv("HOME", e.home)
	_ = os.Mkdir(filepath.Join(e.dir, ".git"), 0o700)
	e.vars = map[string]string{"KEEL_HOME": e.home, "ANTHROPIC_API_KEY": "test-key", "ANTHROPIC_BASE_URL": e.fake.srv.URL, "HOME": e.home}
	return e
}

func (e *env) getenv(k string) string { return e.vars[k] }

func (e *env) run(stdin string, args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	args = append([]string{"--cwd", e.dir}, args...)
	if len(args) > 2 && (args[2] == "rpc" || args[2] == "sessions") {
		args = append([]string{args[2], "--cwd", e.dir}, args[3:]...)
	}
	args = e.sandboxed(args)
	code = run(e.t.Context(), args, strings.NewReader(stdin), &out, &errb, e.getenv)
	return code, out.String(), errb.String()
}

// sandboxed adds --sandbox off to args where the system has no sandbox and
// the test does not say what it wants, so that tests of other things run.
func (e *env) sandboxed(args []string) []string {
	if e.sandbox || slices.Contains(args, "--sandbox") {
		return args
	}
	if _, ok := sandbox.Available(); ok {
		return args
	}
	if cfg, _ := os.ReadFile(filepath.Join(e.home, "config.toml")); bytes.Contains(cfg, []byte("[sandbox]")) {
		return args
	}
	return slices.Insert(slices.Clone(args), slices.Index(args, "--cwd"), "--sandbox", "off")
}

func (e *env) write(name, content string) {
	p := filepath.Join(e.dir, name)
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func TestPrintText(t *testing.T) {
	e := newEnv(t, turn{text: "hello from keel"})
	e.write("AGENTS.md", "Always say hello.")
	code, out, errs := e.run("", "-p", "hi")
	if code != 0 || strings.TrimSpace(out) != "hello from keel" {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	req := e.fake.requests()[0]
	sys := fmt.Sprint(req["system"])
	if !strings.Contains(sys, "Always say hello.") || req["model"] != "claude-sonnet-5-5" || req["stream"] != true {
		t.Errorf("request = %v", req)
	}
	toolsJSON, _ := json.Marshal(req["tools"])
	tools := string(toolsJSON)
	for _, name := range []string{"Read", "Write", "Edit", "Glob", "Grep", "Bash", "BashOutput", "KillShell", "WebFetch", "Task"} {
		if !strings.Contains(tools, `"name":"`+name+`"`) {
			t.Errorf("tool %s missing", name)
		}
	}
	// The session is stored and listed.
	code, out, _ = e.run("", "sessions")
	if code != 0 || !strings.Contains(out, "hi") {
		t.Errorf("sessions: %d %q", code, out)
	}
}

func TestPrintJSONWithTools(t *testing.T) {
	e := newEnv(t,
		turn{text: "Reading.", calls: [][2]string{{"Read", `{"file_path":"notes.txt"}`}, {"Bash", `{"command":"echo hi > out.txt"}`}}},
		turn{text: "Done."},
	)
	e.write("notes.txt", "line one\nline two\n")
	code, out, errs := e.run("", "-p", "--output", "json", "read notes")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	var types []string
	var results []string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		var ev keel.Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("bad line %q: %v", sc.Text(), err)
		}
		types = append(types, string(ev.Type))
		if ev.Type == keel.EventToolCompleted {
			results = append(results, ev.Result.Text())
		}
	}
	if types[0] != "run.started" || types[len(types)-1] != "run.completed" {
		t.Errorf("types = %v", types)
	}
	if len(results) != 2 || !strings.Contains(results[0], "line two") || !strings.Contains(results[1], "denied") {
		t.Errorf("results = %q", results)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "out.txt")); err == nil {
		t.Error("denied command ran")
	}
}

func TestAllowFlagRunsBash(t *testing.T) {
	e := newEnv(t, turn{calls: [][2]string{{"Bash", `{"command":"echo hi > out.txt"}`}}}, turn{text: "ok"})
	code, out, errs := e.run("", "-p", "--allow", "Bash(echo *)", "write")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if b, err := os.ReadFile(filepath.Join(e.dir, "out.txt")); err != nil || string(b) != "hi\n" {
		t.Errorf("out.txt = %q, %v", b, err)
	}
	if !strings.Contains(errs, "● Bash(echo hi > out.txt)") {
		t.Errorf("stderr = %q", errs)
	}
}

func TestPendingThenResolveInREPL(t *testing.T) {
	e := newEnv(t, turn{calls: [][2]string{{"Bash", `{"command":"touch made.txt"}`}}})
	code, _, errs := e.run("", "-p", "--approve", "pending", "--session", "s1", "make it")
	if code != exitWaiting || !strings.Contains(errs, "keel --resume s1") {
		t.Fatalf("code %d err %q", code, errs)
	}
	code, _, errs = e.run("", "-p", "--resume", "s1")
	if code != exitWaiting || !strings.Contains(errs, "waits for 1 approval") {
		t.Fatalf("code %d err %q", code, errs)
	}
	e.fake.push(turn{text: "made it"})
	code, out, _ := e.run("y\n", "--resume", "s1")
	if code != 0 || !strings.Contains(out, "made it") || !strings.Contains(out, "Allow Bash(touch made.txt)?") {
		t.Fatalf("code %d out %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "made.txt")); err != nil {
		t.Error("approved command did not run")
	}
	if code, _, _ := e.run("", "-p", "--resume", "nope"); code != exitFailed {
		t.Error("unknown session resumed")
	}
}

func TestREPL(t *testing.T) {
	e := newEnv(t,
		turn{calls: [][2]string{{"Bash", `{"command":"touch a.txt"}`}}},
		turn{text: "first done"},
		turn{calls: [][2]string{{"Bash", `{"command":"touch b.txt"}`}}},
		turn{text: "second done"},
		turn{text: "## Goal\nsummary"},
	)
	input := strings.Join([]string{
		"/help", "/session", "/model", "/mode", "/mode plan", "/mode acceptEdits", "/mode nope", "/bogus",
		"make a", "a", // always allow touch
		"make b",
		"/compact", "/model nope-model", "/sessions", "/resume", "/resume missing-1", "/new", "/exit",
	}, "\n") + "\n"
	code, out, errs := e.run(input)
	if code != 0 {
		t.Fatalf("code %d %s", code, errs)
	}
	for _, want := range []string{"Commands:", "claude-sonnet-5-5", "· mode plan", "unknown permission mode", "unknown command /bogus",
		"Allow Bash(touch a.txt)?", "first done", "second done", "unknown provider", "usage: /resume", "· session"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "Allow Bash") != 1 {
		t.Error("always-allow did not stick")
	}
	for _, f := range []string{"a.txt", "b.txt"} {
		if _, err := os.Stat(filepath.Join(e.dir, f)); err != nil {
			t.Errorf("%s missing", f)
		}
	}
}

func TestREPLDenyWithReason(t *testing.T) {
	e := newEnv(t, turn{calls: [][2]string{{"Bash", `{"command":"rm -rf build"}`}}}, turn{text: "ok, I will not"})
	code, out, _ := e.run("clean\nuse make clean instead\n")
	if code != 0 || !strings.Contains(out, "ok, I will not") {
		t.Fatalf("%d %s", code, out)
	}
	reqs := e.fake.requests()
	if !strings.Contains(fmt.Sprint(reqs[1]["messages"]), "the user said: use make clean instead") {
		t.Error("reason not sent to the model")
	}
}

func TestRPC(t *testing.T) {
	e := newEnv(t, turn{calls: [][2]string{{"Bash", `{"command":"touch r.txt"}`}}}, turn{text: "rpc done"})
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan int)
	go func() {
		var errb bytes.Buffer
		done <- run(t.Context(), e.sandboxed([]string{"rpc", "--cwd", e.dir, "--session", "r1"}), inR, outW, &errb, e.getenv)
		outW.Close()
	}()
	var mu sync.Mutex
	var got []map[string]any
	used := map[int]bool{}
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			var m map[string]any
			_ = json.Unmarshal(sc.Bytes(), &m)
			mu.Lock()
			got = append(got, m)
			mu.Unlock()
		}
	}()
	send := func(s string) { fmt.Fprintln(inW, s) }
	// next returns the first unused line that matches, waiting for it.
	next := func(pred func(map[string]any) bool) map[string]any {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			for i, m := range got {
				if !used[i] && pred(m) {
					used[i] = true
					mu.Unlock()
					return m
				}
			}
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
		}
		mu.Lock()
		for _, m := range got {
			t.Logf("line: %v", m)
		}
		mu.Unlock()
		t.Fatal("timeout")
		return nil
	}
	isResp := func(id string) func(map[string]any) bool {
		return func(m map[string]any) bool { return m["type"] == "response" && m["id"] == id }
	}
	isEvent := func(typ string) func(map[string]any) bool {
		return func(m map[string]any) bool {
			ev, _ := m["event"].(map[string]any)
			return m["type"] == "event" && ev["type"] == typ
		}
	}
	ready := next(func(m map[string]any) bool { return m["type"] == "ready" })
	if ready["data"].(map[string]any)["session"] != "r1" {
		t.Fatalf("ready = %v", ready)
	}
	send(`{"id":"1","type":"prompt","text":"touch it"}`)
	next(isResp("1"))
	appr := next(isEvent("approval.requested"))
	id := appr["event"].(map[string]any)["approval"].(map[string]any)["id"].(string)
	next(isEvent("run.completed"))
	send(`{"id":"2","type":"state"}`)
	st := next(isResp("2"))
	if len(st["data"].(map[string]any)["pending"].([]any)) != 1 {
		t.Fatalf("state = %v", st)
	}
	send(fmt.Sprintf(`{"id":"3","type":"resolve","approval_id":%q,"allow":true}`, id))
	if r := next(isResp("3")); r["ok"] != true {
		t.Fatalf("resolve = %v", r)
	}
	done3 := next(isEvent("run.completed"))
	if done3["event"].(map[string]any)["outcome"].(map[string]any)["text"] != "rpc done" {
		t.Errorf("outcome = %v", done3)
	}
	for _, cmd := range []string{
		`{"id":"4","type":"entries"}`, `{"id":"5","type":"sessions"}`, `{"id":"6","type":"set_mode","mode":"plan"}`,
		`{"id":"7","type":"set_mode","mode":"x"}`, `{"id":"8","type":"set_model","model":"zzz"}`, `{"id":"9","type":"bogus"}`,
		`{"id":"10","type":""}`, `not json`, `{"id":"11","type":"resume"}`, `{"id":"12","type":"abort"}`,
		`{"id":"13","type":"compact"}`, `{"id":"14","type":"open"}`, `{"id":"15","type":"open","session":"r1"}`,
		`{"id":"16","type":"rewind"}`, `{"id":"17","type":"rewind"}`,
	} {
		send(cmd)
		if cmd == "not json" {
			next(func(m map[string]any) bool {
				return m["type"] == "response" && strings.Contains(fmt.Sprint(m["error"]), "invalid")
			})
			continue
		}
		var c struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(cmd), &c)
		r := next(isResp(c.ID))
		wantOK := map[string]bool{"4": true, "5": true, "6": true, "11": true, "12": true, "14": true, "15": true, "16": true}[c.ID]
		if c.ID == "16" && fmt.Sprint(r["data"].(map[string]any)["prompt"]) != "touch it" {
			t.Errorf("rewind = %v", r)
		}
		if (r["ok"] == true) != wantOK {
			t.Errorf("command %s: %v", cmd, r)
		}
	}
	inW.Close()
	if code := <-done; code != 0 {
		t.Errorf("exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "r.txt")); err != nil {
		t.Error("approved command did not run")
	}
}

func TestConfigAndHooks(t *testing.T) {
	e := newEnv(t,
		turn{calls: [][2]string{{"Bash", `{"command":"echo blocked"}`}, {"Read", `{"file_path":"f.txt"}`}}},
		turn{text: "first"},
		turn{text: "second"},
	)
	e.write("f.txt", "content")
	cfg := `
model = "fast"
max_turns = 5
reasoning = "low"
system_append = "Speak plainly."

[models.fast]
provider = "anthropic"
name = "claude-haiku-5-5"
window = 100000
images = false

[permissions]
mode = "default"
allow = ["Bash(echo *)"]

[[hooks.pre_tool_use]]
matcher = "Bash"
command = "echo 'no shell today' >&2; exit 2"

[[hooks.post_tool_use]]
matcher = "Re.*"
command = "echo '{\"hookSpecificOutput\":{\"additionalContext\":\"looked at\"}}'"

[[hooks.user_prompt_submit]]
command = "echo extra-context"

[[hooks.stop]]
command = "cat > /dev/null; if [ -f stopped ]; then exit 0; fi; touch stopped; echo 'one more thing' >&2; exit 2"

[agents.explore]
description = "searches"
tools = ["Read", "Grep"]
`
	if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := e.run("", "-p", "hello")
	if code != 0 || !strings.HasSuffix(strings.TrimSpace(out), "second") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	reqs := e.fake.requests()
	if reqs[0]["model"] != "claude-haiku-5-5" || !strings.Contains(fmt.Sprint(reqs[0]["system"]), "Speak plainly.") {
		t.Errorf("first request = %v", reqs[0]["model"])
	}
	msgs := fmt.Sprint(reqs[1]["messages"])
	for _, want := range []string{"extra-context", "no shell today", "looked at"} {
		if !strings.Contains(msgs, want) {
			t.Errorf("messages lack %q: %s", want, msgs)
		}
	}
	if !strings.Contains(fmt.Sprint(reqs[2]["messages"]), "one more thing") {
		t.Error("stop hook did not continue the run")
	}
	if !strings.Contains(fmt.Sprint(reqs[0]["tools"]), "explore: searches") {
		t.Error("configured subagent missing")
	}
}

func TestHookContinueFalse(t *testing.T) {
	const stop = `echo '{"continue":false,"stopReason":"budget spent"}'`
	for _, tc := range []struct {
		name, hooks string
		code        int
		requests    int
		ran, reason bool
	}{
		{"pre_tool_use", "[[hooks.pre_tool_use]]\ncommand = %q\n", exitAborted, 1, false, true},
		{"post_tool_use", "[[hooks.post_tool_use]]\ncommand = %q\n", exitAborted, 1, true, true},
		{"user_prompt_submit", "[[hooks.user_prompt_submit]]\ncommand = %q\n", exitFailed, 0, false, true},
		// It wins over another stop hook that wants the run to go on.
		{"stop", "[[hooks.stop]]\ncommand = \"echo more >&2; exit 2\"\n[[hooks.stop]]\ncommand = %q\n", exitOK, 2, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, turn{calls: [][2]string{{"Bash", `{"command":"touch ran"}`}}},
				turn{text: "two"}, turn{text: "three"}, turn{text: "four"})
			cfg := "max_turns = 4\n[permissions]\nallow = [\"Bash\"]\n" + fmt.Sprintf(tc.hooks, stop)
			if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			code, _, errs := e.run("", "-p", "hello")
			if n := len(e.fake.requests()); code != tc.code || n != tc.requests || strings.Contains(errs, "budget spent") != tc.reason {
				t.Errorf("code %d, %d requests, stderr %q", code, n, errs)
			}
			if _, err := os.Stat(filepath.Join(e.dir, "ran")); (err == nil) != tc.ran {
				t.Errorf("command ran: %v, want %v", err == nil, tc.ran)
			}
		})
	}
}

func TestProjectConfigTrust(t *testing.T) {
	e := newEnv(t, turn{text: "a"}, turn{text: "b"})
	e.write(".keel/config.toml", "system_append = \"PROJECT RULES\"\n")
	code, _, errs := e.run("", "-p", "x")
	if code != 0 || !strings.Contains(errs, "not trusted") {
		t.Fatalf("code %d err %q", code, errs)
	}
	if strings.Contains(fmt.Sprint(e.fake.requests()[0]["system"]), "PROJECT RULES") {
		t.Error("untrusted project config read")
	}
	code, _, errs = e.run("", "-p", "--trust", "y")
	if code != 0 || !strings.Contains(fmt.Sprint(e.fake.requests()[1]["system"]), "PROJECT RULES") {
		t.Fatalf("trusted config not read: %d %s", code, errs)
	}
}

// A rule that cannot match stops the start; one for a tool that is not
// there may be meant for another day.
func TestRuleMistakes(t *testing.T) {
	e := newEnv(t, turn{text: "ok"})
	for _, args := range [][]string{{"--deny", "Read({.env,x})"}, {"--allow", "WebFetch(go.dev)"}} {
		if code, _, errs := e.run("", append(args, "-p", "hi")...); code == 0 || !strings.Contains(errs, "write") || len(e.fake.requests()) != 0 {
			t.Errorf("%s: %d %s", args, code, errs)
		}
	}
	code, _, errs := e.run("", "-p", "--deny", "read(.env)", "--deny", "Nope", "--deny", "mcp__x__y", "--deny", "Rea*(.env)", "--deny", "apply_patch(x)", "hi")
	if code != 0 || strings.Count(errs, "has no effect") != 2 || !strings.Contains(errs, "did you mean Read?") || !strings.Contains(errs, `"Nope"`) {
		t.Errorf("%d %s", code, errs)
	}
}

// Instructions import files from outside the project only when the user's
// config or a flag allows it; the project cannot, even when trusted.
func TestAllowImports(t *testing.T) {
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "x.md"), []byte("OUTSIDE TEXT"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := fmt.Sprintf("allow_imports = [%q]\n", out)
	for _, tc := range []struct {
		name, user, project string
		args                []string
		loaded              bool
		notes               []string
	}{
		{"default", "", "", nil, false, []string{"x.md", "AGENTS.md", "--allow-import", "allow_imports in "}},
		{"user config", entry, "", nil, true, nil},
		{"flag", "", "", []string{"--allow-import", filepath.Join(out, "x.md")}, true, nil},
		{"project", "", entry, nil, false, []string{"ignoring", "x.md", "--allow-import"}},
		{"trusted project", "", entry, []string{"--trust"}, false, []string{"ignoring allow_imports in", "x.md", "--allow-import"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, turn{text: "ok"})
			e.write("AGENTS.md", "See @"+out+"/x.md and @"+out+"/../"+filepath.Base(out)+"/x.md.")
			// A skill that is a link is held to the same.
			e.write(".claude/skills/help/note", "x")
			if err := os.Symlink(filepath.Join(out, "x.md"), filepath.Join(e.dir, ".claude/skills/help/SKILL.md")); err != nil {
				t.Fatal(err)
			}
			if tc.project != "" {
				e.write(".keel/config.toml", tc.project)
			}
			if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(tc.user), 0o600); err != nil {
				t.Fatal(err)
			}
			code, _, errs := e.run("", append(tc.args, "-p", "hi")...)
			if code != 0 || strings.Contains(fmt.Sprint(e.fake.requests()[0]["system"]), "OUTSIDE TEXT") != tc.loaded {
				t.Errorf("code %d, want loaded %v: %s", code, tc.loaded, errs)
			}
			if got := strings.Contains(fmt.Sprint(e.fake.requests()[0]["system"]), "- help"); got != tc.loaded || strings.Contains(errs, "SKILL.md") == tc.loaded {
				t.Errorf("skill loaded %v, want %v: %s", got, tc.loaded, errs)
			}
			for _, s := range tc.notes {
				if !strings.Contains(errs, s) {
					t.Errorf("no %q in %s", s, errs)
				}
			}
			if n := strings.Count(errs, "outside the project"); n != map[bool]int{true: 0, false: 1}[tc.loaded] {
				t.Errorf("%d warnings: %s", n, errs)
			}
		})
	}
	e := newEnv(t)
	if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte("allow_imports = [\"../x\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := e.run("", "-p", "hi"); code == 0 || !strings.Contains(errs, "must be absolute") {
		t.Errorf("a relative entry: %d %s", code, errs)
	}
}

func TestErrorsAndUsage(t *testing.T) {
	e := newEnv(t, turn{err: 401})
	if code, _, errs := e.run("", "-p", "x"); code != exitFailed || !strings.Contains(errs, "status 401") {
		t.Errorf("auth error: %d %q", code, errs)
	}
	for _, args := range [][]string{{"--output", "yaml"}, {"--approve", "maybe"}, {"--nope"}} {
		if code, _, _ := e.run("", args...); code != exitUsage {
			t.Errorf("%v: %d", args, code)
		}
	}
	if code, _, _ := e.run("", "--mode", "yolo", "-p", "x"); code != exitFailed {
		t.Error("bad mode accepted")
	}
	if code, _, errs := e.run("", "-m", "mystery-model", "-p", "x"); code != exitFailed || !strings.Contains(errs, "unknown provider") {
		t.Errorf("unknown model: %q", errs)
	}
	if code, _, _ := e.run("", "-c", "-p", "x"); code != exitFailed {
		t.Error("continue without sessions")
	}
	if code, _, _ := e.run("", "-p"); code != exitUsage {
		t.Error("empty prompt")
	}
	var out bytes.Buffer
	if run(t.Context(), []string{"version"}, nil, &out, io.Discard, e.getenv) != 0 || !strings.HasPrefix(out.String(), "keel ") {
		t.Error("version")
	}
	if run(t.Context(), []string{"help"}, nil, io.Discard, io.Discard, e.getenv) != 0 {
		t.Error("help")
	}
	if run(t.Context(), []string{"-h"}, nil, io.Discard, io.Discard, e.getenv) != 0 {
		t.Error("-h")
	}
	delete(e.vars, "ANTHROPIC_API_KEY")
	if code, _, errs := e.run("", "-p", "x"); code != exitFailed || !strings.Contains(errs, "no model configured") {
		t.Errorf("no key: %q", errs)
	}
	if code, _, errs := e.run("", "-m", "claude-opus-5-5", "-p", "x"); code != exitFailed || !strings.Contains(errs, "ANTHROPIC_API_KEY") {
		t.Errorf("missing key: %q", errs)
	}
	_ = os.WriteFile(filepath.Join(e.home, "config.toml"), []byte("unknown_key = 1\n"), 0o600)
	if code, _, _ := e.run("", "-p", "x"); code != exitFailed {
		t.Error("bad config accepted")
	}
}

func TestContinueAndStdin(t *testing.T) {
	e := newEnv(t, turn{text: "one"}, turn{text: "two"})
	if code, _, _ := e.run("", "-p", "first"); code != 0 {
		t.Fatal("first")
	}
	code, out, _ := e.run("from stdin\n", "-p", "-c", "-")
	if code != 0 || strings.TrimSpace(out) != "two" {
		t.Fatalf("%d %q", code, out)
	}
	msgs := fmt.Sprint(e.fake.requests()[1]["messages"])
	if !strings.Contains(msgs, "first") || !strings.Contains(msgs, "from stdin") {
		t.Errorf("continued messages = %s", msgs)
	}
}

func TestResolveModel(t *testing.T) {
	env := func(k string) string {
		return map[string]string{"DEEPSEEK_API_KEY": "d", "OPENAI_API_KEY": "o", "GEMINI_API_KEY": "g", "TOKEN": "tok"}[k]
	}
	cfg := Config{Providers: map[string]ProviderConfig{
		"gw":  {Dialect: "anthropic", BaseURL: "http://gw.local", APIKeyEnv: "TOKEN", Headers: map[string]string{"X-Team": "${TOKEN}"}},
		"bad": {Dialect: "klingon"},
	}}
	for ref, want := range map[string]string{
		"deepseek-chat": "deepseek-chat", "gpt-5": "gpt-5", "gemini-2.5-pro": "gemini-2.5-pro",
		"gw/claude-x": "claude-x", "deepseek/deepseek-reasoner": "deepseek-reasoner", "kimi-k2": "",
	} {
		m, err := resolveModel(cfg, ref, env, nil)
		if want == "" {
			if err == nil {
				t.Errorf("%s: expected error", ref)
			}
			continue
		}
		if err != nil || m.Info().Name != want {
			t.Errorf("%s: %v %v", ref, m, err)
		}
	}
	if _, err := resolveModel(cfg, "bad/x", env, nil); err == nil {
		t.Error("bad dialect accepted")
	}
	for _, r := range []string{"", "off", "high"} {
		if _, err := reasoning(r); err != nil {
			t.Error(r, err)
		}
	}
	if _, err := reasoning("ultra"); err == nil {
		t.Error("bad effort")
	}
	if s := slug(strings.Repeat("/very/long/path", 20)); len(s) > 100 {
		t.Errorf("slug too long: %d", len(s))
	}
	if slug("/") != "root" {
		t.Error("root slug")
	}
	servers := Config{MCP: map[string]MCPConfig{"b": {Command: "x", Env: map[string]string{"K": "${TOKEN}"}, Headers: map[string]string{"A": "1"}}, "a": {Disabled: true}}}.mcpServers(env)
	if len(servers) != 1 || servers[0].Env[0] != "K=tok" || servers[0].Header.Get("A") != "1" {
		t.Errorf("servers = %+v", servers)
	}
	if _, err := (Config{Permissions: PermissionConfig{Allow: []string{"Bash("}}}).rules(); err == nil {
		t.Error("bad rule accepted")
	}
	var c Config
	merge(&c, Config{Model: "m", Providers: map[string]ProviderConfig{"p": {}}, Sandbox: SandboxConfig{Mode: "read-only"},
		MaxTurns: 3, Reasoning: "low", Compaction: CompactionConfig{Reserve: 1}, Permissions: PermissionConfig{Mode: "plan", Deny: []string{"Bash"}}})
	if c.Model != "m" || c.MaxTurns != 3 || c.Permissions.Mode != "plan" || len(c.Permissions.Deny) != 1 || c.Sandbox.Mode != "read-only" {
		t.Errorf("merge = %+v", c)
	}
}

// Every provider that needs a key gives a default model when only its key
// is set, and that model resolves to the same provider.
func TestDefaultModel(t *testing.T) {
	for key, want := range map[string]string{
		"ANTHROPIC_API_KEY": "claude-sonnet-5-5", "OPENAI_API_KEY": "gpt-5", "GEMINI_API_KEY": "gemini-2.5-pro",
		"DEEPSEEK_API_KEY": "deepseek-chat", "MOONSHOT_API_KEY": "kimi-k3.1-pro", "OTHER_API_KEY": "",
	} {
		env := func(k string) string {
			if k == key {
				return "x"
			}
			return ""
		}
		got := defaultModel(env)
		if got != want {
			t.Errorf("only %s set: default model %q, want %q", key, got, want)
		}
		if got != "" {
			if _, err := resolveModel(Config{}, got, env, nil); err != nil {
				t.Errorf("only %s set: %v", key, err)
			}
		}
	}
	if got := defaultModel(func(string) string { return "x" }); got != "claude-sonnet-5-5" {
		t.Errorf("all keys set: default model %q", got)
	}
}

func TestCommandHookMatchers(t *testing.T) {
	if _, err := newCommandHooks(HooksConfig{PreToolUse: []HookConfig{{Matcher: "("}}}, "", nil); err == nil {
		t.Error("hook without command accepted")
	}
	if _, err := newCommandHooks(HooksConfig{PreToolUse: []HookConfig{{Matcher: "(", Command: "x"}}}, "", nil); err == nil {
		t.Error("bad regexp accepted")
	}
	h, err := newCommandHooks(HooksConfig{PreToolUse: []HookConfig{{Matcher: "mcp__.*", Command: "x"}}}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for tool, want := range map[string]bool{"mcp__gh__x": true, "Bash": false} {
		if h.matches(HookConfig{Matcher: "mcp__.*"}, tool) != want {
			t.Errorf("%s", tool)
		}
	}
	if !h.matches(HookConfig{Matcher: "Edit|Write"}, "Write") || h.matches(HookConfig{Matcher: "Edit|Write"}, "Read") {
		t.Error("list matcher")
	}
	ctx := t.Context()
	dir := t.TempDir()
	h, _ = newCommandHooks(HooksConfig{PreToolUse: []HookConfig{
		{Command: `cat >/dev/null; echo '{"hookSpecificOutput":{"permissionDecision":"ask","permissionDecisionReason":"check","updatedInput":{"command":"ls"}}}'`},
		{Command: `cat >/dev/null; echo '{"hookSpecificOutput":{"permissionDecision":"allow"}}'`},
	}}, dir, func(string) string { return "" })
	call := &keel.Call{Name: "Bash", Args: []byte(`{"command":"rm"}`)}
	v := h.preToolUse(ctx, call)
	if v.Effect != keel.Ask || string(v.Args) != `{"command":"ls"}` {
		t.Errorf("verdict = %+v", v)
	}
	h, _ = newCommandHooks(HooksConfig{PreToolUse: []HookConfig{
		{Command: `echo '{"decision":"block","reason":"legacy"}'`},
	}}, dir, func(string) string { return "" })
	if v := h.preToolUse(ctx, call); v.Effect != keel.Deny || v.Reason != "legacy" {
		t.Errorf("legacy block = %+v", v)
	}
	h, _ = newCommandHooks(HooksConfig{PreToolUse: []HookConfig{
		{Command: `echo '{"hookSpecificOutput":{"permissionDecision":"deny"}}'`},
	}, UserPromptSubmit: []HookConfig{{Command: "exit 2"}}}, dir, func(string) string { return "" })
	if v := h.preToolUse(ctx, call); v.Effect != keel.Deny || v.Reason != "blocked by a hook" {
		t.Errorf("deny = %+v", v)
	}
	h, _ = newCommandHooks(HooksConfig{PreToolUse: []HookConfig{{Command: "sleep 5", Timeout: 50 * time.Millisecond}}}, dir, func(string) string { return "" })
	if v := h.preToolUse(ctx, call); v.Effect != "" {
		t.Errorf("timed out hook = %+v", v)
	}
	// A child that keeps the output open does not outlast the timeout.
	h, _ = newCommandHooks(HooksConfig{PreToolUse: []HookConfig{{Command: "sleep 30 & sleep 30", Timeout: 50 * time.Millisecond}}}, dir, func(string) string { return "" })
	start := time.Now()
	h.preToolUse(ctx, call)
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("a hook with a lingering child took %s", d)
	}
}

// deny_read that cannot be enforced stops keel instead of being ignored,
// and a project cannot take the user's entries away.
func TestDenyReadConfig(t *testing.T) {
	c := Config{Sandbox: SandboxConfig{Mode: "read-only", DenyRead: []string{"a"}}}
	merge(&c, Config{Sandbox: SandboxConfig{Mode: "workspace-write", DenyRead: []string{"b"}}})
	if !slices.Equal(c.Sandbox.DenyRead, []string{"a", "b"}) {
		t.Errorf("merged: %q", c.Sandbox.DenyRead)
	}
	for cfg, want := range map[string]string{
		"mode = \"off\"\ndeny_read = [\".env\"]":              "needs a sandbox",
		"mode = \"full-access\"\ndeny_read = [\".env\"]":      "full-access has none",
		"mode = \"workspace-write\"\ndeny_read = [\"*.pem\"]": "patterns are not supported",
	} {
		if _, ok := sandbox.Available(); !ok && strings.Contains(cfg, "workspace") {
			continue
		}
		e := newEnv(t)
		if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte("[sandbox]\n"+cfg+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, errs := e.run("", "-p", "hi"); code == 0 || !strings.Contains(errs, want) {
			t.Errorf("%s: %d %s", cfg, code, errs)
		}
	}
}

// WebFetch reaches internal hosts that the config or a flag allows.
func TestAllowInternalConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "dev server") }))
	defer srv.Close()
	call := `{"url":"` + srv.URL + `"}`
	for _, tc := range []struct {
		cfg  string
		args []string
		want string
	}{
		{"", nil, "does not connect to internal addresses"},
		{"[web]\nallow_internal = [\"127.0.0.1\"]\n", nil, "dev server"},
		{"", []string{"--allow-internal", "127.0.0.1"}, "dev server"},
	} {
		e := newEnv(t, turn{calls: [][2]string{{"WebFetch", call}}}, turn{text: "ok"})
		if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(tc.cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, errs := e.run("", append(tc.args, "-p", "--allow", "WebFetch", "hi")...)
		if code != 0 || len(e.fake.requests()) != 2 || !strings.Contains(fmt.Sprint(e.fake.requests()[1]), tc.want) {
			t.Errorf("%q %q: %d %s", tc.cfg, tc.args, code, errs)
		}
	}
	e := newEnv(t)
	if code, _, errs := e.run("", "-p", "--allow-internal", "http://localhost", "hi"); code == 0 || !strings.Contains(errs, "without a scheme") {
		t.Errorf("a URL: %d %s", code, errs)
	}
}

// Without a word about it, commands write only to the workspace. Only off
// runs them with all permissions, also where there is no sandbox.
func TestSandboxDefault(t *testing.T) {
	_, ok := sandbox.Available()
	for _, tc := range []struct {
		name, user, project string
		args                []string
		confined            bool
	}{
		{name: "default", confined: true},
		{name: "no mode", user: "[sandbox]\nstrict = true\n", confined: true},
		{name: "project without mode", project: "[sandbox]\nwritable = [\"sub\"]\n", confined: true},
		{name: "config off", user: "[sandbox]\nmode = \"off\"\n"},
		{name: "flag off", user: "[sandbox]\nmode = \"read-only\"\n", args: []string{"--sandbox", "off"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The temporary directory is writable in the sandbox, .git is not.
			e := newEnv(t, turn{calls: [][2]string{{"Bash", `{"command":"echo a > in.txt; echo b > .git/out.txt"}`}}}, turn{text: "ok"})
			e.sandbox = true
			if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(tc.user), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.project != "" {
				e.write(".keel/config.toml", tc.project)
				_ = os.Mkdir(filepath.Join(e.dir, "sub"), 0o700)
			}
			code, _, errs := e.run("", append(tc.args, "--trust", "-p", "--mode", "bypassPermissions", "x")...)
			if tc.confined && !ok {
				if code == 0 || !strings.Contains(errs, "--sandbox off") || len(e.fake.requests()) != 0 {
					t.Fatalf("without a sandbox: %d %s", code, errs)
				}
				return
			}
			if code != 0 {
				t.Fatalf("%d %s", code, errs)
			}
			if _, err := os.Stat(filepath.Join(e.dir, "in.txt")); err != nil {
				t.Error(err)
			}
			if _, err := os.Stat(filepath.Join(e.dir, ".git", "out.txt")); (err != nil) != tc.confined {
				t.Errorf("confined = %v, want %v", err != nil, tc.confined)
			}
		})
	}
}

// A project's sandbox without a mode adds to the user's, one with a mode
// replaces it.
func TestMergeSandbox(t *testing.T) {
	user := SandboxConfig{Mode: "read-only", Domains: []string{"a"}, Strict: true}
	c := Config{Sandbox: user}
	merge(&c, Config{Sandbox: SandboxConfig{Domains: []string{"b"}, Writable: []string{"w"}, Network: true}})
	if want := (SandboxConfig{Mode: "read-only", Network: true, Domains: []string{"a", "b"}, Writable: []string{"w"}, Strict: true}); !reflect.DeepEqual(c.Sandbox, want) {
		t.Errorf("without a mode: %+v", c.Sandbox)
	}
	c = Config{Sandbox: user}
	merge(&c, Config{Sandbox: SandboxConfig{Mode: "workspace-write", Domains: []string{"b"}}})
	if want := (SandboxConfig{Mode: "workspace-write", Domains: []string{"b"}}); !reflect.DeepEqual(c.Sandbox, want) {
		t.Errorf("with a mode: %+v", c.Sandbox)
	}
}

func TestSandboxConfig(t *testing.T) {
	if _, ok := sandbox.Available(); !ok {
		t.Skip("no sandbox here")
	}
	for _, strict := range []bool{false, true} {
		e := newEnv(t, turn{text: "ok"})
		cfg := fmt.Sprintf("[sandbox]\nmode = \"workspace-write\"\ndomains = [\"proxy.golang.org\"]\nstrict = %v\n", strict)
		if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, errs := e.run("", "-p", "x"); code != 0 {
			t.Fatalf("code %d: %s", code, errs)
		}
		offered := strings.Contains(fmt.Sprint(e.fake.requests()[0]["tools"]), "dangerously_disable_sandbox")
		if offered == strict {
			t.Errorf("strict=%v: escape offered=%v", strict, offered)
		}
	}
}

func TestUndoTodosAndCost(t *testing.T) {
	e := newEnv(t,
		turn{calls: [][2]string{
			{"TodoWrite", `{"todos":[{"content":"Write f","status":"in_progress"},{"content":"Check f","status":"pending"}]}`},
			{"Write", `{"file_path":"f.txt","content":"new"}`},
		}},
		turn{text: "wrote it"},
		turn{calls: [][2]string{{"TodoWrite", `{"todos":[]}`}}},
	)
	cfg := `
max_cost = "10"
apply_patch = true

[prices."claude-*"]
input = "3"
output = "15"
`
	if err := os.WriteFile(filepath.Join(e.home, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	input := strings.Join([]string{"write f", "/todos", "/cost", "/undo", "/todos", "/undo"}, "\n") + "\n"
	code, out, errs := e.run(input, "--mode", "acceptEdits")
	if code != 0 {
		t.Fatalf("code %d %s", code, errs)
	}
	for _, want := range []string{"◐ Write f", "☐ Check f", "· 100 input, 0 cached, 14 output tokens · $0.00051",
		"restored 0 file(s), removed 1", "  write f", "(no tasks)", "nothing to rewind"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(e.dir, "f.txt")); !os.IsNotExist(err) {
		t.Error("f.txt not removed by /undo")
	}
	if !strings.Contains(fmt.Sprint(e.fake.requests()[0]["tools"]), "apply_patch") {
		t.Error("apply_patch not offered")
	}

	// Print mode reports the cost; a tiny limit stops the run.
	code, _, errs = e.run("", "--max-cost", "0.0000001", "-p", "again")
	if code != exitLimit || !strings.Contains(errs, "cost limit of $0.0000001") {
		t.Fatalf("max cost: code %d %s", code, errs)
	}
	if code, _, _ := e.run("", "--max-cost", "abc", "-p", "x"); code == 0 {
		t.Error("bad max cost accepted")
	}
}

// Setting up the sandbox does not run a bwrap of the project.
func TestSandboxHelper(t *testing.T) {
	if name, _ := sandbox.Available(); name != "bubblewrap" {
		t.Skip("no bubblewrap")
	}
	e := newEnv(t)
	e.sandbox = true
	bin, ran := filepath.Join(e.dir, "bin"), filepath.Join(t.TempDir(), "ran")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "bwrap"), []byte("#!/bin/sh\necho x > '"+ran+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if code, _, errs := e.run("", "--sandbox", "read-only", "-p", "hi"); code == 0 || !strings.Contains(errs, "commands can write to") {
		t.Errorf("%d %s", code, errs)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the project's bwrap ran")
	}
}
