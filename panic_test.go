package keel_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

// faulty panics once in the part of a run that a test names.
type faulty struct {
	keel.Store
	*keeltest.Model
	armed atomic.Pointer[string]
}

func (f *faulty) trip(at string) {
	if p := f.armed.Load(); p != nil && *p == at && f.armed.CompareAndSwap(p, nil) {
		panic("boom at " + at)
	}
}

func (f *faulty) Info() keel.ModelInfo { f.trip("info"); return f.Model.Info() }

func (f *faulty) Stream(ctx context.Context, req *loom.Request, fn func(loom.Event) error) (*loom.Response, error) {
	f.trip("model")
	return f.Model.Stream(ctx, req, fn)
}

func (f *faulty) Append(ctx context.Context, id string, entries ...keel.Entry) error {
	for _, e := range entries {
		f.trip("store " + string(e.Kind))
		if e.Run != nil && e.Run.End {
			f.trip("store end")
		}
	}
	return f.Store.Append(ctx, id, entries...)
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// A panic ends its run with an error. The session goes on, no call with side
// effects is repeated, and other sessions do not notice.
func TestRunPanic(t *testing.T) {
	for _, tt := range []struct {
		at      string
		done    bool // the run had finished its work
		unknown bool // the call may have had its effect
	}{
		{at: "model"}, {at: "info"}, {at: "before request"}, {at: "before tool"}, {at: "approve"},
		{at: "stop hook"},
		{at: "store " + string(keel.KindToolStart)},
		{at: "store " + string(keel.KindToolResult), unknown: true},
		{at: "store end", done: true},
		{at: "event " + string(keel.EventRunStarted)},
		{at: "event " + string(keel.EventToolStarted), unknown: true},
		{at: "event " + string(keel.EventToolCompleted)},
		{at: "event " + string(keel.EventMessage)},
		{at: "event " + string(keel.EventRunCompleted), done: true},
	} {
		t.Run(tt.at, func(t *testing.T) {
			var writes atomic.Int32
			f := &faulty{Store: keel.NewMemoryStore(), Model: keeltest.New(
				keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("write", `{"text":"x"}`)}},
				keeltest.Reply{Text: "first"}, keeltest.Reply{Text: "second"}, keeltest.Reply{Text: "third"})}
			f.Model.ModelInfo.Window = 1 << 20
			log := new(syncBuffer)
			a := &keel.Agent{Model: f, Store: f, Tools: []keel.Tool{counter(&writes, false)}, Logger: slog.New(slog.NewTextHandler(log, nil)),
				Policy: keel.Policy{Approver: keel.ApproverFunc(func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
					f.trip("approve")
					return keel.Decision{Allow: true}, nil
				})},
				Hooks: keel.Hooks{
					BeforeRequest: []func(context.Context, *keel.Session, *loom.Request){func(context.Context, *keel.Session, *loom.Request) { f.trip("before request") }},
					BeforeTool:    []func(context.Context, *keel.Call) keel.ToolVerdict{func(context.Context, *keel.Call) keel.ToolVerdict { f.trip("before tool"); return keel.ToolVerdict{} }},
					Stop:          []func(context.Context, *keel.Session, *keel.Message) string{func(context.Context, *keel.Session, *keel.Message) string { f.trip("stop hook"); return "" }},
				}}
			s := open(t, a, "s")
			ends := 0
			var mu sync.Mutex
			s.Subscribe(func(e keel.Event) { f.trip("event " + string(e.Type)) })
			s.Subscribe(func(e keel.Event) {
				if e.Type == keel.EventRunCompleted {
					mu.Lock()
					ends++
					mu.Unlock()
				}
			})
			f.armed.Store(&tt.at)
			out := submit(t, s, "go")
			if f.armed.Load() != nil {
				t.Fatal("never got there")
			}
			if tt.done != (out.Status == keel.StatusDone) || !tt.done && (out.Status != keel.StatusFailed || !strings.Contains(out.Error, "boom at "+tt.at)) {
				t.Fatalf("outcome %+v", out)
			}
			if got := log.String(); !strings.Contains(got, "boom at") || !strings.Contains(got, "panic_test.go") {
				t.Errorf("stack is not logged: %q", got)
			}
			if s.Busy() || len(s.Pending()) != 0 {
				t.Error("session is not idle")
			}
			calls, results := 0, 0
			for _, e := range s.Entries() {
				if e.Kind == keel.KindMessage {
					calls += len(e.Message.ToolCalls())
				} else if e.Kind == keel.KindToolResult {
					results++
				}
			}
			if calls != results {
				t.Errorf("%d calls have %d results", calls, results)
			}
			before := writes.Load()
			if before > 1 {
				t.Errorf("%d writes", before)
			}
			for _, e := range s.Entries() {
				if e.Kind == keel.KindToolResult && e.Result.Unknown != tt.unknown {
					t.Errorf("result %+v", e.Result)
				}
			}
			if out := submit(t, s, "again"); out.Status != keel.StatusDone {
				t.Fatalf("session is unusable: %+v", out)
			}
			mu.Lock()
			defer mu.Unlock()
			if ends != 2 {
				t.Errorf("%d ends reported", ends)
			}
			// The log is that of an idle session too.
			if r, err := open(t, a, "s").Resume(t.Context()); err != nil || r != nil && tt.at != "store end" {
				t.Errorf("reopened session resumes %v, %v", r, err)
			}
		})
	}
}

// Input that waits during a run survives the run's panic.
func TestRunPanicKeepsQueue(t *testing.T) {
	gate, entered := make(chan struct{}), make(chan struct{})
	block := keel.Func(keel.ToolSpec{Name: "block", ReadOnly: true, Schema: jsontext.Value(`{"type":"object"}`)},
		func(context.Context, *keel.Call, echoArgs) (keel.Result, error) {
			close(entered)
			<-gate
			return keel.Text("ok"), nil
		})
	f := &faulty{Store: keel.NewMemoryStore(), Model: keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("block", `{}`)}}, keeltest.Reply{Text: "done"})}
	s := open(t, &keel.Agent{Model: f, Store: f, Tools: []keel.Tool{block}}, "s")
	r, err := s.Submit(t.Context(), keel.Input{Text: "one"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	for _, text := range []string{"two", "three"} {
		if _, err := s.Submit(t.Context(), keel.Input{Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	at := "store " + string(keel.KindMessage) // while it takes the queue in
	f.armed.Store(&at)
	close(gate)
	if out := wait(t, r); out.Status != keel.StatusFailed {
		t.Fatal(out)
	}
	if q := s.Queue(); len(q) != 2 {
		t.Fatalf("queue %+v", q)
	}
	r, err = s.Resume(t.Context())
	if err != nil || r == nil {
		t.Fatal(r, err)
	}
	if out := wait(t, r); out.Status != keel.StatusDone {
		t.Fatal(out)
	}
	var got []string
	for _, m := range s.Messages() {
		if m.Role == loom.RoleUser {
			for _, p := range m.Parts {
				if p.Text != "" {
					got = append(got, p.Text)
				}
			}
		}
	}
	if !slices.Equal(got, []string{"one", "two", "three"}) {
		t.Fatalf("messages %q", got)
	}
}
