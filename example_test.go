package keel_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

type shoutIn struct {
	Text string `json:"text"`
}

// The model calls a tool, reads its result and answers.
func Example() {
	ctx := context.Background()
	shout := keel.Func(keel.ToolSpec{
		Name:        "shout",
		Description: "Upper-cases text.",
		Schema:      []byte(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
		ReadOnly:    true,
	}, func(ctx context.Context, call *keel.Call, in shoutIn) (keel.Result, error) {
		return keel.Text(strings.ToUpper(in.Text)), nil
	})

	// keeltest scripts the model; use keel/model for a real provider.
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("shout", `{"text":"ahoy"}`)}},
		keeltest.Reply{Text: "The tool says AHOY."},
	)
	agent := &keel.Agent{Model: m, Tools: []keel.Tool{shout}}
	s, err := agent.Open(ctx, "demo")
	if err != nil {
		panic(err)
	}
	s.Subscribe(func(e keel.Event) {
		if e.Type == keel.EventToolCompleted {
			fmt.Println("tool:", e.Result.Text())
		}
	})
	run, err := s.Submit(ctx, keel.Input{Text: "Shout ahoy."})
	if err != nil {
		panic(err)
	}
	out, err := run.Wait(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(out.Status, out.Text)
	// Output:
	// tool: AHOY
	// done The tool says AHOY.
}

// A call that needs approval waits; the run ends with StatusWaiting until
// someone decides, here in the same process.
func ExampleSession_Resolve() {
	ctx := context.Background()
	write := keel.Func(keel.ToolSpec{
		Name:   "deploy",
		Schema: []byte(`{"type":"object"}`),
	}, func(ctx context.Context, call *keel.Call, in struct{}) (keel.Result, error) {
		return keel.Text("deployed"), nil
	})
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("deploy", `{}`)}},
		keeltest.Reply{Text: "Deployed."},
	)
	agent := &keel.Agent{
		Model: m,
		Tools: []keel.Tool{write},
		Policy: keel.Policy{Approver: keel.ApproverFunc(func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
			return keel.Decision{}, keel.ErrPending // ask a person later
		})},
	}
	s, _ := agent.Open(ctx, "deploys")
	run, _ := s.Submit(ctx, keel.Input{Text: "Deploy it."})
	out, _ := run.Wait(ctx)
	fmt.Println(out.Status, len(s.Pending()))

	run, _ = s.Resolve(ctx, keel.Decision{ID: s.Pending()[0].ID, Allow: true, By: "ops"})
	out, _ = run.Wait(ctx)
	fmt.Println(out.Status, out.Text)
	// Output:
	// waiting 1
	// done Deployed.
}
