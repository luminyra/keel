package memory_test

import (
	"context"
	"fmt"

	"github.com/luminyra/amber"
	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/keel/memory"
	_ "modernc.org/sqlite"
)

func Example() {
	ctx := context.Background()
	store, err := amber.Open(ctx, ":memory:")
	if err != nil {
		panic(err)
	}
	defer store.Close()
	mem, err := memory.New(memory.Options{Store: store, Project: "shop", User: "ann"})
	if err != nil {
		panic(err)
	}
	agent := &keel.Agent{Model: keeltest.New(
		keeltest.Reply{Text: "Noted."},
		// What the model answers when it is asked what to keep.
		keeltest.Reply{Text: `{"memories":[{"scope":"project","kind":"decision","key":"database","text":"The shop uses PostgreSQL."}]}`},
	)}
	mem.Attach(agent)

	session, err := agent.Open(ctx, "monday")
	if err != nil {
		panic(err)
	}
	run, err := session.Submit(ctx, keel.Input{Text: "We go with PostgreSQL for the shop."})
	if err != nil {
		panic(err)
	}
	if _, err := run.Wait(ctx); err != nil {
		panic(err)
	}
	learned, err := mem.Learn(ctx, session)
	fmt.Println(learned.Stored, err)
	// Output: [project/database] <nil>
}
