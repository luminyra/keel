package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/amber"
	"github.com/luminyra/cask"
	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

// service is a program with a queue, a clock and one learning model.
type service struct {
	t     *testing.T
	db    *cask.DB
	store *amber.Store
	logs  *keel.MemoryStore
	q     *Queue
	model keel.Model

	mu   sync.Mutex
	now  time.Time
	done []string
	gone bool // Open finds no user
}

func newService(t *testing.T, model keel.Model, o QueueOptions) *service {
	t.Helper()
	pool, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	pool.SetMaxOpenConns(1)
	db, err := cask.New(pool, cask.Config{Dialect: cask.SQLite})
	if err != nil {
		t.Fatal(err)
	}
	v := &service{t: t, db: db, store: newStore(t), logs: keel.NewMemoryStore(), model: model, now: time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)}
	o.DB, o.Sessions, o.Now = db, v.logs, v.clock
	o.Open = func(_ context.Context, j Job) (*Memory, error) {
		if v.gone {
			return nil, nil
		}
		return v.memory(j.User), nil
	}
	o.OnDone = func(j Job, l Learned, err error) {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.done = append(v.done, fmt.Sprintf("%s/%s %d %v", j.User, j.Session, l.Requests, err))
	}
	if v.q, err = NewQueue(o); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := v.q.CreateTables(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func (v *service) clock() time.Time { v.mu.Lock(); defer v.mu.Unlock(); return v.now }
func (v *service) pass(d time.Duration) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.now = v.now.Add(d)
}

func (v *service) memory(user string) *Memory {
	return newMemory(v.t, Options{Store: v.store, User: user, Queue: v.q, Model: v.model, OnError: func(err error) { v.t.Error(err) }})
}

// talk says something in a session of user, in the shared log.
func (v *service) talk(user, session string, texts ...string) *keel.Session {
	v.t.Helper()
	replies := make([]keeltest.Reply, len(texts))
	for i := range replies {
		replies[i].Text = "ok"
	}
	a := &keel.Agent{Model: keeltest.New(replies...), Store: v.logs}
	v.memory(user).Attach(a)
	s, err := a.Open(v.t.Context(), session)
	if err != nil {
		v.t.Fatal(err)
	}
	for _, text := range texts {
		say(v.t, s, text)
	}
	return s
}

// step does what is due now, one job after another, and returns how it went.
func (v *service) step() string {
	v.t.Helper()
	v.done = nil
	for range 50 {
		w, err := v.q.claim(v.t.Context())
		if err != nil {
			v.t.Fatal(err)
		}
		if w == nil {
			return strings.Join(v.done, "; ")
		}
		if err := w.do(v.t.Context()); err != nil {
			v.t.Fatal(err)
		}
	}
	v.t.Fatal("the queue does not come to rest")
	return ""
}

func (v *service) waiting() int {
	v.t.Helper()
	n, _, err := v.q.Backlog(v.t.Context())
	if err != nil {
		v.t.Fatal(err)
	}
	return n
}

func (v *service) want(got, want string) {
	v.t.Helper()
	if got != want {
		v.t.Fatalf("got %q, want %q", got, want)
	}
}

var nothing = keeltest.Reply{Text: `{"memories":[]}`}

func TestQueue(t *testing.T) {
	small := keeltest.New(learned(note{"project", Decision, "db", "The project uses PostgreSQL."}), nothing)
	v := newService(t, small, QueueOptions{})
	s := v.talk("ann", "one", "Use PostgreSQL")
	v.want(v.step(), "") // It has to rest first.
	v.pass(6 * time.Minute)
	say2 := v.talk("ann", "one", "And keep it simple")
	v.pass(6 * time.Minute)
	v.want(v.step(), "") // It went on.
	v.pass(5 * time.Minute)
	v.want(v.step(), "ann/one 1 <nil>")
	if text := lastText(small); !strings.Contains(text, "Use PostgreSQL") || !strings.Contains(text, "keep it simple") {
		t.Fatal(text)
	}
	if l, err := v.memory("ann").Facts(t.Context()); err != nil || len(l) != 1 || l[0].Key != "db" {
		t.Fatal(l, err)
	}
	if n := v.waiting(); n != 0 {
		t.Fatal(n)
	}
	// Nothing new: neither a stop nor a goodbye makes a job.
	v.memory("ann").LearnLater(say2)
	if n := v.waiting(); n != 0 || len(s.Entries()) == 0 {
		t.Fatal(n)
	}
	// Leaving a session does not wait, and reads only what is new.
	v.memory("ann").LearnLater(v.talk("ann", "one", "Thanks, bye"))
	v.want(v.step(), "ann/one 1 <nil>")
	if text := lastText(small); strings.Contains(text, "Use PostgreSQL") || !strings.Contains(text, "Thanks, bye") {
		t.Fatal(text)
	}
}

// TestQueueBusySession: a session that never rests is read all the same.
func TestQueueBusySession(t *testing.T) {
	v := newService(t, keeltest.New(nothing), QueueOptions{})
	for i := range 13 {
		v.talk("ann", "one", fmt.Sprint("message ", i))
		if i < 12 {
			v.want(v.step(), "")
			v.pass(5 * time.Minute)
		}
	}
	v.want(v.step(), "ann/one 1 <nil>")
}

func TestQueueFailures(t *testing.T) {
	down := keeltest.Reply{Err: errors.New("overloaded")}
	replies := []keeltest.Reply{down, down, nothing}
	for range maxTries {
		replies = append(replies, down)
	}
	v := newService(t, keeltest.New(append(replies, nothing)...), QueueOptions{Delay: time.Minute})
	v.talk("ann", "one", "hello")
	v.pass(time.Minute)
	for _, wait := range []time.Duration{time.Minute, 2 * time.Minute} {
		if got := v.step(); !strings.Contains(got, "overloaded") {
			t.Fatal(got)
		}
		v.pass(wait - time.Second)
		v.want(v.step(), "")
		v.pass(time.Second)
	}
	v.want(v.step(), "ann/one 1 <nil>")

	// One that always fails is given up, but not what was said since.
	v.talk("ann", "one", "again")
	for i := range maxTries {
		v.pass(6 * time.Hour)
		if i == maxTries-1 {
			w, err := v.q.claim(t.Context())
			if err != nil || w == nil {
				t.Fatal(w, err)
			}
			v.q.o.OnDone = func(j Job, _ Learned, err error) {
				if !errors.Is(err, ErrDropped) || !strings.Contains(err.Error(), "overloaded") {
					t.Error(err)
				}
				v.talk("ann", "one", "a new thing") // Meanwhile.
			}
			if err := w.do(t.Context()); err != nil {
				t.Fatal(err)
			}
			break
		}
		if got := v.step(); !strings.Contains(got, "overloaded") || strings.Contains(got, "gave up") {
			t.Fatal(i, got)
		}
	}
	var got error
	v.q.o.OnDone = func(_ Job, l Learned, err error) { got = err }
	v.pass(time.Minute)
	v.step()
	if text := lastText(v.model.(*keeltest.Model)); got != nil || !strings.Contains(text, "a new thing") || strings.Contains(text, "again") {
		t.Fatal(got, text)
	}
	if n := v.waiting(); n != 0 {
		t.Fatal(n)
	}
}

func TestQueueDaily(t *testing.T) {
	v := newService(t, keeltest.New(nothing, nothing, nothing, nothing), QueueOptions{Daily: 2, Delay: time.Minute})
	for i := range 3 {
		v.talk("ann", fmt.Sprint("s", i), "hello")
		v.pass(time.Second)
	}
	v.talk("bob", "b", "hello")
	v.pass(time.Minute + time.Second)
	// Users take turns.
	v.want(v.step(), "ann/s0 1 <nil>; bob/b 1 <nil>; ann/s1 1 <nil>")
	v.pass(13 * time.Hour)
	v.want(v.step(), "")
	v.pass(time.Hour)
	v.want(v.step(), "ann/s2 1 <nil>")
}

// TestQueueLongSession spends the day's requests in the middle of a session.
func TestQueueLongSession(t *testing.T) {
	small := keeltest.New(nothing, nothing, nothing)
	v := newService(t, small, QueueOptions{Daily: 1, Delay: time.Minute})
	var texts []string
	for i := range 9 {
		texts = append(texts, fmt.Sprintf("part-%d %s", i, strings.Repeat("x", maxPart-10)))
	}
	v.talk("ann", "long", texts...)
	v.pass(time.Minute)
	var seen strings.Builder
	for range 3 {
		v.want(v.step(), "ann/long 1 <nil>")
		seen.WriteString(lastText(small))
		v.pass(24 * time.Hour)
	}
	for i := range 9 {
		if strings.Count(seen.String(), fmt.Sprintf("part-%d ", i)) != 1 {
			t.Error("part", i)
		}
	}
	if n := v.waiting(); n != 0 {
		t.Fatal(n)
	}
}

// slow answers when it is told to.
type slow struct {
	keel.Model
	asked, answer chan struct{}
}

func (m slow) Stream(ctx context.Context, r *loom.Request, f func(loom.Event) error) (*loom.Response, error) {
	m.asked <- struct{}{}
	select {
	case <-m.answer:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return m.Model.Stream(ctx, r, f)
}

// TestQueueLostProcess: a job goes to another process when its own is silent,
// and what the first one brings late is not kept.
func TestQueueLostProcess(t *testing.T) {
	db := learned(note{"project", Decision, "db", "PostgreSQL."})
	m := slow{keeltest.New(db, db), make(chan struct{}, 2), make(chan struct{})}
	v := newService(t, m, QueueOptions{Delay: time.Minute})
	v.talk("ann", "one", "hello")
	v.pass(time.Minute)
	first, err := v.q.claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error)
	go func() { ended <- first.do(t.Context()) }()
	<-m.asked
	v.want(v.step(), "") // It is taken.
	v.pass(lease)
	second, err := v.q.claim(t.Context())
	if err != nil || second == nil {
		t.Fatal(second, err)
	}
	m.answer <- struct{}{}
	if err := <-ended; err != nil || len(v.done) != 0 {
		t.Fatal(err, v.done)
	}
	if l, err := v.memory("ann").Facts(t.Context()); err != nil || len(l) != 0 {
		t.Fatal(l, err)
	}
	go func() { ended <- second.do(t.Context()) }()
	m.answer <- struct{}{}
	if err := <-ended; err != nil || len(v.done) != 1 || v.waiting() != 0 {
		t.Fatal(err, v.done)
	}
}

func TestQueueRun(t *testing.T) {
	m := slow{keeltest.New(nothing, nothing), make(chan struct{}, 9), make(chan struct{})}
	v := newService(t, m, QueueOptions{Workers: 2, Delay: time.Minute})
	v.q.poll = 10 * time.Millisecond
	for _, u := range []string{"ann", "bob", "cid"} {
		v.talk(u, "of-"+u, "hello")
	}
	v.pass(time.Hour)
	if n, lag, err := v.q.Backlog(t.Context()); err != nil || n != 3 || lag != 59*time.Minute {
		t.Fatal(n, lag, err)
	}
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error)
	go func() { ended <- v.q.Run(ctx) }()
	<-m.asked
	<-m.asked
	time.Sleep(50 * time.Millisecond)
	if len(m.asked) != 0 {
		t.Fatal("more than two at once")
	}
	m.answer <- struct{}{}
	<-m.asked // The third.
	// Stopping cuts two short, which are not counted as failures.
	stop()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if n := v.waiting(); n != 2 || len(v.done) != 1 {
		t.Fatal(n, v.done)
	}
	if n, err := v.db.Get[int](t.Context(), `SELECT SUM(tries) FROM keel_learn_jobs`); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestQueueLeave(t *testing.T) {
	v := newService(t, keeltest.New(), QueueOptions{Delay: time.Minute})
	v.talk("ann", "one", "hello")
	v.talk("bob", "two", "hello")
	for range 2 {
		if err := v.q.Delete(t.Context(), "keel", "ann"); err != nil {
			t.Fatal(err)
		}
	}
	v.gone = true
	v.pass(time.Minute)
	if got := v.step(); !strings.HasPrefix(got, "bob/two 0 "+ErrDropped.Error()) || strings.Contains(got, "ann") {
		t.Fatal(got)
	}
	if n := v.waiting(); n != 0 {
		t.Fatal(n)
	}
	// A conversation that is not there.
	v.gone = false
	if err := v.q.put(t.Context(), Job{"keel", "bob", "shop", "nowhere"}, "", "x", 0); err != nil {
		t.Fatal(err)
	}
	if got := v.step(); !strings.Contains(got, "not in the store") || v.waiting() != 0 {
		t.Fatal(got)
	}
}

func TestQueueOptions(t *testing.T) {
	v := newService(t, keeltest.New(), QueueOptions{})
	for _, o := range []QueueOptions{{}, {DB: v.db, Prefix: "a b"}, {DB: v.db, Workers: -1}, {DB: v.db, Delay: -1}} {
		if _, err := NewQueue(o); err == nil {
			t.Error(o)
		}
	}
	if _, err := New(Options{Store: v.store, Project: "p", User: "u", Queue: v.q}); err == nil {
		t.Error("a queue without a model")
	}
	q, err := NewQueue(QueueOptions{DB: v.db})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Run(t.Context()); err == nil {
		t.Error("Run without Sessions")
	}
}
