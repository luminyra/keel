package keel_test

import (
	"context"
	"strings"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
	"github.com/luminyra/toll"
)

// prices charges $1000 per million input and $2000 per million output
// tokens of the test model: a default keeltest reply (100 in, 10 out)
// costs $0.12.
func prices(t *testing.T) *toll.Catalog {
	t.Helper()
	c, err := toll.NewCatalog([]toll.Entry{{Model: "test-model", Price: toll.Price{Rates: map[toll.Meter]toll.Rate{
		toll.InputTokens:  1000 * toll.DollarPerMillion,
		toll.OutputTokens: 2000 * toll.DollarPerMillion,
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const reply = 120 * toll.Milli

func TestCost(t *testing.T) {
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("echo", `{"text":"a"}`)}},
		keeltest.Reply{Text: "done"},
	)
	s := open(t, &keel.Agent{Model: m, Tools: []keel.Tool{echo()}, Prices: prices(t)}, "c")
	var turnCost toll.Amount
	s.Subscribe(func(e keel.Event) {
		if e.Type == keel.EventTurnCompleted {
			turnCost = e.Cost
		}
	})
	out := submit(t, s, "go")
	if out.Status != keel.StatusDone || out.Cost != 2*reply || turnCost != 2*reply || s.Cost() != 2*reply {
		t.Fatalf("outcome %+v, turn %v, session %v", out, turnCost, s.Cost())
	}
	if msgs := s.Entries(); msgs[len(msgs)-2].Message.Cost != reply {
		t.Errorf("message cost %v", msgs[len(msgs)-2].Message.Cost)
	}
	// Unknown models cost nothing.
	other := keeltest.New(keeltest.Reply{Text: "free"})
	other.ModelInfo.Name = "unpriced"
	s2 := open(t, &keel.Agent{Model: other, Prices: prices(t)}, "u")
	if out := submit(t, s2, "x"); out.Cost != 0 {
		t.Errorf("unpriced cost %v", out.Cost)
	}
}

func TestMaxCost(t *testing.T) {
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("echo", `{"text":"a"}`)}},
		keeltest.Reply{Text: "done"},
	)
	s := open(t, &keel.Agent{Model: m, Tools: []keel.Tool{echo()}, Prices: prices(t), MaxCost: 100 * toll.Milli}, "mc")
	out := submit(t, s, "go")
	if out.Status != keel.StatusLimit || !strings.Contains(out.Error, "cost limit of $0.1") || len(m.Requests()) != 1 {
		t.Fatalf("outcome %+v after %d requests", out, len(m.Requests()))
	}
	// The tool call of the first response still ran.
	if res := s.Messages()[2].Parts[0].ToolResult; res == nil || res.Content[0].Text != "echo: a" {
		t.Errorf("messages %+v", s.Messages())
	}
}

func TestSubagentCost(t *testing.T) {
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Task", `{"description":"look","prompt":"find","subagent_type":"general-purpose"}`)}},
		keeltest.Reply{Text: "found"}, // the subagent
		keeltest.Reply{Text: "thanks"},
	)
	s := open(t, &keel.Agent{Model: m, Tools: []keel.Tool{keel.TaskTool()}, Prices: prices(t), MaxCost: toll.Dollar}, "p")
	out := submit(t, s, "go")
	if out.Status != keel.StatusDone || out.Cost != 3*reply || s.Cost() != 2*reply {
		t.Fatalf("outcome %+v, session %v", out, s.Cost())
	}
}

func TestCompactionCost(t *testing.T) {
	m := keeltest.New(keeltest.Reply{Text: "a"}, keeltest.Reply{Text: "summary"})
	s := open(t, &keel.Agent{Model: m, Prices: prices(t)}, "cc")
	submit(t, s, "hello")
	if err := s.Compact(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if s.Cost() != 2*reply {
		t.Fatalf("session cost %v", s.Cost())
	}
}
