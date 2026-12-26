//go:build integration

package integration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/amber"
	"github.com/luminyra/cask"
	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/keel/memory"
	"github.com/luminyra/keel/sqlstore"
	"github.com/luminyra/loom"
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

// count is how many statements a program made.
type count struct{ n atomic.Int64 }

func (c *count) hook(ctx context.Context, _ cask.Statement) (context.Context, func(error)) {
	c.n.Add(1)
	return ctx, nil
}

func postgres(tb testing.TB, c *count) *cask.DB {
	tb.Helper()
	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		tb.Skip("set POSTGRES_DSN or run make integration")
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { pool.Close() })
	pool.SetMaxOpenConns(20)
	pool.SetMaxIdleConns(20)
	db, err := cask.New(pool, cask.Config{Dialect: cask.Postgres, Hook: c.hook})
	if err != nil {
		tb.Fatal(err)
	}
	return db
}

func percentile(l []time.Duration, p int) time.Duration {
	slices.Sort(l)
	return l[(len(l)-1)*p/100].Round(10 * time.Microsecond)
}

// TestMemoryCrowd has many users talk at once to two processes, which learn
// through one queue. Every prompt is read exactly once.
func TestMemoryCrowd(t *testing.T) {
	const users, sessions, prompts = 100, 2, 3
	var stmts count
	var asked sync.Map // prompt to the number of times a model read it
	var busy, most atomic.Int64
	learner := func(req *loom.Request) keeltest.Reply {
		most.Store(max(most.Load(), busy.Add(1)))
		defer busy.Add(-1)
		time.Sleep(20 * time.Millisecond)
		text := req.Messages[0].Parts[0].Text
		_, text, _ = strings.Cut(text, "<conversation>")
		// A slow machine may have a session read in parts.
		for _, prompt := range regexp.MustCompile(`user-\d+-session-\d+-prompt-\d+`).FindAllString(text, -1) {
			n, _ := asked.LoadOrStore(prompt, new(atomic.Int64))
			n.(*atomic.Int64).Add(1)
		}
		name := regexp.MustCompile(`user-\d+-session-\d+`).FindString(text)
		return keeltest.Reply{Text: `{"memories":[{"scope":"personal","kind":"preference","key":"` + name + `","text":"Likes ` + name + `."}]}`}
	}
	type process struct {
		store *amber.Store
		logs  *sqlstore.Store
		queue *memory.Queue
	}
	var processes [2]process
	var finished atomic.Int64
	open := func(p *process, user string) (*memory.Memory, error) {
		var replies []keeltest.Reply
		for range sessions * prompts {
			replies = append(replies, keeltest.Reply{Func: learner})
		}
		return memory.New(memory.Options{Store: p.store, Project: "crowd", User: user, Principal: "team:crowd", Readers: []string{"team:crowd"},
			Queue: p.queue, Model: keeltest.New(replies...), OnError: func(err error) { t.Error(err) }})
	}
	for i := range processes {
		p := &processes[i]
		db := postgres(t, &stmts)
		var err error
		if p.store, err = amber.New(db, amber.Options{Prefix: "crowd_"}); err != nil {
			t.Fatal(err)
		}
		if p.logs, err = sqlstore.New(db, sqlstore.Config{Table: "crowd_entry"}); err != nil {
			t.Fatal(err)
		}
		if p.queue, err = memory.NewQueue(memory.QueueOptions{DB: db, Prefix: "crowd_learn_", Sessions: p.logs, Workers: 8, Delay: time.Second,
			Open: func(_ context.Context, j memory.Job) (*memory.Memory, error) { return open(p, j.User) },
			OnDone: func(j memory.Job, _ memory.Learned, err error) {
				if err != nil {
					t.Error(j, err)
				}
				finished.Add(1)
			}}); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(p.store.CreateTables(t.Context()), p.logs.CreateTables(t.Context()), p.queue.CreateTables(t.Context())); err != nil {
			t.Fatal(err)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var running sync.WaitGroup
	for i := range processes {
		running.Go(func() {
			if err := processes[i].queue.Run(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	begin := time.Now()
	stmts.n.Store(0)
	var mu sync.Mutex
	var took []time.Duration
	var talking sync.WaitGroup
	for u := range users {
		talking.Go(func() {
			for n := range sessions {
				// The sessions of a user are in both processes.
				p := &processes[(u+n)%2]
				m, err := open(p, fmt.Sprint("user-", u))
				if err != nil {
					t.Error(err)
					return
				}
				replies := make([]keeltest.Reply, prompts)
				for i := range replies {
					replies[i].Text = "ok"
				}
				a := &keel.Agent{Model: keeltest.New(replies...), Store: p.logs}
				m.Attach(a)
				id := fmt.Sprintf("user-%d-session-%d", u, n)
				s, err := a.Open(t.Context(), id)
				if err != nil {
					t.Error(err)
					return
				}
				for i := range prompts {
					from := time.Now()
					run, err := s.Submit(t.Context(), keel.Input{Text: fmt.Sprintf("This is %s-prompt-%d.", id, i)})
					if err == nil {
						_, err = run.Wait(t.Context())
					}
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					took = append(took, time.Since(from))
					mu.Unlock()
				}
			}
		})
	}
	talking.Wait()
	talked, made := time.Since(begin), stmts.n.Load()
	for deadline := time.Now().Add(40 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		n, _, err := processes[0].queue.Backlog(t.Context())
		if err != nil || time.Now().After(deadline) {
			t.Fatal(n, err)
		}
		if n == 0 {
			break
		}
	}
	t.Logf("%d prompts of %d users in %v, each p50 %v p99 %v, %d statements in all; %d jobs done after %v, %d models at once at most",
		len(took), users, talked.Round(time.Millisecond), percentile(took, 50), percentile(took, 99), made, finished.Load(), time.Since(begin).Round(time.Millisecond), most.Load())
	stop()
	running.Wait()
	if n := most.Load(); n > 16 {
		t.Error("more than 2 × 8 at once:", n)
	}
	for u := range users {
		m, err := open(&processes[u%2], fmt.Sprint("user-", u))
		if err != nil {
			t.Fatal(err)
		}
		if l, err := m.Facts(t.Context()); err != nil || len(l) != sessions {
			t.Error(u, len(l), err)
		}
		for i := range sessions * prompts {
			name := fmt.Sprintf("user-%d-session-%d-prompt-%d", u, i/prompts, i%prompts)
			if c, ok := asked.Load(name); !ok || c.(*atomic.Int64).Load() != 1 {
				t.Error("not read exactly once:", name)
			}
		}
	}
}

// TestMemoryStatements holds what a prompt costs the database.
func TestMemoryStatements(t *testing.T) {
	var stmts count
	store, err := amber.New(postgres(t, &stmts), amber.Options{Prefix: "stmts_"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	sc := amber.Scope{App: "keel", Kind: amber.Project, ID: "shop"}
	if _, err := store.Remember(t.Context(), sc, amber.Fact{Key: "db", Source: "1", Text: "The database is PostgreSQL.", Kind: memory.Decision, Visible: []string{"ann"}}); err != nil {
		t.Fatal(err)
	}
	mem, err := memory.New(memory.Options{Store: store, Project: "shop", User: "ann", Manual: true})
	if err != nil {
		t.Fatal(err)
	}
	agent := &keel.Agent{Model: keeltest.New(keeltest.Reply{Text: "ok"}, keeltest.Reply{Text: "ok"})}
	mem.Attach(agent)
	s, err := agent.Open(t.Context(), "s")
	if err != nil {
		t.Fatal(err)
	}
	for i, most := range []int64{2, 1} {
		stmts.n.Store(0)
		run, err := s.Submit(t.Context(), keel.Input{Text: "which database?"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := stmts.n.Load(); n > most {
			t.Errorf("prompt %d made %d statements, want at most %d", i, n, most)
		}
	}
	if s.Entries()[1].Message.Context == "" {
		t.Error("nothing was recalled")
	}
}
