package memory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/keel"
	"github.com/luminyra/toll"
)

// Job is a session that waits to be learned from.
type Job struct{ App, User, Project, Session string }

// QueueOptions configure a [Queue].
type QueueOptions struct {
	// DB is a PostgreSQL or SQLite database. Required.
	DB *cask.DB
	// Prefix starts the names of the queue's tables, "keel_learn_" by
	// default, optionally with a schema, such as "agents.keel_learn_".
	Prefix string
	// Sessions is the store of the agents' sessions, which the queue only
	// reads. Required to run.
	Sessions keel.Store
	// Open returns the memory of a job's user and project, made as it is for
	// their sessions. Nil drops the job, such as that of a user who left.
	// Required to run.
	Open func(ctx context.Context, j Job) (*Memory, error)
	// Workers is how many jobs this process does at once, 4 by default.
	Workers int
	// Delay is how long a session must rest before it is learned from, 10
	// minutes by default. One that never rests waits six times as long.
	Delay time.Duration
	// Daily is the most requests to a model for one user in a day (UTC), 100
	// by default, which may be exceeded by one.
	// What is left waits for the next day. Negative is no limit.
	Daily int
	// Prices prices the requests, for [Learned.Cost].
	Prices *toll.Catalog
	// OnDone is told how each job went, from other goroutines. A failed one
	// is tried again unless the error is [ErrDropped]. Without a Job, the
	// queue itself failed, such as to reach its database, and goes on.
	OnDone func(Job, Learned, error)
	// Now returns the current time. Nil is time.Now. The clocks of processes
	// that share a queue may differ by some seconds, not by minutes.
	Now func() time.Time
}

// ErrDropped marks a job that is not tried again.
var ErrDropped = errors.New("memory: gave up on learning from the session")

// errLost says that another process has the user's jobs now, or nobody.
var errLost = errors.New("memory: the job was taken away")

const (
	// lease is how long a user's jobs stay with a process that is silent. It
	// is longer than a request may take.
	lease = learnTimeout + time.Minute
	// maxTries is how often a job may fail in a row, over most of a day.
	maxTries = 12
	noJob    = math.MaxInt64
)

// Queue learns from sessions in the background, for services with many users:
// jobs are kept in a database, so that they outlive the process, any process
// may do them, and only so many run at once. The jobs of one user run one
// after another. Set it as [Options.Queue], and call [Queue.Run] in the
// processes that shall learn.
type Queue struct {
	o            QueueOptions
	users, jobs  string
	skip         string
	poll         time.Duration
	price        keel.Agent // for its Price
	usersIndexed string
}

// NewQueue returns a queue. Create its tables with [Queue.CreateTables], or
// add [Queue.Schema] to your migrations.
func NewQueue(o QueueOptions) (*Queue, error) {
	if o.DB == nil || !o.DB.Dialect().Is(cask.Postgres) && !o.DB.Dialect().Is(cask.SQLite) {
		return nil, errors.New("memory: a queue needs a PostgreSQL or SQLite database")
	}
	o.Prefix = cmp.Or(o.Prefix, "keel_learn_")
	_, base, err := cask.SplitName(o.Prefix, 40)
	if err != nil {
		return nil, fmt.Errorf("memory: QueueOptions.Prefix: %w", err)
	}
	if o.Workers < 0 || o.Delay < 0 {
		return nil, errors.New("memory: QueueOptions.Workers and Delay must not be negative")
	}
	o.Workers = cmp.Or(o.Workers, 4)
	o.Delay = cmp.Or(o.Delay, 10*time.Minute)
	o.Daily = cmp.Or(o.Daily, 100)
	if o.Now == nil {
		o.Now = time.Now
	}
	q := &Queue{o: o, users: o.Prefix + "users", jobs: o.Prefix + "jobs", usersIndexed: base + "users_due", poll: 5 * time.Second}
	q.price.Prices = o.Prices
	if o.DB.Dialect().Is(cask.Postgres) {
		q.skip = " FOR UPDATE SKIP LOCKED"
	}
	return q, nil
}

// Schema returns the statements that create the queue's tables if they do
// not exist, one per element.
func (q *Queue) Schema() []string {
	id := "INTEGER PRIMARY KEY"
	if q.o.DB.Dialect().Is(cask.Postgres) {
		id = "BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY"
	}
	return []string{
		// due is not later than the first of the user's jobs. lease and token
		// say who does them, and used counts the requests of a day.
		`CREATE TABLE IF NOT EXISTS ` + q.users + ` (
	id ` + id + `,
	app TEXT NOT NULL,
	name TEXT NOT NULL,
	due BIGINT NOT NULL,
	lease BIGINT NOT NULL DEFAULT 0,
	token BIGINT NOT NULL DEFAULT 0,
	day BIGINT NOT NULL DEFAULT 0,
	used BIGINT NOT NULL DEFAULT 0,
	UNIQUE (app, name)
)`,
		`CREATE INDEX IF NOT EXISTS ` + q.usersIndexed + ` ON ` + q.users + ` (due)`,
		// The entries after begins, up to ends, are to be read.
		`CREATE TABLE IF NOT EXISTS ` + q.jobs + ` (
	owner BIGINT NOT NULL,
	session TEXT NOT NULL,
	project TEXT NOT NULL,
	begins TEXT NOT NULL,
	ends TEXT NOT NULL,
	created BIGINT NOT NULL,
	due BIGINT NOT NULL,
	tries BIGINT NOT NULL DEFAULT 0,
	PRIMARY KEY (owner, session)
)`,
	}
}

// CreateTables runs the statements of [Queue.Schema].
func (q *Queue) CreateTables(ctx context.Context) error {
	for _, stmt := range q.Schema() {
		if _, err := q.o.DB.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("memory: create tables: %w", err)
		}
	}
	return nil
}

// put adds a part of a session to its job, or makes one.
func (q *Queue) put(ctx context.Context, j Job, begins, ends string, delay time.Duration) error {
	now := q.o.Now()
	args := cask.Args{"app": j.App, "user": j.User, "session": j.Session, "project": j.Project, "begins": begins, "ends": ends,
		"now": now.UnixMicro(), "due": now.Add(delay).UnixMicro(), "longest": (6 * q.o.Delay).Microseconds()}
	// The user's row first, as everywhere: it orders the changes.
	user := `INSERT INTO ` + q.users + ` AS u (app, name, due) VALUES (@app, @user, @due)
ON CONFLICT (app, name) DO UPDATE SET due = CASE WHEN u.due < excluded.due THEN u.due ELSE excluded.due END RETURNING id`
	job := func(from string) string {
		return `INSERT INTO ` + q.jobs + ` AS j (owner, session, project, begins, ends, created, due) ` + from + `
ON CONFLICT (owner, session) DO UPDATE SET ends = excluded.ends, project = excluded.project,
due = CASE WHEN j.tries > 0 THEN j.due WHEN j.created + @longest < excluded.due THEN j.created + @longest ELSE excluded.due END`
	}
	if q.o.DB.Dialect().Is(cask.Postgres) {
		// One trip to the server: this happens after every run.
		_, err := q.o.DB.Exec(ctx, `WITH owner AS (`+user+`) `+job(`SELECT id, @session, @project, @begins, @ends, @now, @due FROM owner`), args)
		return err
	}
	return q.o.DB.Tx(ctx, func(ctx context.Context) error {
		var err error
		if args["owner"], err = q.o.DB.Get[int64](ctx, user, args); err != nil {
			return err
		}
		_, err = q.o.DB.Exec(ctx, job(`VALUES (@owner, @session, @project, @begins, @ends, @now, @due)`), args)
		return err
	})
}

// hurry makes a job due now, if there is one that has not failed.
func (q *Queue) hurry(ctx context.Context, j Job) error {
	return q.o.DB.Tx(ctx, func(ctx context.Context) error {
		args := cask.Args{"app": j.App, "user": j.User, "session": j.Session, "now": q.o.Now().UnixMicro()}
		id, err := q.o.DB.Get[int64](ctx, `UPDATE `+q.users+` SET due = CASE WHEN due < @now THEN due ELSE @now END WHERE app = @app AND name = @user RETURNING id`, args)
		if errors.Is(err, cask.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		args["owner"] = id
		_, err = q.o.DB.Exec(ctx, `UPDATE `+q.jobs+` SET due = @now WHERE owner = @owner AND session = @session AND tries = 0 AND due > @now`, args)
		return err
	})
}

// Delete drops the jobs of a user and what is known of them, such as when
// they leave. Call it before [amber.Store.DeleteScope], and once the user has
// no more sessions running. A job that is storing what it learned at that
// moment may still do so.
func (q *Queue) Delete(ctx context.Context, app, user string) error {
	return q.o.DB.Tx(ctx, func(ctx context.Context) error {
		id, err := q.o.DB.Get[int64](ctx, `DELETE FROM `+q.users+` WHERE app = @app AND name = @user RETURNING id`, cask.Args{"app": app, "user": user})
		if errors.Is(err, cask.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = q.o.DB.Exec(ctx, `DELETE FROM `+q.jobs+` WHERE owner = @id`, cask.Args{"id": id})
		return err
	})
}

// Backlog returns how many sessions wait, and for how long the first user in
// line has been due. A growing lag calls for more workers. It counts all
// jobs, so do not call it more often than a monitor needs.
func (q *Queue) Backlog(ctx context.Context) (waiting int, lag time.Duration, err error) {
	if waiting, err = q.o.DB.Get[int](ctx, `SELECT COUNT(*) FROM `+q.jobs); err != nil {
		return 0, 0, err
	}
	now := q.o.Now().UnixMicro()
	first, err := q.o.DB.Get[int64](ctx, `SELECT COALESCE(MIN(due), @now) FROM `+q.users+` WHERE due <= @now AND lease <= @now`, cask.Args{"now": now})
	return waiting, time.Duration(now-first) * time.Microsecond, err
}

// Run does jobs until ctx ends, and returns nil then. Jobs that this cuts
// short are done again later, by any process.
func (q *Queue) Run(ctx context.Context) error {
	if q.o.Sessions == nil || q.o.Open == nil {
		return errors.New("memory: Queue.Run needs QueueOptions.Sessions and Open")
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, q.o.Workers)
	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		w, err := q.claim(ctx)
		if err != nil || w == nil {
			<-slots
			if ctx.Err() == nil && err != nil {
				q.done(Job{}, Learned{}, fmt.Errorf("memory: queue: %w", err))
			}
			// Not all processes at the same moment.
			select {
			case <-time.After(q.poll/2 + rand.N(q.poll)):
			case <-ctx.Done():
				return nil
			}
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := w.do(ctx); err != nil && ctx.Err() == nil {
				q.done(Job{}, Learned{}, fmt.Errorf("memory: queue: %w", err))
			}
		})
	}
}

func (q *Queue) done(j Job, l Learned, err error) {
	if q.o.OnDone != nil {
		q.o.OnDone(j, l, err)
	}
}

// turn is a user whose jobs this process does for now.
type turn struct {
	q         *Queue
	ID, Token int64
	App, Name string
	Used      int64 // requests today
}

// claim takes the user that has been due for longest, or returns nil.
func (q *Queue) claim(ctx context.Context) (*turn, error) {
	type row struct {
		ID, Token int64
		App, Name string
		Day, Used int64
	}
	now := q.o.Now()
	r, err := q.o.DB.Get[row](ctx, `UPDATE `+q.users+` SET lease = @until, token = token + 1
WHERE id = (SELECT id FROM `+q.users+` WHERE due <= @now AND lease <= @now ORDER BY due LIMIT 1`+q.skip+`) RETURNING id, token, app, name, day, used`,
		cask.Args{"now": now.UnixMicro(), "until": now.Add(lease).UnixMicro()})
	if errors.Is(err, cask.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t := &turn{q: q, ID: r.ID, Token: r.Token, App: r.App, Name: r.Name}
	if r.Day == day(now) {
		t.Used = r.Used
	}
	return t, nil
}

func day(t time.Time) int64 { return t.Unix() / 86400 }

func (t *turn) spent() bool { return t.q.o.Daily > 0 && t.Used >= int64(t.q.o.Daily) }

// hold counts requests and keeps the user for another while. It fails with
// errLost when this process was too slow, or the user was deleted.
func (t *turn) hold(ctx context.Context, requests int) error {
	now := t.q.o.Now()
	used, err := t.q.o.DB.Get[int64](ctx, `UPDATE `+t.q.users+` SET used = CASE WHEN day = @day THEN used ELSE 0 END + @n, day = @day, lease = @until
WHERE id = @id AND token = @token RETURNING used`,
		cask.Args{"day": day(now), "n": requests, "until": now.Add(lease).UnixMicro(), "id": t.ID, "token": t.Token})
	if errors.Is(err, cask.ErrNotFound) {
		return errLost
	}
	if err == nil {
		t.Used = used
	}
	return err
}

type jobRow struct {
	Session, Project, Begins, Ends string
	Tries                          int64
}

// do does the user's first job and lets go of the user, who then queues
// behind the others that are due.
func (t *turn) do(ctx context.Context) error {
	q := t.q
	args := cask.Args{"owner": t.ID, "token": t.Token, "now": q.o.Now().UnixMicro()}
	var j jobRow
	err := cask.ErrNotFound
	if !t.spent() {
		// Counting the try first also counts those that end the process.
		j, err = q.o.DB.Get[jobRow](ctx, `UPDATE `+q.jobs+` SET tries = tries + 1
WHERE owner = @owner AND session = (SELECT session FROM `+q.jobs+` WHERE owner = @owner AND due <= @now ORDER BY due, session LIMIT 1)
AND EXISTS (SELECT 1 FROM `+q.users+` WHERE id = @owner AND token = @token) RETURNING session, project, begins, ends, tries`, args)
	}
	if errors.Is(err, cask.ErrNotFound) {
		return t.release(ctx, func(context.Context) error { return nil })
	}
	if err != nil {
		return err // The lease runs out.
	}
	job := Job{App: t.App, User: t.Name, Project: j.Project, Session: j.Session}
	args["session"], args["ends"] = j.Session, j.Ends
	var l Learned
	if j.Tries > maxTries {
		err = errors.New("the process ended each time")
	} else {
		l, err = t.learn(ctx, job, &j)
	}
	if errors.Is(err, errLost) {
		return nil
	}
	const this = ` WHERE owner = @owner AND session = @session`
	now := q.o.Now()
	args["now"], args["later"] = now.UnixMicro(), now.Add(q.o.Delay).UnixMicro()
	stmt, finished := "", false
	switch {
	case ctx.Err() != nil, errors.Is(err, errSpent):
		err = nil // Not its fault.
		stmt = `UPDATE ` + q.jobs + ` SET tries = 0` + this
	case err != nil && !errors.Is(err, ErrDropped) && j.Tries < maxTries:
		args["later"] = now.Add(min(time.Minute<<(j.Tries-1), 6*time.Hour)).UnixMicro()
		stmt = `UPDATE ` + q.jobs + ` SET due = @later` + this
	default:
		if err != nil && !errors.Is(err, ErrDropped) {
			err = fmt.Errorf("%w: %w", ErrDropped, err)
		}
		stmt, finished = `DELETE FROM `+q.jobs+this+` AND ends = @ends`, true
	}
	if ctx.Err() == nil {
		q.done(job, l, err)
	}
	return t.release(ctx, func(ctx context.Context) error {
		r, err := q.o.DB.Exec(ctx, stmt, args)
		if err != nil || !finished {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n > 0 {
			return err
		}
		// More was said in the meantime.
		_, err = q.o.DB.Exec(ctx, `UPDATE `+q.jobs+` SET begins = @ends, tries = 0, created = @now, due = @later`+this, args)
		return err
	})
}

// release makes a last change to the jobs and lets other processes have the
// user.
func (t *turn) release(ctx context.Context, change func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	q := t.q
	err := q.o.DB.Tx(ctx, func(ctx context.Context) error {
		args := cask.Args{"id": t.ID, "token": t.Token}
		r, err := q.o.DB.Exec(ctx, `UPDATE `+q.users+` SET lease = 0 WHERE id = @id AND token = @token`, args)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return errLost
		}
		if err := change(ctx); err != nil {
			return err
		}
		args["due"], err = q.o.DB.Get[int64](ctx, `SELECT COALESCE(MIN(due), @none) FROM `+q.jobs+` WHERE owner = @id`, cask.Args{"id": t.ID, "none": int64(noJob)})
		if err != nil {
			return err
		}
		from := q.o.Now()
		if t.spent() {
			from = time.Unix((day(from)+1)*86400, 0)
		}
		args["due"] = max(args["due"].(int64), from.UnixMicro())
		_, err = q.o.DB.Exec(ctx, `UPDATE `+q.users+` SET due = @due WHERE id = @id AND token = @token`, args)
		return err
	})
	if errors.Is(err, errLost) {
		return nil
	}
	return err
}

// errSpent says that the user had the requests of a day.
var errSpent = errors.New("memory: the user's daily requests are used up")

// learn reads what the job is about, part by part.
func (t *turn) learn(ctx context.Context, job Job, j *jobRow) (Learned, error) {
	q := t.q
	var all Learned
	m, err := q.o.Open(ctx, job)
	if err != nil {
		return all, err
	}
	if m == nil {
		return all, fmt.Errorf("%w: it has no memory any more", ErrDropped)
	}
	if m.o.Model == nil {
		return all, errors.New("memory: Options.Model is nil")
	}
	if m.o.App != job.App || m.o.User != job.User || m.o.Project != job.Project {
		return all, fmt.Errorf("%w: QueueOptions.Open returned the memory of another user or project", ErrDropped)
	}
	entries, err := q.o.Sessions.Load(ctx, job.Session)
	if err != nil {
		return all, err
	}
	at := func(id string) int { return slices.IndexFunc(entries, func(e keel.Entry) bool { return e.ID == id }) }
	from, to := at(j.Begins), at(j.Ends)
	if to < 0 || from < 0 && j.Begins != "" {
		return all, fmt.Errorf("%w: the conversation is not in the store", ErrDropped)
	}
	for entries = entries[from+1 : to+1]; len(entries) > 0; {
		if t.spent() {
			return all, errSpent
		}
		c, more := next(entries)
		if !more {
			break
		}
		l := Learned{Through: c.last}
		if c.user {
			ctx, cancel := context.WithTimeout(ctx, learnTimeout)
			l, err = m.learn(ctx, reading{session: job.Session, model: m.o.Model, price: q.price.Price, hold: t.hold}, c)
			cancel()
			if err != nil {
				return all, err
			}
		}
		all.add(l)
		if _, err := q.o.DB.Exec(ctx, `UPDATE `+q.jobs+` SET begins = @begins, tries = 1 WHERE owner = @owner AND session = @session
AND EXISTS (SELECT 1 FROM `+q.users+` WHERE id = @owner AND token = @token)`,
			cask.Args{"begins": c.last, "owner": t.ID, "session": job.Session, "token": t.Token}); err != nil {
			return all, err
		}
		j.Tries = 1
		entries = after(entries, c.last)
	}
	all.Through = j.Ends
	return all, nil
}
