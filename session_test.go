package keel_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

type echoArgs struct {
	Text string `json:"text"`
}

// echo is a read-only tool that returns its text.
func echo() keel.Tool {
	return keel.Func(keel.ToolSpec{Name: "echo", ReadOnly: true, Schema: jsontext.Value(`{"type":"object"}`)},
		func(_ context.Context, _ *keel.Call, in echoArgs) (keel.Result, error) {
			return keel.Text("echo: " + in.Text), nil
		})
}

// counter is a tool with side effects that counts its runs.
func counter(n *atomic.Int32, idempotent bool) keel.Tool {
	return keel.Func(keel.ToolSpec{Name: "write", Idempotent: idempotent},
		func(_ context.Context, _ *keel.Call, in echoArgs) (keel.Result, error) {
			n.Add(1)
			return keel.Result{Content: []loom.Part{loom.Text("wrote " + in.Text)}, Details: map[string]int{"n": int(n.Load())}}, nil
		})
}

func wait(t *testing.T, r *keel.Run) keel.Outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := r.Wait(ctx)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	return out
}

func open(t *testing.T, a *keel.Agent, id string) *keel.Session {
	t.Helper()
	s, err := a.Open(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func submit(t *testing.T, s *keel.Session, text string) keel.Outcome {
	t.Helper()
	r, err := s.Submit(t.Context(), keel.Input{Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return wait(t, r)
}

func TestPromptAnswer(t *testing.T) {
	m := keeltest.New(keeltest.Reply{Text: "hello there", Thinking: "hmm"})
	a := &keel.Agent{Model: m, System: "be brief", Store: keel.NewFileStore(t.TempDir())}
	s := open(t, a, "s1")
	var mu sync.Mutex
	var types []keel.EventType
	var text strings.Builder
	stop := s.Subscribe(func(e keel.Event) {
		mu.Lock()
		defer mu.Unlock()
		types = append(types, e.Type)
		if e.Type == keel.EventTextDelta {
			text.WriteString(e.Text)
		}
	})
	defer stop()
	out := submit(t, s, "hi")
	if out.Status != keel.StatusDone || out.Text != "hello there" || out.Turns != 1 || out.Usage.Output != 10 {
		t.Fatalf("outcome = %+v", out)
	}
	mu.Lock()
	want := []keel.EventType{keel.EventRunStarted, keel.EventUserMessage, keel.EventTurnStarted, keel.EventThinkingDelta,
		keel.EventTextDelta, keel.EventTextDelta, keel.EventMessage, keel.EventTurnCompleted, keel.EventRunCompleted}
	if !slices.Equal(types, want) || text.String() != "hello there" {
		t.Errorf("events = %v, text %q", types, text.String())
	}
	mu.Unlock()
	req := m.Requests()[0]
	if req.System[0].Text != "be brief" || len(req.Messages) != 1 || req.Messages[0].Parts[0].Text != "hi" || !req.Stream {
		t.Errorf("request = %+v", req)
	}
	// The log survives a reopen.
	s2 := open(t, a, "s1")
	es := s2.Entries()
	if len(es) != 4 || es[0].Kind != keel.KindRun || es[3].Run == nil || !es[3].Run.End {
		t.Fatalf("entries = %+v", es)
	}
	msgs := s2.Messages()
	if len(msgs) != 2 || msgs[1].Parts[0].Kind != loom.PartThinking || msgs[1].Parts[0].Signature.Value != "sig" {
		t.Errorf("messages = %+v", msgs)
	}
	if s2.Busy() || s2.ID() != "s1" || s2.Agent() != a || s2.Model() != keel.Model(m) {
		t.Error("accessors")
	}
}

func TestToolLoopAndApprovals(t *testing.T) {
	var n atomic.Int32
	m := keeltest.New(
		keeltest.Reply{Text: "running", Calls: []loom.ToolCall{
			keeltest.Call("echo", `{"text":"a"}`),
			keeltest.Call("write", `{"text":"b"}`),
			keeltest.Call("missing", `{}`),
		}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{"text":"c"}`)}},
		keeltest.Reply{Text: "done"},
	)
	var asked []string
	approver := keel.ApproverFunc(func(_ context.Context, req keel.ApprovalRequest) (keel.Decision, error) {
		asked = append(asked, string(req.Call.Args))
		if len(asked) == 1 {
			return keel.Decision{Allow: true}, nil
		}
		return keel.Decision{Allow: false, Reason: "not now"}, nil
	})
	a := &keel.Agent{Model: m, Tools: []keel.Tool{echo(), counter(&n, false)}, Policy: keel.Policy{Approver: approver}}
	s := open(t, a, "s")
	var results []string
	s.Subscribe(func(e keel.Event) {
		if e.Type == keel.EventToolCompleted {
			results = append(results, e.Result.Text())
		}
	})
	out := submit(t, s, "go")
	if out.Status != keel.StatusDone || out.Text != "done" || out.Turns != 3 {
		t.Fatalf("outcome %+v", out)
	}
	if n.Load() != 1 || len(asked) != 2 {
		t.Errorf("runs %d, asked %v", n.Load(), asked)
	}
	want := []string{"echo: a", "wrote b", `There is no tool named "missing".`, "The call was denied: not now"}
	if !slices.Equal(results, want) {
		t.Errorf("results = %q", results)
	}
	// Tool results follow their calls in one user message.
	msgs := s.Messages()
	if len(msgs) != 6 || len(msgs[2].Parts) != 3 || msgs[2].Parts[2].ToolResult == nil || !msgs[2].Parts[2].ToolResult.IsError {
		t.Fatalf("messages = %+v", msgs)
	}
	for _, e := range s.Entries() {
		if e.Kind == keel.KindToolResult && e.Result.Name == "write" && !e.Result.IsError && string(e.Result.Details) != `{"n":1}` {
			t.Errorf("details = %s", e.Result.Details)
		}
	}
}

func TestAlwaysAllowAddsRule(t *testing.T) {
	var n atomic.Int32
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{"text":"1"}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{"text":"2"}`)}},
		keeltest.Reply{Text: "ok"},
	)
	asked := 0
	approver := keel.ApproverFunc(func(_ context.Context, req keel.ApprovalRequest) (keel.Decision, error) {
		asked++
		if req.Suggest != "write" {
			t.Errorf("suggest = %q", req.Suggest)
		}
		return keel.Decision{Allow: true, Always: true}, nil
	})
	store := keel.NewMemoryStore()
	a := &keel.Agent{Model: m, Store: store, Tools: []keel.Tool{counter(&n, false)}, Policy: keel.Policy{Approver: approver}}
	s := open(t, a, "s")
	if out := submit(t, s, "x"); out.Status != keel.StatusDone || asked != 1 || n.Load() != 2 {
		t.Fatalf("out %+v asked %d runs %d", out, asked, n.Load())
	}
	// The rule is part of the session and comes back on reopen.
	m.Push(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{"text":"3"}`)}}, keeltest.Reply{Text: "ok"})
	s2 := open(t, a, "s")
	if out := submit(t, s2, "again"); out.Status != keel.StatusDone || asked != 1 || n.Load() != 3 {
		t.Fatalf("out %+v asked %d runs %d", out, asked, n.Load())
	}
}

func TestPendingApprovalAcrossProcesses(t *testing.T) {
	var n atomic.Int32
	dir := t.TempDir()
	newAgent := func(m keel.Model) *keel.Agent {
		return &keel.Agent{Model: m, Store: keel.NewFileStore(dir), Tools: []keel.Tool{echo(), counter(&n, false)},
			Policy: keel.Policy{Approver: keel.ApproverFunc(func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
				return keel.Decision{}, keel.ErrPending
			})}}
	}
	m1 := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{
		keeltest.Call("write", `{"text":"x"}`), keeltest.Call("echo", `{"text":"y"}`), keeltest.Call("write", `{"text":"z"}`)}})
	s := open(t, newAgent(m1), "p")
	var requested []keel.Event
	s.Subscribe(func(e keel.Event) {
		if e.Type == keel.EventApprovalRequested {
			requested = append(requested, e)
		}
	})
	out := submit(t, s, "do it")
	if out.Status != keel.StatusWaiting || len(out.Pending) != 2 || len(requested) != 2 || n.Load() != 0 {
		t.Fatalf("outcome %+v, requested %d", out, len(requested))
	}
	if r, err := s.Resume(t.Context()); r != nil || err != nil {
		t.Fatalf("resume while waiting = %v, %v", r, err)
	}
	// Another process picks the session up and decides.
	m2 := keeltest.New(keeltest.Reply{Text: "finished"})
	s2 := open(t, newAgent(m2), "p")
	pending := s2.Pending()
	if len(pending) != 2 || pending[0].Tool != "write" || string(pending[0].Args) != `{"text":"x"}` {
		t.Fatalf("pending = %+v", pending)
	}
	if _, err := s2.Resolve(t.Context(), keel.Decision{ID: "nope", Allow: true}); !errors.Is(err, keel.ErrNotPending) {
		t.Errorf("unknown approval: %v", err)
	}
	r, err := s2.Resolve(t.Context(), keel.Decision{ID: pending[0].ID, Allow: true, By: "ann"})
	if err != nil || r != nil {
		t.Fatalf("first resolve = %v, %v", r, err)
	}
	r, err = s2.Resolve(t.Context(), keel.Decision{ID: pending[1].ID, Allow: false})
	if err != nil || r == nil {
		t.Fatalf("second resolve = %v, %v", r, err)
	}
	out = wait(t, r)
	if out.Status != keel.StatusDone || out.Text != "finished" || n.Load() != 1 {
		t.Fatalf("outcome %+v runs %d", out, n.Load())
	}
	msgs := s2.Messages()
	res := msgs[2].Parts
	if len(res) != 3 || res[0].ToolResult.Content[0].Text != "wrote x" || res[1].ToolResult.Content[0].Text != "echo: y" ||
		res[2].ToolResult.Content[0].Text != "The user denied this call." {
		t.Errorf("results = %+v", res)
	}
}

// far is a tool whose files keel cannot look at. lead is where they are.
type far struct {
	keel.Tool
	lead *string
}

func (f far) Scope(*keel.Call) (keel.Scope, error) {
	return keel.Scope{Paths: []string{"/home/a"}, Aliases: []string{*f.lead}}, nil
}

// TestApprovalOfAliases: an approval holds only for the file that it was asked
// for, by all its names.
func TestApprovalOfAliases(t *testing.T) {
	for _, moves := range []bool{false, true} {
		var n atomic.Int32
		lead := "/work/a"
		deny, err := keel.ParseRule(keel.Deny, "write(//secret/**)")
		if err != nil {
			t.Fatal(err)
		}
		m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{"text":"x"}`)}}, keeltest.Reply{Text: "ok"})
		s := open(t, &keel.Agent{Model: m, Dir: "/home", Tools: []keel.Tool{far{counter(&n, false), &lead}}, Policy: keel.Policy{Rules: []keel.Rule{deny}, Approver: keel.ApproverFunc(
			func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
				return keel.Decision{}, keel.ErrPending
			})}}, "aliases")
		out := submit(t, s, "go")
		pending := s.Pending()
		if len(pending) != 1 || fmt.Sprint(pending[0].Paths) != "[/home/a /work/a]" {
			t.Fatalf("outcome %+v, pending %+v", out, pending)
		}
		if moves {
			lead = "/secret/a"
		}
		r, err := s.Resolve(t.Context(), keel.Decision{ID: pending[0].ID, Allow: true})
		if err != nil {
			t.Fatal(err)
		}
		if wait(t, r); (n.Load() == 1) == moves {
			t.Errorf("moved %v: ran %d times", moves, n.Load())
		}
	}
}

func TestSubmitWhileWaitingDeniesPending(t *testing.T) {
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{}`)}},
		keeltest.Reply{Text: "ok, something else"},
	)
	var n atomic.Int32
	a := &keel.Agent{Model: m, Tools: []keel.Tool{counter(&n, false)}, Policy: keel.Policy{Approver: keel.ApproverFunc(
		func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
			return keel.Decision{}, keel.ErrPending
		})}}
	s := open(t, a, "w")
	if out := submit(t, s, "first"); out.Status != keel.StatusWaiting {
		t.Fatal(out)
	}
	out := submit(t, s, "never mind")
	if out.Status != keel.StatusDone || n.Load() != 0 || len(s.Pending()) != 0 {
		t.Fatalf("outcome %+v", out)
	}
	msgs := m.Requests()[1].Messages
	last := msgs[len(msgs)-1]
	if last.Parts[0].ToolResult == nil || !strings.Contains(last.Parts[0].ToolResult.Content[0].Text, "new message") || last.Parts[1].Text != "never mind" {
		t.Errorf("last message = %+v", last)
	}
}

func TestParallelReadOnly(t *testing.T) {
	var running, peak atomic.Int32
	slow := keel.Func(keel.ToolSpec{Name: "slow", ReadOnly: true}, func(_ context.Context, _ *keel.Call, in echoArgs) (keel.Result, error) {
		if v := running.Add(1); v > peak.Load() {
			peak.Store(v)
		}
		time.Sleep(30 * time.Millisecond)
		running.Add(-1)
		return keel.Text(in.Text), nil
	})
	m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{
		keeltest.Call("slow", `{"text":"1"}`), keeltest.Call("slow", `{"text":"2"}`), keeltest.Call("slow", `{"text":"3"}`)}},
		keeltest.Reply{Text: "ok"})
	s := open(t, &keel.Agent{Model: m, Tools: []keel.Tool{slow}}, "par")
	submit(t, s, "go")
	if peak.Load() < 2 {
		t.Errorf("peak concurrency %d", peak.Load())
	}
	res := s.Messages()[2].Parts
	for i, p := range res {
		if p.ToolResult.Content[0].Text != fmt.Sprint(i+1) {
			t.Errorf("result %d = %+v", i, p.ToolResult)
		}
	}
}

func TestCrashRecovery(t *testing.T) {
	for _, idem := range []bool{false, true} {
		t.Run(fmt.Sprint("idempotent=", idem), func(t *testing.T) {
			ctx := t.Context()
			store := keel.NewMemoryStore()
			call := loom.ToolCall{ID: "c1", Name: "write", Args: jsontext.Value(`{"text":"q"}`)}
			_ = store.Append(ctx, "c",
				keel.Entry{ID: "1", Kind: keel.KindRun, Run: &keel.RunMark{ID: "run_1"}},
				keel.Entry{ID: "2", Kind: keel.KindMessage, Message: &keel.Message{Role: keel.User, Parts: []loom.Part{loom.Text("go")}}},
				keel.Entry{ID: "3", Kind: keel.KindMessage, Message: &keel.Message{Role: keel.Assistant, Model: "test-model", Dialect: "test",
					Parts: []loom.Part{{Kind: loom.PartToolCall, ToolCall: &call}}, Stop: "tool use"}},
				keel.Entry{ID: "4", Kind: keel.KindToolStart, Tool: &keel.ToolMark{CallID: "c1", Name: "write"}},
			)
			var n atomic.Int32
			m := keeltest.New(keeltest.Reply{Text: "recovered"})
			s := open(t, &keel.Agent{Model: m, Store: store, Tools: []keel.Tool{counter(&n, idem)}}, "c")
			r, err := s.Resume(ctx)
			if err != nil || r == nil || r.ID != "run_1" {
				t.Fatalf("resume = %v, %v", r, err)
			}
			out := wait(t, r)
			if out.Status != keel.StatusDone || out.Text != "recovered" {
				t.Fatalf("outcome %+v", out)
			}
			var res *keel.ToolResult
			for _, e := range s.Entries() {
				if e.Kind == keel.KindToolResult {
					res = e.Result
				}
			}
			if idem {
				if n.Load() != 1 || res.Unknown || res.Text() != "wrote q" {
					t.Errorf("rerun: n=%d res=%+v", n.Load(), res)
				}
			} else if n.Load() != 0 || !res.Unknown || !res.IsError {
				t.Errorf("unknown: n=%d res=%+v", n.Load(), res)
			}
			if r, err := s.Resume(ctx); r != nil || err != nil {
				t.Errorf("second resume = %v %v", r, err)
			}
		})
	}
}

func TestResumeUnansweredInput(t *testing.T) {
	ctx := t.Context()
	store := keel.NewMemoryStore()
	_ = store.Append(ctx, "u",
		keel.Entry{ID: "1", Kind: keel.KindRun, Run: &keel.RunMark{ID: "run_9"}},
		keel.Entry{ID: "2", Kind: keel.KindMessage, Message: &keel.Message{Role: keel.User, Parts: []loom.Part{loom.Text("hi")}, RequestID: "r1"}})
	m := keeltest.New(keeltest.Reply{Text: "hello"})
	s := open(t, &keel.Agent{Model: m, Store: store}, "u")
	// The same request after the crash finds the interrupted input.
	r, err := s.Submit(ctx, keel.Input{Text: "hi", RequestID: "r1"})
	if err != nil || wait(t, r).Status != keel.StatusAborted {
		t.Fatalf("dup before resume = %v %v", r, err)
	}
	r, err = s.Resume(ctx)
	if err != nil || r == nil {
		t.Fatal(r, err)
	}
	if out := wait(t, r); out.Text != "hello" {
		t.Fatal(out)
	}
	r, _ = s.Submit(ctx, keel.Input{Text: "hi", RequestID: "r1"})
	if out := wait(t, r); out.Text != "hello" || r.ID != "run_9" {
		t.Errorf("dup after = %+v", out)
	}
	if len(m.Requests()) != 1 {
		t.Errorf("requests = %d", len(m.Requests()))
	}
}

func TestAbort(t *testing.T) {
	block := make(chan struct{})
	m := keeltest.New(keeltest.Reply{Text: "partial answer", Wait: block})
	s := open(t, &keel.Agent{Model: m}, "ab")
	started := make(chan struct{})
	var once sync.Once
	var streamed strings.Builder
	s.Subscribe(func(e keel.Event) {
		// Abort only once the whole reply has streamed, so the partial
		// message is deterministic.
		if e.Type == keel.EventTextDelta {
			streamed.WriteString(e.Text)
			if streamed.String() == "partial answer" {
				once.Do(func() { close(started) })
			}
		}
	})
	r, err := s.Submit(t.Context(), keel.Input{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if !s.Busy() {
		t.Error("not busy")
	}
	if _, err := s.Resume(t.Context()); !errors.Is(err, keel.ErrBusy) {
		t.Errorf("resume while busy: %v", err)
	}
	if err := s.Compact(t.Context(), ""); !errors.Is(err, keel.ErrBusy) {
		t.Errorf("compact while busy: %v", err)
	}
	if err := s.SetModel(t.Context(), m); !errors.Is(err, keel.ErrBusy) {
		t.Errorf("set model while busy: %v", err)
	}
	s.Abort()
	out := wait(t, r)
	if out.Status != keel.StatusAborted {
		t.Fatalf("outcome %+v", out)
	}
	es := s.Entries()
	var last *keel.Message
	for _, e := range es {
		if e.Kind == keel.KindMessage {
			last = e.Message
		}
	}
	if last.Role != keel.Assistant || last.Stop != "aborted" || last.Text() != "partial answer" {
		t.Errorf("last = %+v", last)
	}
	// The next run continues normally.
	m.Push(keeltest.Reply{Text: "fine"})
	if out := submit(t, s, "again"); out.Text != "fine" {
		t.Fatal(out)
	}
	s.Abort() // idle: no effect
}

func TestAbortDuringTool(t *testing.T) {
	entered := make(chan struct{})
	slow := keel.Func(keel.ToolSpec{Name: "slow", ReadOnly: true}, func(ctx context.Context, _ *keel.Call, _ echoArgs) (keel.Result, error) {
		close(entered)
		<-ctx.Done()
		return keel.Result{}, ctx.Err()
	})
	m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("slow", `{}`)}})
	s := open(t, &keel.Agent{Model: m, Tools: []keel.Tool{slow}}, "at")
	r, _ := s.Submit(t.Context(), keel.Input{Text: "x"})
	<-entered
	s.Abort()
	if out := wait(t, r); out.Status != keel.StatusAborted {
		t.Fatal(out)
	}
	m.Push(keeltest.Reply{Text: "ok"})
	submit(t, s, "next")
	res := s.Messages()[2].Parts[0].ToolResult
	if !res.IsError || !strings.Contains(res.Content[0].Text, "Aborted by the user") {
		t.Errorf("result = %+v", res)
	}
}

func TestSteeringAndFollowUp(t *testing.T) {
	gate := make(chan struct{})
	entered := make(chan struct{})
	tool := keel.Func(keel.ToolSpec{Name: "gate", ReadOnly: true}, func(context.Context, *keel.Call, echoArgs) (keel.Result, error) {
		close(entered)
		<-gate
		return keel.Text("opened"), nil
	})
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("gate", `{}`)}},
		keeltest.Reply{Text: "steered"},
		keeltest.Reply{Text: "followed"},
	)
	s := open(t, &keel.Agent{Model: m, Tools: []keel.Tool{tool}}, "st")
	ctx := t.Context()
	r, _ := s.Submit(ctx, keel.Input{Text: "start"})
	<-entered
	r2, _ := s.Submit(ctx, keel.Input{Text: "also this"})
	r3, _ := s.Submit(ctx, keel.Input{Text: "afterwards", FollowUp: true, RequestID: "f"})
	r4, _ := s.Submit(ctx, keel.Input{Text: "afterwards", FollowUp: true, RequestID: "f"})
	if r2 != r || r3 != r || r4 != r {
		t.Error("queued inputs should return the current run")
	}
	close(gate)
	out := wait(t, r)
	if out.Status != keel.StatusDone || out.Text != "followed" || out.Turns != 3 {
		t.Fatalf("outcome %+v", out)
	}
	reqs := m.Requests()
	second := reqs[1].Messages[len(reqs[1].Messages)-1]
	if len(second.Parts) != 2 || second.Parts[1].Text != "also this" {
		t.Errorf("steering message = %+v", second)
	}
	third := reqs[2].Messages[len(reqs[2].Messages)-1]
	if third.Parts[0].Text != "afterwards" {
		t.Errorf("follow-up = %+v", third)
	}
}

func TestQueuedAfterEndStartsNewRun(t *testing.T) {
	block := make(chan struct{})
	m := keeltest.New(keeltest.Reply{Text: "one", Wait: block}, keeltest.Reply{Text: "two"})
	s := open(t, &keel.Agent{Model: m, MaxTurns: 1}, "q")
	streaming := make(chan struct{})
	done := make(chan keel.Outcome, 1)
	var once sync.Once
	s.Subscribe(func(e keel.Event) {
		if e.Type == keel.EventTextDelta {
			once.Do(func() { close(streaming) })
		}
		if e.Type == keel.EventRunCompleted && e.Outcome.Text == "two" {
			done <- *e.Outcome
		}
	})
	r, _ := s.Submit(t.Context(), keel.Input{Text: "a"})
	<-streaming
	_, _ = s.Submit(t.Context(), keel.Input{Text: "b"})
	close(block)
	if out := wait(t, r); out.Text != "one" || out.Status != keel.StatusLimit {
		t.Fatalf("first %+v", out)
	}
	select {
	case out := <-done:
		if out.Status != keel.StatusDone {
			t.Fatal(out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queued input never ran")
	}
}

func TestLimitsAndErrors(t *testing.T) {
	boom := keel.Func(keel.ToolSpec{Name: "boom", ReadOnly: true}, func(context.Context, *keel.Call, echoArgs) (keel.Result, error) {
		panic("kaboom")
	})
	fail := keel.Func(keel.ToolSpec{Name: "fail", ReadOnly: true}, func(context.Context, *keel.Call, echoArgs) (keel.Result, error) {
		return keel.Result{}, errors.New("disk full")
	})
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("boom", `{}`), keeltest.Call("fail", `{}`), keeltest.Call("fail", `{"bad":1}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("fail", `{}`)}},
	)
	s := open(t, &keel.Agent{Model: m, Tools: []keel.Tool{boom, fail}, MaxTurns: 2}, "lim")
	out := submit(t, s, "x")
	if out.Status != keel.StatusLimit || out.Turns != 2 {
		t.Fatalf("outcome %+v", out)
	}
	res := s.Messages()[2].Parts
	if !strings.Contains(res[0].ToolResult.Content[0].Text, "panic: kaboom") || res[1].ToolResult.Content[0].Text != "disk full" ||
		!strings.Contains(res[2].ToolResult.Content[0].Text, "invalid arguments") {
		t.Errorf("results %+v", res)
	}
	// A model error fails the run.
	m.Push(keeltest.Reply{Err: &loom.Error{Kind: loom.ErrorAuthentication, Message: "bad key"}})
	if out := submit(t, s, "y"); out.Status != keel.StatusFailed || !strings.Contains(out.Error, "bad key") {
		t.Fatalf("outcome %+v", out)
	}
	if _, err := s.Submit(t.Context(), keel.Input{}); err == nil {
		t.Error("empty input accepted")
	}
}

func TestTruncatedToolCalls(t *testing.T) {
	var n atomic.Int32
	m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{"text":"x"}`)}, Stop: loom.StopMaxTokens},
		keeltest.Reply{Text: "ok"})
	s := open(t, &keel.Agent{Model: m, Tools: []keel.Tool{counter(&n, false)}, Policy: keel.Policy{Mode: keel.ModeBypass}}, "tr")
	submit(t, s, "x")
	if n.Load() != 0 || !strings.Contains(s.Messages()[2].Parts[0].ToolResult.Content[0].Text, "cut off") {
		t.Error("truncated call ran")
	}
}

func TestHooks(t *testing.T) {
	var n atomic.Int32
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{"text":"orig"}`), keeltest.Call("echo", `{"text":"e"}`)}},
		keeltest.Reply{Text: "first stop"},
		keeltest.Reply{Text: "second stop"},
	)
	stops := 0
	var sawReq bool
	a := &keel.Agent{Model: m, Tools: []keel.Tool{counter(&n, false), echo()}, Hooks: keel.Hooks{
		Prompt: []func(context.Context, *keel.Session, *keel.Input) error{func(_ context.Context, _ *keel.Session, in *keel.Input) error {
			if in.Text == "forbidden" {
				return errors.New("blocked")
			}
			in.Text += "!"
			return nil
		}},
		BeforeTool: []func(context.Context, *keel.Call) keel.ToolVerdict{
			func(_ context.Context, c *keel.Call) keel.ToolVerdict {
				if c.Name == "write" {
					return keel.ToolVerdict{Effect: keel.Allow, Args: jsontext.Value(`{"text":"hooked"}`)}
				}
				return keel.ToolVerdict{Effect: keel.Deny, Reason: "no echo"}
			},
		},
		AfterTool: []func(context.Context, *keel.Call, *keel.Result){func(_ context.Context, _ *keel.Call, r *keel.Result) {
			r.Content = append(r.Content, loom.Text(" (checked)"))
		}},
		BeforeRequest: []func(context.Context, *keel.Session, *loom.Request){func(_ context.Context, _ *keel.Session, r *loom.Request) {
			sawReq = true
			r.Temperature = new(float64)
		}},
		Stop: []func(context.Context, *keel.Session, *keel.Message) string{func(_ context.Context, _ *keel.Session, last *keel.Message) string {
			stops++
			if last.Text() == "first stop" {
				return "keep going"
			}
			return ""
		}},
	}}
	s := open(t, a, "h")
	if _, err := s.Submit(t.Context(), keel.Input{Text: "forbidden"}); err == nil {
		t.Error("prompt hook did not block")
	}
	out := submit(t, s, "go")
	if out.Status != keel.StatusDone || out.Text != "second stop" || stops != 2 || !sawReq || n.Load() != 1 {
		t.Fatalf("outcome %+v stops %d", out, stops)
	}
	msgs := s.Messages()
	if msgs[0].Parts[0].Text != "go!" {
		t.Errorf("prompt = %q", msgs[0].Parts[0].Text)
	}
	res := msgs[2].Parts
	if res[0].ToolResult.Content[0].Text != "wrote hooked" || res[0].ToolResult.Content[1].Text != " (checked)" ||
		res[1].ToolResult.Content[0].Text != "The call was denied: no echo" {
		t.Errorf("results %+v", res)
	}
	if msgs[4].Parts[0].Text != "keep going" {
		t.Errorf("stop hook message %+v", msgs[4])
	}
}

func TestDeniedWithoutApprover(t *testing.T) {
	var n atomic.Int32
	m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{}`)}}, keeltest.Reply{Text: "ok"})
	s := open(t, &keel.Agent{Model: m, Tools: []keel.Tool{counter(&n, false)}}, "d")
	submit(t, s, "x")
	if n.Load() != 0 || !strings.Contains(s.Messages()[2].Parts[0].ToolResult.Content[0].Text, "no one can approve") {
		t.Error("ran without approval")
	}
}

func TestApproverError(t *testing.T) {
	var n atomic.Int32
	m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{}`)}}, keeltest.Reply{Text: "ok"})
	a := &keel.Agent{Model: m, Tools: []keel.Tool{counter(&n, false)}, Policy: keel.Policy{Approver: keel.ApproverFunc(
		func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
			return keel.Decision{}, errors.New("ui gone")
		})}}
	s := open(t, a, "ae")
	submit(t, s, "x")
	if !strings.Contains(s.Messages()[2].Parts[0].ToolResult.Content[0].Text, "ui gone") {
		t.Error("approver error not reported")
	}
}

func TestSetModelDropsForeignThinking(t *testing.T) {
	m1 := keeltest.New(keeltest.Reply{Text: "one", Thinking: "secret", Calls: []loom.ToolCall{{ID: "call.1/x", Name: "echo", Args: jsontext.Value(`{"text":"q"}`)}}},
		keeltest.Reply{Text: "after"})
	m2 := keeltest.New(keeltest.Reply{Text: "two"})
	m2.ModelInfo = keel.ModelInfo{Name: "claude-x", Dialect: "anthropic"}
	store := keel.NewMemoryStore()
	a := &keel.Agent{Model: m1, Store: store, Tools: []keel.Tool{echo()}, System: "sys",
		Resolve: func(name string) (keel.Model, error) {
			if name == "claude-x" {
				return m2, nil
			}
			return nil, errors.New("unknown")
		}}
	s := open(t, a, "sw")
	submit(t, s, "a")
	if err := s.SetModel(t.Context(), m2); err != nil {
		t.Fatal(err)
	}
	// Reopening keeps the switched model.
	s = open(t, a, "sw")
	if s.Model().Info().Name != "claude-x" {
		t.Fatal("model not restored")
	}
	submit(t, s, "b")
	req := m2.Requests()[0]
	asst := req.Messages[1]
	for _, p := range asst.Parts {
		if p.Kind == loom.PartThinking {
			t.Error("foreign thinking sent")
		}
		if p.Kind == loom.PartToolCall && (p.ToolCall.ID == "call.1/x" || len(p.ToolCall.ID) > 64) {
			t.Errorf("tool ID not sanitized: %q", p.ToolCall.ID)
		}
	}
	if req.Messages[2].Parts[0].ToolResult.CallID != asst.Parts[1].ToolCall.ID {
		t.Error("result ID does not match call ID")
	}
	if req.System[0].Cache == nil || req.Tools[0].Cache == nil {
		t.Error("anthropic cache breakpoints missing")
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Parts[len(last.Parts)-1].Cache == nil {
		t.Error("message breakpoint missing")
	}
	// An unknown recorded model fails Open.
	bad := &keel.Agent{Model: m1, Store: store, Resolve: func(string) (keel.Model, error) { return nil, errors.New("gone") }}
	if _, err := bad.Open(t.Context(), "sw"); err == nil {
		t.Error("expected error")
	}
}

func TestImagesForTextModels(t *testing.T) {
	m := keeltest.New(keeltest.Reply{Text: "ok"})
	m.ModelInfo.Images = false
	s := open(t, &keel.Agent{Model: m}, "img")
	r, _ := s.Submit(t.Context(), keel.Input{Text: "look", Parts: []loom.Part{{Kind: loom.PartImage, Media: &loom.Media{MIMEType: "image/png", Data: "AA=="}}}})
	wait(t, r)
	p := m.Requests()[0].Messages[0].Parts[1]
	if p.Kind != loom.PartText || !strings.Contains(p.Text, "omitted") {
		t.Errorf("part = %+v", p)
	}
}

func TestFork(t *testing.T) {
	ctx := t.Context()
	store := keel.NewFileStore(filepath.Join(t.TempDir(), "s"))
	m := keeltest.New(keeltest.Reply{Text: "a1"}, keeltest.Reply{Text: "a2"}, keeltest.Reply{Text: "b2"})
	a := &keel.Agent{Model: m, Store: store}
	s := open(t, a, "base")
	submit(t, s, "q1")
	submit(t, s, "q2")
	var cut string
	for _, e := range s.Entries() {
		if e.Kind == keel.KindMessage && e.Message.Text() == "q2" {
			cut = e.ID
		}
	}
	f, err := a.Fork(ctx, "base", "branch", cut)
	if err != nil {
		t.Fatal(err)
	}
	if out := submit(t, f, "q2b"); out.Text != "b2" {
		t.Fatal(out)
	}
	if len(f.Messages()) != 4 || f.Messages()[2].Parts[0].Text != "q2b" {
		t.Errorf("fork messages %+v", f.Messages())
	}
	if _, err := a.Fork(ctx, "base", "branch", ""); err == nil {
		t.Error("fork over existing session")
	}
	if _, err := a.Fork(ctx, "base", "x", "nope"); err == nil {
		t.Error("fork at unknown entry")
	}
	if _, err := a.Fork(ctx, "base", "bad id", ""); err == nil {
		t.Error("invalid id")
	}
	if _, err := (&keel.Agent{Model: m}).Fork(ctx, "base", "y", ""); err == nil {
		t.Error("fork without store")
	}
	// Forking in the middle of a run closes it in the copy.
	var mid string
	for _, e := range s.Entries() {
		if e.Kind == keel.KindMessage && e.Message.Text() == "a1" {
			mid = e.ID
		}
	}
	g, err := a.Fork(ctx, "base", "mid", mid)
	if err != nil {
		t.Fatal(err)
	}
	// Its trailing question is still unanswered, so Resume answers it.
	m.Push(keeltest.Reply{Text: "again"})
	r, err := g.Resume(ctx)
	if err != nil || r == nil || wait(t, r).Text != "again" {
		t.Errorf("resume fork = %v, %v", r, err)
	}
	infos, err := store.List(ctx)
	if err != nil || len(infos) != 3 || infos[0].Title == "" {
		t.Errorf("list = %+v %v", infos, err)
	}
}

func TestOpenErrors(t *testing.T) {
	if _, err := (&keel.Agent{}).Open(t.Context(), "x"); !errors.Is(err, keel.ErrNoModel) {
		t.Error(err)
	}
	if _, err := (&keel.Agent{Model: keeltest.New()}).Open(t.Context(), "../x"); err == nil {
		t.Error("bad id accepted")
	}
}

func TestAppendCustom(t *testing.T) {
	m := keeltest.New(keeltest.Reply{Text: "ok"})
	s := open(t, &keel.Agent{Model: m}, "cu")
	if err := s.Append(t.Context(), "note", map[string]string{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(t.Context(), "bad", func() {}); err == nil {
		t.Error("unmarshalable data accepted")
	}
	submit(t, s, "x")
	if len(m.Requests()[0].Messages) != 1 {
		t.Error("custom entry reached the model")
	}
	e := s.Entries()[0]
	if e.Kind != keel.KindCustom || string(e.Custom.Data) != `{"k":"v"}` {
		t.Errorf("entry %+v", e)
	}
}

// blockedSession returns a session on store st whose run is stuck in a
// model request until the test ends, as if the process were about to die.
func blockedSession(t *testing.T, st keel.Store, id string) *keel.Session {
	t.Helper()
	never := make(chan struct{})
	started := make(chan struct{})
	m := keeltest.New(keeltest.Reply{Func: func(*loom.Request) keeltest.Reply {
		close(started)
		return keeltest.Reply{Wait: never}
	}})
	s := open(t, &keel.Agent{Model: m, Store: st}, id)
	r, err := s.Submit(t.Context(), keel.Input{Text: "a"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	t.Cleanup(func() {
		_, _ = r.Wait(context.Background())
	})
	t.Cleanup(func() {
		// The run must not outlive the test; the session's entries are
		// written after the test has looked at the store.
		s.Abort()
	})
	return s
}

func TestQueuedInputSurvivesRestart(t *testing.T) {
	st := keel.NewFileStore(t.TempDir())
	s1 := blockedSession(t, st, "q")
	ctx := t.Context()
	var queuedEvents atomic.Int32
	s1.Subscribe(func(e keel.Event) {
		if e.Type == keel.EventInputQueued {
			queuedEvents.Add(1)
		}
	})
	if _, err := s1.Submit(ctx, keel.Input{Text: "b", RequestID: "req-b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Submit(ctx, keel.Input{Text: "c", FollowUp: true}); err != nil {
		t.Fatal(err)
	}
	if q := s1.Queue(); len(q) != 2 || q[0].Message.Text() != "b" || !q[1].FollowUp || queuedEvents.Load() != 2 {
		t.Fatalf("queue = %+v, events %d", q, queuedEvents.Load())
	}

	// Another process opens the session: the queue is still there.
	m := keeltest.New(keeltest.Reply{Text: "A and B"}, keeltest.Reply{Text: "C"})
	s2 := open(t, &keel.Agent{Model: m, Store: st}, "q")
	if q := s2.Queue(); len(q) != 2 || q[1].Message.Text() != "c" {
		t.Fatalf("reopened queue = %+v", q)
	}
	r, err := s2.Resume(ctx)
	if err != nil || r == nil {
		t.Fatal(r, err)
	}
	if out := wait(t, r); out.Status != keel.StatusDone || out.Text != "C" {
		t.Fatalf("outcome %+v", out)
	}
	reqs := m.Requests()
	first := reqs[0].Messages[len(reqs[0].Messages)-1]
	if len(reqs) != 2 || len(first.Parts) != 2 || first.Parts[0].Text != "a" || first.Parts[1].Text != "b" {
		t.Fatalf("first request ends with %+v", first)
	}
	if last := reqs[1].Messages[len(reqs[1].Messages)-1]; last.Parts[0].Text != "c" {
		t.Fatalf("second request ends with %+v", last)
	}
	if len(s2.Queue()) != 0 {
		t.Fatal("queue not empty")
	}
	// Taken inputs are not replayed again.
	s3 := open(t, &keel.Agent{Model: keeltest.New(), Store: st}, "q")
	if len(s3.Queue()) != 0 {
		t.Fatalf("queue after reopen = %+v", s3.Queue())
	}
	// The request ID of a queued input still finds its run.
	r, err = s3.Submit(ctx, keel.Input{Text: "b again", RequestID: "req-b"})
	if err != nil || r == nil {
		t.Fatal(err)
	}
	if out := wait(t, r); out.Status != keel.StatusDone {
		t.Fatalf("dedupe outcome %+v", out)
	}
}

func TestQueuedRequestIDAfterRestart(t *testing.T) {
	st := keel.NewFileStore(t.TempDir())
	s1 := blockedSession(t, st, "qr")
	ctx := t.Context()
	if _, err := s1.Submit(ctx, keel.Input{Text: "b", RequestID: "req-b"}); err != nil {
		t.Fatal(err)
	}
	m := keeltest.New(keeltest.Reply{Text: "done"})
	s2 := open(t, &keel.Agent{Model: m, Store: st}, "qr")
	// A client that retries the queued input starts the run that takes it.
	r, err := s2.Submit(ctx, keel.Input{Text: "b", RequestID: "req-b"})
	if err != nil {
		t.Fatal(err)
	}
	if out := wait(t, r); out.Status != keel.StatusDone || len(m.Requests()) != 1 {
		t.Fatalf("outcome %+v", out)
	}
	last := m.Requests()[0].Messages
	if p := last[len(last)-1].Parts; len(p) != 2 || p[1].Text != "b" {
		t.Fatalf("request ends with %+v", p)
	}
}

func TestAbortDropsQueueDurably(t *testing.T) {
	st := keel.NewFileStore(t.TempDir())
	s1 := blockedSession(t, st, "qa")
	ctx := t.Context()
	if _, err := s1.Submit(ctx, keel.Input{Text: "b"}); err != nil {
		t.Fatal(err)
	}
	s1.Abort()
	if len(s1.Queue()) != 0 {
		t.Fatal("queue not dropped")
	}
	s2 := open(t, &keel.Agent{Model: keeltest.New(), Store: st}, "qa")
	if len(s2.Queue()) != 0 {
		t.Fatalf("queue after reopen = %+v", s2.Queue())
	}
	var dropped bool
	for _, e := range s2.Entries() {
		dropped = dropped || e.Kind == keel.KindDropped && len(e.Dropped) == 1
	}
	if !dropped {
		t.Fatal("no dropped entry")
	}
}

func TestSubmitStoresInputBeforeReturning(t *testing.T) {
	st := keel.NewMemoryStore()
	gate := make(chan struct{})
	m := keeltest.New(keeltest.Reply{Text: "hi", Wait: gate})
	s := open(t, &keel.Agent{Model: m, Store: st}, "sb")
	r, err := s.Submit(t.Context(), keel.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := st.Load(t.Context(), "sb")
	if len(entries) != 2 || entries[0].Kind != keel.KindRun || entries[1].Message.Text() != "hello" {
		t.Fatalf("entries = %+v", entries)
	}
	close(gate)
	wait(t, r)
}

type failingStore struct{ keel.MemoryStore }

func (f *failingStore) Append(context.Context, string, ...keel.Entry) error {
	return errors.New("disk full")
}

func TestSubmitStoreFailure(t *testing.T) {
	s := open(t, &keel.Agent{Model: keeltest.New(), Store: &failingStore{}}, "sf")
	if _, err := s.Submit(t.Context(), keel.Input{Text: "x"}); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatal(err)
	}
	if s.Busy() {
		t.Fatal("still busy")
	}
}

// texts returns the tool results of the session's log by call order.
func texts(s *keel.Session) []string {
	var out []string
	for _, e := range s.Entries() {
		if e.Kind == keel.KindToolResult {
			out = append(out, e.Result.Text())
		}
	}
	return out
}

func TestEndRunBeforeTool(t *testing.T) {
	var n atomic.Int32
	calls := 0
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{
			keeltest.Call("write", `{"text":"1"}`), keeltest.Call("write", `{"text":"2"}`), keeltest.Call("write", `{"text":"3"}`)}},
		keeltest.Reply{Text: "back"})
	a := &keel.Agent{Model: m, Tools: []keel.Tool{counter(&n, false)},
		// The first call is left waiting; the hook ends the run at the second.
		Policy: keel.Policy{Approver: keel.ApproverFunc(func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
			return keel.Decision{}, keel.ErrPending
		})},
		Hooks: keel.Hooks{BeforeTool: []func(context.Context, *keel.Call) keel.ToolVerdict{func(_ context.Context, c *keel.Call) keel.ToolVerdict {
			if calls++; calls == 2 {
				c.EndRun("over budget")
				c.EndRun("a later reason")
			}
			return keel.ToolVerdict{}
		}}}}
	s := open(t, a, "end")
	out := submit(t, s, "go")
	if out.Status != keel.StatusAborted || out.Error != "over budget" || len(out.Pending) != 0 || len(s.Pending()) != 0 {
		t.Fatalf("outcome %+v, pending %v", out, s.Pending())
	}
	if n.Load() != 0 || calls != 2 || len(m.Requests()) != 1 || len(texts(s)) != 3 {
		t.Fatalf("%d runs, %d hook calls, %d requests, results %q", n.Load(), calls, len(m.Requests()), texts(s))
	}
	if r, err := s.Resume(t.Context()); r != nil || err != nil {
		t.Fatalf("resume = %v, %v", r, err)
	}
	// The next input starts a run that does not pick up the calls.
	if out := submit(t, s, "go on"); out.Status != keel.StatusDone || out.Text != "back" || n.Load() != 0 {
		t.Fatalf("next run %+v, %d runs", out, n.Load())
	}
	if strings.Contains(fmt.Sprint(m.Requests()[1].Messages), "over budget") {
		t.Error("the model sees the reason")
	}
}

func TestEndRunAfterTool(t *testing.T) {
	var n atomic.Int32
	m := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{
		keeltest.Call("write", `{"text":"1"}`), keeltest.Call("write", `{"text":"2"}`)}})
	a := &keel.Agent{Model: m, Tools: []keel.Tool{counter(&n, false)}, Policy: keel.Policy{Mode: keel.ModeBypass},
		Hooks: keel.Hooks{AfterTool: []func(context.Context, *keel.Call, *keel.Result){func(_ context.Context, c *keel.Call, _ *keel.Result) {
			c.EndRun("enough")
		}}}}
	s := open(t, a, "end")
	out := submit(t, s, "go")
	if out.Status != keel.StatusAborted || out.Error != "enough" || n.Load() != 1 || len(m.Requests()) != 1 {
		t.Fatalf("outcome %+v, %d runs", out, n.Load())
	}
	if got := texts(s); len(got) != 2 || got[0] != "wrote 1" || !strings.Contains(got[1], "ended before") {
		t.Errorf("results = %q", got)
	}
	(&keel.Call{}).EndRun("outside a run")
}

func TestEndRunInSubagent(t *testing.T) {
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Task", `{"description":"d","prompt":"p"}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("echo", `{"text":"x"}`)}})
	a := &keel.Agent{Model: m, Tools: []keel.Tool{echo(), keel.TaskTool()},
		Hooks: keel.Hooks{BeforeTool: []func(context.Context, *keel.Call) keel.ToolVerdict{func(_ context.Context, c *keel.Call) keel.ToolVerdict {
			if c.Name == "echo" {
				c.EndRun("stop all")
			}
			return keel.ToolVerdict{}
		}}}}
	out := submit(t, open(t, a, "end"), "go")
	if out.Status != keel.StatusAborted || out.Error != "stop all" || len(m.Requests()) != 2 {
		t.Fatalf("outcome %+v, %d requests", out, len(m.Requests()))
	}
}
