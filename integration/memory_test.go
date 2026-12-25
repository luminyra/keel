//go:build integration

package integration

import (
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/luminyra/amber"
	"github.com/luminyra/cask"
	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/keel/memory"
)

// TestMemoryPostgres learns in one process and recalls in another, for a
// teammate.
func TestMemoryPostgres(t *testing.T) {
	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set POSTGRES_DSN or run make integration")
	}
	// ask sends a prompt as user, from a process of its own.
	ask := func(user, prompt string, learn string) string {
		t.Helper()
		pool, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		db, err := cask.New(pool, cask.Config{Dialect: cask.Postgres})
		if err != nil {
			t.Fatal(err)
		}
		store, err := amber.New(db, amber.Options{Prefix: "memtest_"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateTables(t.Context()); err != nil {
			t.Fatal(err)
		}
		mem, err := memory.New(memory.Options{Store: store, Project: "shop", User: user, Principal: "team:shop",
			Readers: []string{"team:shop"}, Model: keeltest.New(keeltest.Reply{Text: learn})})
		if err != nil {
			t.Fatal(err)
		}
		agent := &keel.Agent{Model: keeltest.New(keeltest.Reply{Text: "ok"})}
		mem.Attach(agent)
		s, err := agent.Open(t.Context(), user)
		if err != nil {
			t.Fatal(err)
		}
		run, err := s.Submit(t.Context(), keel.Input{Text: prompt})
		if err != nil {
			t.Fatal(err)
		}
		if out, err := run.Wait(t.Context()); err != nil || out.Status != keel.StatusDone {
			t.Fatal(out, err)
		}
		if _, err := mem.Learn(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		return s.Entries()[1].Message.Context
	}
	ask("ann", "数据库用 PostgreSQL", `{"memories":[{"scope":"project","kind":"decision","key":"db","text":"项目的数据库用 PostgreSQL。"},`+
		`{"scope":"personal","kind":"preference","key":"style","text":"Ann likes short answers."}]}`)
	got := ask("bob", "新服务应该用什么数据库？", `{"memories":[]}`)
	if !strings.Contains(got, "项目的数据库用 PostgreSQL。") || strings.Contains(got, "Ann") {
		t.Fatal(got)
	}
}
