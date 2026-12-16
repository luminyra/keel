package keel_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

func TestAutoCompaction(t *testing.T) {
	big := strings.Repeat("x", 4000) // about 1000 tokens
	m := keeltest.New(
		keeltest.Reply{Text: "a1", Usage: loom.Usage{Input: 900, Output: 50}},
		keeltest.Reply{Text: "a2", Usage: loom.Usage{Input: 2600, Output: 50}},
		keeltest.Reply{Text: "## Goal\nsummary text"},
		keeltest.Reply{Text: "a3"},
	)
	m.ModelInfo.Window = 3000
	var compactHook int
	a := &keel.Agent{Model: m, Compaction: keel.CompactionConfig{Reserve: 500, KeepRecent: 600, Instructions: "keep names"},
		Hooks: keel.Hooks{Compact: []func(context.Context, *keel.Session) string{func(context.Context, *keel.Session) string {
			compactHook++
			return "hook says hi"
		}}}}
	s := open(t, a, "c")
	var compacted *keel.Compaction
	s.Subscribe(func(e keel.Event) {
		if e.Type == keel.EventCompacted {
			compacted = e.Compaction
		}
	})
	submit(t, s, "q1 "+big)
	submit(t, s, "q2 "+big)
	if out := submit(t, s, "q3"); out.Text != "a3" {
		t.Fatalf("outcome %+v", out)
	}
	if compacted == nil || compacted.Summary != "## Goal\nsummary text" || compactHook != 1 {
		t.Fatalf("compaction = %+v", compacted)
	}
	reqs := m.Requests()
	sum := reqs[2]
	if !strings.Contains(sum.System[0].Text, "keep names") || !strings.Contains(sum.System[0].Text, "hook says hi") ||
		!strings.Contains(sum.Messages[0].Parts[0].Text, "[User]: q1") {
		t.Errorf("summary request = %+v", sum)
	}
	last := reqs[3].Messages
	tail := last[len(last)-1].Parts
	if !strings.Contains(last[0].Parts[0].Text, "summary text") || tail[len(tail)-1].Text != "q3" {
		t.Errorf("after compaction = %+v", last)
	}
	for _, msg := range last {
		for _, p := range msg.Parts {
			if strings.HasPrefix(p.Text, "q1") {
				t.Error("compacted message still sent")
			}
		}
	}
}

func TestManualCompactAndOverflow(t *testing.T) {
	m := keeltest.New(
		keeltest.Reply{Text: "a1"},
		keeltest.Reply{Text: "a2"},
		keeltest.Reply{Text: "first summary"},
		// Overflow on the next request triggers one compaction and a retry.
		keeltest.Reply{Err: &loom.Error{Kind: loom.ErrorInvalidRequest, Message: "prompt is too long: 300000 tokens"}},
		keeltest.Reply{Text: "second summary"},
		keeltest.Reply{Text: "a4"},
	)
	s := open(t, &keel.Agent{Model: m, Compaction: keel.CompactionConfig{KeepRecent: 1}}, "mc")
	submit(t, s, "q1")
	submit(t, s, "q2")
	if err := s.Compact(context.Background(), "the API"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Requests()[2].System[0].Text, "Focus: the API") {
		t.Error("focus missing")
	}
	submit(t, s, "q3")
	submit(t, s, "q4")
	reqs := m.Requests()
	if !strings.Contains(reqs[4].Messages[0].Parts[0].Text, "[Earlier summary]\nfirst summary") {
		t.Errorf("second summary input = %q", reqs[4].Messages[0].Parts[0].Text)
	}
	if !strings.Contains(reqs[5].Messages[0].Parts[0].Text, "second summary") {
		t.Errorf("retry = %+v", reqs[5].Messages)
	}
}

func TestCompactErrors(t *testing.T) {
	m := keeltest.New(keeltest.Reply{Text: "a1"}, keeltest.Reply{Text: "  "}, keeltest.Reply{Err: errors.New("down")})
	s := open(t, &keel.Agent{Model: m}, "ce")
	if err := s.Compact(context.Background(), ""); err == nil {
		t.Error("empty session compacted")
	}
	submit(t, s, "q1")
	m.Push()
	// Only one user message: everything is kept, nothing to compact.
	if err := s.Compact(context.Background(), ""); err == nil {
		t.Error("compacted a single exchange")
	}
	m2 := keeltest.New(keeltest.Reply{Text: "a1"}, keeltest.Reply{Text: "a2"}, keeltest.Reply{Text: " "}, keeltest.Reply{Err: errors.New("down")})
	s2 := open(t, &keel.Agent{Model: m2}, "ce2")
	submit(t, s2, "q1")
	submit(t, s2, "q2")
	if err := s2.Compact(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "empty summary") {
		t.Errorf("empty summary: %v", err)
	}
	if err := s2.Compact(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "down") {
		t.Errorf("model error: %v", err)
	}
}

func TestOverflowDetection(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&loom.Error{Kind: loom.ErrorTooLarge}, true},
		{&loom.Error{Kind: loom.ErrorInvalidRequest, Message: "This model's maximum context length is 128000 tokens"}, true},
		{&loom.Error{Kind: loom.ErrorInvalidRequest, Message: "bad tool schema"}, false},
		{&loom.Error{Kind: loom.ErrorRateLimit, Message: "context window"}, false},
		{errors.New("context window"), false},
	} {
		if got := keel.IsContextOverflow(tc.err); got != tc.want {
			t.Errorf("%v: %v", tc.err, got)
		}
	}
}

func TestMessageJSON(t *testing.T) {
	call := &loom.ToolCall{ID: "c1", Name: "Read", Args: []byte(`{"file_path":"a"}`)}
	m := keel.Message{Role: keel.Assistant, Model: "m", Dialect: "anthropic", Stop: "tool use", Usage: loom.Usage{Input: 3},
		Parts: []loom.Part{
			{Kind: loom.PartThinking, Text: "t", Signature: loom.Signature{Origin: "anthropic", Value: "s"}},
			loom.Text("hi"),
			{Kind: loom.PartImage, Media: &loom.Media{MIMEType: "image/png", Data: "AA=="}},
			{Kind: loom.PartToolCall, ToolCall: call},
			{Kind: loom.PartToolResult, ToolResult: &loom.ToolResult{CallID: "c1", Name: "Read", IsError: true, Content: []loom.Part{loom.Text("no")}}},
			{Kind: loom.PartRedactedThinking, Signature: loom.Signature{Value: "r"}},
		}}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"type":"tool_call"`) || !strings.Contains(string(b), `"signature":"loom1:anthropic:s"`) {
		t.Errorf("json = %s", b)
	}
	var back keel.Message
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Parts) != 6 || back.Parts[0].Signature != m.Parts[0].Signature || back.Parts[3].ToolCall.Name != "Read" ||
		back.Parts[4].ToolResult.Content[0].Text != "no" || back.Text() != "hi" || len(back.ToolCalls()) != 1 {
		t.Errorf("round trip = %+v", back)
	}
	if err := json.Unmarshal([]byte(`{"role":"user","parts":[{"type":"hologram"}]}`), &back); err == nil {
		t.Error("unknown part type accepted")
	}
	if err := json.Unmarshal([]byte(`{"role":"user","parts":[{"type":"tool_result","content":[{"type":"x"}]}]}`), &back); err == nil {
		t.Error("unknown nested part accepted")
	}
	var r keel.ToolResult
	if err := json.Unmarshal([]byte(`{"call_id":"c","name":"n","content":[{"type":"x"}]}`), &r); err == nil {
		t.Error("unknown result part accepted")
	}
	if err := json.Unmarshal([]byte(`{"call_id":1}`), &r); err == nil {
		t.Error("bad result accepted")
	}
	if err := json.Unmarshal([]byte(`{"role":1}`), &back); err == nil {
		t.Error("bad message accepted")
	}
	var nilMsg *keel.Message
	if nilMsg.Text() != "" || nilMsg.ToolCalls() != nil {
		t.Error("nil message")
	}
}

func TestFileStoreRepair(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := keel.NewFileStore(dir)
	if es, err := st.Load(ctx, "none"); err != nil || es != nil {
		t.Fatal(es, err)
	}
	if err := st.Append(ctx, "s", keel.Entry{ID: "1", Kind: keel.KindCustom, Custom: &keel.CustomRecord{Type: "a"}}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "s.jsonl")
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"id":"2","kind":"cus`)
	_ = f.Close()
	es, err := st.Load(ctx, "s")
	if err != nil || len(es) != 1 {
		t.Fatalf("torn load = %v %v", es, err)
	}
	if err := st.Append(ctx, "s", keel.Entry{ID: "3", Kind: keel.KindCustom, Custom: &keel.CustomRecord{Type: "b"}}); err != nil {
		t.Fatal(err)
	}
	es, _ = st.Load(ctx, "s")
	if len(es) != 2 || es[1].ID != "3" {
		t.Fatalf("after repair = %+v", es)
	}
	_ = os.WriteFile(filepath.Join(dir, "bad.jsonl"), []byte("{nope}\n"), 0o600)
	if _, err := st.Load(ctx, "bad"); err == nil {
		t.Error("corrupt line accepted")
	}
	if _, err := st.Load(ctx, "../x"); err == nil {
		t.Error("bad id")
	}
	if err := st.Append(ctx, "../x"); err == nil {
		t.Error("bad id")
	}
	_ = os.Mkdir(filepath.Join(dir, "sub.jsonl"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600)
	infos, err := st.List(ctx)
	if err != nil || len(infos) != 2 {
		t.Errorf("list = %+v %v", infos, err)
	}
	if infos, err := keel.NewFileStore(filepath.Join(dir, "missing")).List(ctx); err != nil || infos != nil {
		t.Error(infos, err)
	}
	if keel.ValidSessionID("") || keel.ValidSessionID(".x") || !keel.ValidSessionID("a.b-c_1") {
		t.Error("ValidSessionID")
	}
	ms := keel.NewMemoryStore()
	_ = ms.Append(ctx, "m", keel.Entry{Kind: keel.KindMessage, Message: &keel.Message{Role: keel.User, Parts: []loom.Part{loom.Text(strings.Repeat("long ", 30))}}})
	_ = ms.Append(ctx, "n")
	infos, _ = ms.List(ctx)
	if len(infos) != 2 || !strings.HasSuffix(infos[1].Title, "…") && !strings.HasSuffix(infos[0].Title, "…") {
		t.Errorf("memory list = %+v", infos)
	}
}

func TestSubagent(t *testing.T) {
	ctx := context.Background()
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{
			keeltest.Call("Task", `{"description":"look","prompt":"find x","subagent_type":"explore"}`),
			keeltest.Call("Task", `{"description":"bad","prompt":"y","subagent_type":"nope"}`),
		}},
		// The subagent's own turns.
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("echo", `{"text":"inside"}`)}},
		keeltest.Reply{Text: "x is in main.go"},
		keeltest.Reply{Text: "thanks"},
	)
	store := keel.NewMemoryStore()
	a := &keel.Agent{Model: m, Store: store, System: "parent", Tools: []keel.Tool{echo(),
		keel.TaskTool(keel.Subagent{Name: "explore", Description: "searches", System: "you explore", Tools: []string{"echo"}})}}
	s := open(t, a, "parent")
	var progress []string
	s.Subscribe(func(e keel.Event) {
		if e.Type == keel.EventToolProgress {
			progress = append(progress, e.Text)
		}
	})
	if out := submit(t, s, "where is x?"); out.Text != "thanks" {
		t.Fatalf("outcome %+v", out)
	}
	res := s.Messages()[2].Parts
	if res[0].ToolResult.Content[0].Text != "x is in main.go" || !strings.Contains(res[1].ToolResult.Content[0].Text, "unknown subagent_type") {
		t.Errorf("results %+v", res)
	}
	child := m.Requests()[1]
	if child.System[0].Text != "you explore" || len(child.Tools) != 1 || child.Tools[0].Name != "echo" {
		t.Errorf("child request = %+v", child)
	}
	if len(progress) != 1 || progress[0] != "echo" {
		t.Errorf("progress = %v", progress)
	}
	infos, _ := store.List(ctx)
	if len(infos) != 2 {
		t.Errorf("sessions = %+v", infos)
	}
	var details keel.TaskDetails
	for _, e := range s.Entries() {
		if e.Kind == keel.KindToolResult && !e.Result.IsError {
			_ = json.Unmarshal(e.Result.Details, &details)
		}
	}
	if details.Status != keel.StatusDone || details.Turns != 2 || !strings.HasPrefix(details.Session, "parent.task-") {
		t.Errorf("details = %+v", details)
	}
}

func TestSubagentOutcomes(t *testing.T) {
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Task", `{"description":"a","prompt":"loop"}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("echo", `{}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Task", `{"description":"b","prompt":"fail"}`)}},
		keeltest.Reply{Err: errors.New("model down")},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Task", `{"description":"c","prompt":"  "}`)}},
		keeltest.Reply{Text: "end"},
	)
	a := &keel.Agent{Model: m, Tools: []keel.Tool{echo(), keel.TaskTool(keel.Subagent{Name: "general-purpose", MaxTurns: 1})}}
	s := open(t, a, "p2")
	if out := submit(t, s, "go"); out.Text != "end" {
		t.Fatal(out)
	}
	var texts []string
	for _, e := range s.Entries() {
		if e.Kind == keel.KindToolResult {
			texts = append(texts, e.Result.Text())
		}
	}
	if len(texts) != 3 || !strings.Contains(texts[0], "turn limit") || !strings.Contains(texts[1], "model down") || !strings.Contains(texts[2], "prompt is empty") {
		t.Errorf("results = %q", texts)
	}
	// Outside a session the tool refuses.
	if _, err := keel.TaskTool().Run(context.Background(), &keel.Call{Args: []byte(`{"description":"d","prompt":"p"}`)}); err == nil {
		t.Error("ran outside a session")
	}
}
