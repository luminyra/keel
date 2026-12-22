// Package sqlstore keeps keel session logs in a SQL database through a
// github.com/luminyra/cask DB: PostgreSQL, MySQL or SQLite.
//
// Every entry is one row, keyed by session and sequence number, with the
// entry's JSON in a text column. Append writes a batch in one transaction,
// so a batch is stored whole or not at all, as keel requires. Like
// [keel.FileStore], the store expects one writer per session at a time:
// two processes appending to one session conflict on the key, and the
// second append fails.
//
//	db, err := cask.New(pool, cask.Config{Dialect: cask.Postgres})
//	store, err := sqlstore.New(db, sqlstore.Config{})
//	err = store.CreateTables(ctx) // or put store.Schema() in a migration
//	agent := &keel.Agent{Store: store, ...}
package sqlstore

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/keel"
)

// Config configures a [Store].
type Config struct {
	// Table is the name of the entry table, up to 48 bytes, optionally with a
	// schema, such as "agents.keel_entry". Empty means "keel_entry".
	Table string
}

// Store is a [keel.Store] and [keel.Lister] on a SQL database.
type Store struct {
	db      *cask.DB
	dialect string
	table   string
	index   string
}

var (
	_ keel.Store  = (*Store)(nil)
	_ keel.Lister = (*Store)(nil)
)

// ErrInvalid is returned by [New] for an unusable configuration.
var ErrInvalid = errors.New("sqlstore: invalid configuration")

// New returns a store on db. Create its table with [Store.CreateTables], or
// add [Store.Schema] to your migrations.
func New(db *cask.DB, cfg Config) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil cask DB", ErrInvalid)
	}
	s := &Store{db: db, dialect: db.Dialect().Name()}
	switch s.dialect {
	case "postgresql", "mysql", "sqlite":
	default:
		return nil, fmt.Errorf("%w: unsupported dialect %q", ErrInvalid, s.dialect)
	}
	table := cmp.Or(cfg.Table, "keel_entry")
	_, base, err := cask.SplitName(table, 48)
	if err != nil {
		return nil, fmt.Errorf("%w: table: %w", ErrInvalid, err)
	}
	s.table, s.index = table, base
	return s, nil
}

// Schema returns the statements that create the entry table and its index
// if they do not exist, one per element. Put them in a migration, or run
// [Store.CreateTables].
func (s *Store) Schema() []string {
	// The index on (session_id, created) serves listing sessions by their
	// latest entry. MySQL has no CREATE INDEX IF NOT EXISTS, so there it
	// is part of the table; its TEXT holds only 64 KiB, so entries use
	// LONGTEXT.
	data, inline := "TEXT", ""
	if s.dialect == "mysql" {
		data, inline = "LONGTEXT", ",\n\tINDEX "+s.index+"_created (session_id, created)"
	}
	stmts := []string{`CREATE TABLE IF NOT EXISTS ` + s.table + ` (
	session_id VARCHAR(128) NOT NULL,
	seq BIGINT NOT NULL,
	entry_id VARCHAR(128) NOT NULL,
	kind VARCHAR(32) NOT NULL,
	created BIGINT NOT NULL,
	data ` + data + ` NOT NULL,
	PRIMARY KEY (session_id, seq)` + inline + `
)`}
	if inline == "" {
		stmts = append(stmts, `CREATE INDEX IF NOT EXISTS `+s.index+`_created ON `+s.table+` (session_id, created)`)
	}
	return stmts
}

// CreateTables runs the statements of [Store.Schema], in the transaction in
// ctx if there is one, which MySQL commits. Prefer a migration in
// production: processes that create the table at the same moment can fail on
// PostgreSQL.
func (s *Store) CreateTables(ctx context.Context) error {
	for _, stmt := range s.Schema() {
		if _, err := s.db.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("sqlstore: create tables: %w", err)
		}
	}
	return nil
}

type row struct {
	Seq  int64  `db:"seq"`
	Data string `db:"data"`
}

// Load returns the entries of session id in order, or none for a session
// that does not exist.
func (s *Store) Load(ctx context.Context, id string) ([]keel.Entry, error) {
	rows, err := s.db.List[row](ctx, `SELECT seq, data FROM `+s.table+` WHERE session_id = @id ORDER BY seq`, cask.Args{"id": id})
	if err != nil {
		return nil, fmt.Errorf("sqlstore: load %s: %w", id, err)
	}
	out := make([]keel.Entry, 0, len(rows))
	for _, r := range rows {
		var e keel.Entry
		if err := json.Unmarshal([]byte(r.Data), &e); err != nil {
			return nil, fmt.Errorf("sqlstore: session %s entry %d: %w", id, r.Seq, err)
		}
		out = append(out, e)
	}
	return out, nil
}

// Append adds entries to session id in one transaction. It joins a
// transaction already carried by ctx, see cask.DB.Tx.
func (s *Store) Append(ctx context.Context, id string, entries ...keel.Entry) error {
	if len(entries) == 0 {
		return nil
	}
	if !keel.ValidSessionID(id) {
		return fmt.Errorf("sqlstore: invalid session ID %q", id)
	}
	data := make([]string, len(entries))
	for i, e := range entries {
		b, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("sqlstore: encode entry: %w", err)
		}
		data[i] = string(b)
	}
	err := s.db.Tx(ctx, func(ctx context.Context) error {
		last, err := s.db.Get[int64](ctx, `SELECT COALESCE(MAX(seq), 0) FROM `+s.table+` WHERE session_id = @id`, cask.Args{"id": id})
		if err != nil {
			return err
		}
		for i, e := range entries {
			created := e.Time
			if created.IsZero() {
				created = time.Now()
			}
			if _, err := s.db.Exec(ctx, `INSERT INTO `+s.table+` (session_id, seq, entry_id, kind, created, data) VALUES (@session, @seq, @entry, @kind, @created, @data)`,
				cask.Args{"session": id, "seq": last + int64(i) + 1, "entry": e.ID, "kind": string(e.Kind), "created": created.UnixMicro(), "data": data[i]}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sqlstore: append to %s: %w", id, err)
	}
	return nil
}

type sessionRow struct {
	SessionID string  `db:"session_id"`
	Updated   int64   `db:"updated"`
	Data      *string `db:"data"` // nil for a session without messages
}

const (
	// listLimit bounds how many sessions List returns.
	listLimit = 1000
	// titleScan bounds how many messages of a session List reads to find
	// its title.
	titleScan = 8
)

// List returns the 1,000 most recently updated sessions, newest first,
// titled with their first user message.
func (s *Store) List(ctx context.Context) ([]keel.SessionInfo, error) {
	// One row per session and message, up to the session's eighth message.
	query := fmt.Sprintf(`SELECT s.session_id, s.updated, m.data FROM (
	SELECT g.session_id, g.updated, COALESCE((SELECT seq FROM %[1]s WHERE session_id = g.session_id AND kind = @kind ORDER BY seq LIMIT 1 OFFSET %[3]d), %[4]d) AS last
	FROM (SELECT session_id, MAX(created) AS updated FROM %[1]s GROUP BY session_id ORDER BY updated DESC, session_id LIMIT %[2]d) g
	ORDER BY g.updated DESC, g.session_id LIMIT %[2]d
) s LEFT JOIN %[1]s m ON m.session_id = s.session_id AND m.seq <= s.last AND m.kind = @kind
ORDER BY s.updated DESC, s.session_id, m.seq`, s.table, listLimit, titleScan-1, math.MaxInt64)
	out := []keel.SessionInfo{}
	for r, err := range s.db.All[sessionRow](ctx, query, cask.Args{"kind": string(keel.KindMessage)}) {
		if err != nil {
			return nil, fmt.Errorf("sqlstore: list sessions: %w", err)
		}
		if len(out) == 0 || out[len(out)-1].ID != r.SessionID {
			out = append(out, keel.SessionInfo{ID: r.SessionID, Updated: time.UnixMicro(r.Updated).UTC()})
		}
		info := &out[len(out)-1]
		if info.Title != "" || r.Data == nil {
			continue
		}
		var e keel.Entry
		if json.Unmarshal([]byte(*r.Data), &e) == nil {
			info.Title = keel.Title(e)
		}
	}
	return out, nil
}
