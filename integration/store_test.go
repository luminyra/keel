package integration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/keel/sqlstore"
	"github.com/luminyra/loom"
)

// database opens a pool for one test.
type database struct {
	dialect cask.Dialect
	open    func(t *testing.T) *sql.DB
}

var tableSeq atomic.Int64

// store returns a store on a fresh table, with its schema applied twice
// to show that it is idempotent.
func (d database) store(t *testing.T) (*sqlstore.Store, *cask.DB) {
	t.Helper()
	db, err := cask.New(d.open(t), cask.Config{Dialect: d.dialect})
	if err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("keel_t%d_%d", time.Now().UnixNano()%1e9, tableSeq.Add(1))
	s, err := sqlstore.New(db, sqlstore.Config{Table: table})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		for _, stmt := range s.Schema() {
			if _, err := db.Exec(t.Context(), stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
	}
	t.Cleanup(func() { _, _ = db.Exec(context.Background(), "DROP TABLE "+table) })
	return s, db
}

func (d database) suite(t *testing.T) {
	t.Run("entries", d.testEntries)
	t.Run("list", d.testList)
	t.Run("list many", d.testListMany)
	t.Run("session", d.testSession)
	t.Run("errors", d.testErrors)
}

func (d database) testEntries(t *testing.T) {
	ctx := t.Context()
	s, _ := d.store(t)
	if es, err := s.Load(ctx, "missing"); err != nil || len(es) != 0 {
		t.Fatalf("missing session: %v %v", es, err)
	}
	if err := s.Append(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	big := strings.Repeat("x\u0000é", 40000) // larger than MySQL's TEXT, with NUL
	first := []keel.Entry{
		{ID: "e1", Time: now, Kind: keel.KindRun, Run: &keel.RunMark{ID: "r1"}},
		{ID: "e2", Time: now, Kind: keel.KindMessage, Message: &keel.Message{Role: keel.User, Parts: []loom.Part{loom.Text("hello"), loom.Text(big)}}},
	}
	if err := s.Append(ctx, "s1", first...); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, "s1", keel.Entry{ID: "e3", Kind: keel.KindMessage,
		Message: &keel.Message{Role: keel.Assistant, Parts: []loom.Part{loom.Text("hi")}, Usage: loom.Usage{Input: 3, Output: 1}}}); err != nil {
		t.Fatal(err)
	}
	es, err := s.Load(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 3 || es[0].Run.ID != "r1" || !es[1].Time.Equal(now) || es[1].Message.Parts[1].Text != big ||
		es[2].Message.Text() != "hi" || es[2].Message.Usage.Input != 3 {
		t.Fatalf("loaded %d entries: %+v", len(es), es[0])
	}
	if err := s.Append(ctx, "bad id!", first...); err == nil {
		t.Fatal("invalid session ID accepted")
	}
}

func (d database) testList(t *testing.T) {
	ctx := t.Context()
	s, _ := d.store(t)
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	add := func(id string, at time.Time, entries ...keel.Entry) {
		for i := range entries {
			entries[i].Time = at
		}
		if err := s.Append(ctx, id, entries...); err != nil {
			t.Fatal(err)
		}
	}
	msg := func(role keel.Role, meta, text string) keel.Entry {
		return keel.Entry{Kind: keel.KindMessage, Message: &keel.Message{Role: role, Meta: meta, Parts: []loom.Part{loom.Text(text)}}}
	}
	add("old", t0, msg(keel.User, "", "fix   the\nbuild"))
	add("new", t0.Add(time.Hour), msg(keel.User, "summary", "a summary"), msg(keel.User, "", strings.Repeat("long ", 30)))
	add("bare", t0.Add(30*time.Minute), keel.Entry{Kind: keel.KindRun, Run: &keel.RunMark{ID: "r"}})
	infos, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 3 || infos[0].ID != "new" || infos[1].ID != "bare" || infos[2].ID != "old" {
		t.Fatalf("order %+v", infos)
	}
	if infos[2].Title != "fix the build" || !strings.HasSuffix(infos[0].Title, "…") || infos[1].Title != "" || !infos[2].Updated.Equal(t0) {
		t.Fatalf("titles %+v", infos)
	}
}

// testListMany lists more sessions than List returns, with one statement.
func (d database) testListMany(t *testing.T) {
	ctx := t.Context()
	s, db := d.store(t)
	msg := func(role keel.Role, meta, text string, at time.Time) keel.Entry {
		return keel.Entry{Kind: keel.KindMessage, Time: at, Message: &keel.Message{Role: role, Meta: meta, Parts: []loom.Part{loom.Text(text)}}}
	}
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	const sessions = 1003
	err := db.Tx(ctx, func(ctx context.Context) error {
		for i := range sessions {
			at := t0.Add(time.Duration(i/2) * time.Second) // pairs share a time
			entries := []keel.Entry{{Kind: keel.KindRun, Time: at, Run: &keel.RunMark{ID: "r"}}, msg(keel.User, "", fmt.Sprint("title ", i), at), msg(keel.Assistant, "", "answer", at)}
			switch i {
			case sessions - 1: // the title is the eighth message
				entries = nil
				for range 7 {
					entries = append(entries, msg(keel.User, "summary", "s", at))
				}
				entries = append(entries, msg(keel.User, "", "eighth", at), msg(keel.User, "", "ninth", at))
			case sessions - 2: // no title in the first eight messages
				entries = nil
				for range 8 {
					entries = append(entries, msg(keel.User, "summary", "s", at))
				}
				entries = append(entries, msg(keel.User, "", "ninth", at))
			}
			if err := s.Append(ctx, fmt.Sprintf("s%04d", i), entries...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	statements := 0
	counted, err := cask.New(db.Pool(), cask.Config{Dialect: d.dialect, Hook: func(ctx context.Context, _ cask.Statement) (context.Context, func(error)) {
		statements++
		return ctx, func(error) {}
	}})
	if err != nil {
		t.Fatal(err)
	}
	s, err = sqlstore.New(counted, sqlstore.Config{Table: tableOf(t, s)})
	if err != nil {
		t.Fatal(err)
	}
	infos, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if statements != 1 {
		t.Errorf("%d statements", statements)
	}
	if len(infos) != 1000 {
		t.Fatalf("%d sessions", len(infos))
	}
	// Newest first, then by ID: s1002 is alone, then s1000 and s1001.
	for i, want := range []keel.SessionInfo{{ID: "s1002", Title: "eighth"}, {ID: "s1000", Title: "title 1000"}, {ID: "s1001"}, {ID: "s0998", Title: "title 998"}} {
		if infos[i].ID != want.ID || infos[i].Title != want.Title {
			t.Errorf("session %d = %+v, want %+v", i, infos[i], want)
		}
	}
	if last := infos[999]; last.ID != "s0002" || last.Title != "title 2" || !last.Updated.Equal(t0.Add(time.Second)) {
		t.Errorf("last session %+v", last)
	}
}

// testSession runs an agent on the store, across a restart with input
// still queued.
func (d database) testSession(t *testing.T) {
	ctx := t.Context()
	s, _ := d.store(t)
	never := make(chan struct{})
	started := make(chan struct{})
	m1 := keeltest.New(keeltest.Reply{Func: func(*loom.Request) keeltest.Reply {
		close(started)
		return keeltest.Reply{Wait: never}
	}})
	s1, err := (&keel.Agent{Model: m1, Store: s}).Open(ctx, "chat")
	if err != nil {
		t.Fatal(err)
	}
	r1, err := s1.Submit(ctx, keel.Input{Text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := s1.Submit(ctx, keel.Input{Text: "second"}); err != nil {
		t.Fatal(err)
	}

	m2 := keeltest.New(keeltest.Reply{Text: "both done"})
	s2, err := (&keel.Agent{Model: m2, Store: s}).Open(ctx, "chat")
	if err != nil {
		t.Fatal(err)
	}
	if q := s2.Queue(); len(q) != 1 || q[0].Message.Text() != "second" {
		t.Fatalf("queue %+v", q)
	}
	r2, err := s2.Resume(ctx)
	if err != nil || r2 == nil {
		t.Fatal(r2, err)
	}
	out, err := r2.Wait(ctx)
	if err != nil || out.Status != keel.StatusDone || out.Text != "both done" {
		t.Fatalf("outcome %+v %v", out, err)
	}
	// Stop the first process's run before the table goes away.
	s1.Abort()
	if _, err := r1.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	infos, err := s.List(ctx)
	if err != nil || len(infos) != 1 || infos[0].Title != "first" {
		t.Fatalf("list %+v %v", infos, err)
	}
}

func (d database) testErrors(t *testing.T) {
	ctx := t.Context()
	s, db := d.store(t)
	if _, err := sqlstore.New(nil, sqlstore.Config{}); !errors.Is(err, sqlstore.ErrInvalid) {
		t.Fatalf("nil DB: %v", err)
	}
	for _, table := range []string{"a.b.c", "bad-name", "1abc", "a.", strings.Repeat("t", 49)} {
		if _, err := sqlstore.New(db, sqlstore.Config{Table: table}); !errors.Is(err, sqlstore.ErrInvalid) {
			t.Errorf("table %q: %v", table, err)
		}
	}
	other, _ := cask.New(db.Pool(), cask.Config{Dialect: cask.MySQL(nil)})
	if d.dialect.Name() != "mysql" {
		if _, err := sqlstore.New(other, sqlstore.Config{Table: "x.keel_entry"}); err != nil {
			t.Fatal(err)
		}
	}
	// A corrupt row is an error, not a silent skip.
	if err := s.Append(ctx, "c", keel.Entry{ID: "1", Kind: keel.KindRun, Run: &keel.RunMark{ID: "r"}}); err != nil {
		t.Fatal(err)
	}
	table := tableOf(t, s)
	if _, err := db.Exec(ctx, "UPDATE "+table+" SET data = @d WHERE session_id = @s", cask.Args{"d": "{not json", "s": "c"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(ctx, "c"); err == nil {
		t.Fatal("corrupt row loaded")
	}
	// A missing table fails every operation.
	if _, err := db.Exec(ctx, "DROP TABLE "+table); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(ctx, "c"); err == nil {
		t.Error("load without table")
	}
	if err := s.Append(ctx, "c", keel.Entry{ID: "x", Kind: keel.KindRun}); err == nil {
		t.Error("append without table")
	}
	if _, err := s.List(ctx); err == nil {
		t.Error("list without table")
	}
}

// tableOf reads the table name from the schema.
func tableOf(t *testing.T, s *sqlstore.Store) string {
	t.Helper()
	f := strings.Fields(s.Schema()[0])
	return f[5] // CREATE TABLE IF NOT EXISTS <name> (
}
