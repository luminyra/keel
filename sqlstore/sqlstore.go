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
//	for _, stmt := range store.Schema() {
//		_, err = db.Exec(ctx, stmt) // or put the statements in a migration
//	}
//	agent := &keel.Agent{Store: store, ...}
package sqlstore

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/keel"
)

// Config configures a [Store].
type Config struct {
	// Table is the name of the entry table, optionally with a schema, such
	// as "agents.keel_entry". Empty means "keel_entry".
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

// New returns a store on db. Apply [Store.Schema] before use.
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
	table := cfg.Table
	if table == "" {
		table = "keel_entry"
	}
	parts := strings.Split(table, ".")
	if len(parts) > 2 {
		return nil, fmt.Errorf("%w: table name %q", ErrInvalid, table)
	}
	for _, p := range parts {
		if !identifier(p) {
			return nil, fmt.Errorf("%w: table name %q", ErrInvalid, table)
		}
	}
	s.table, s.index = table, parts[len(parts)-1]
	return s, nil
}

func identifier(s string) bool {
	if s == "" || len(s) > 48 {
		return false
	}
	for i, c := range s {
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// Schema returns the statements that create the entry table and its index
// if they do not exist. Run them one at a time, or put them in a
// migration.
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
	SessionID string `db:"session_id"`
	Updated   int64  `db:"updated"`
}

// titleScan bounds how many messages of a session List reads to find its
// title.
const titleScan = 8

// List returns the sessions, most recently updated first, titled with
// their first user message.
func (s *Store) List(ctx context.Context) ([]keel.SessionInfo, error) {
	sessions, err := s.db.List[sessionRow](ctx, `SELECT session_id, MAX(created) AS updated FROM `+s.table+` GROUP BY session_id ORDER BY updated DESC, session_id`)
	if err != nil {
		return nil, fmt.Errorf("sqlstore: list sessions: %w", err)
	}
	out := make([]keel.SessionInfo, 0, len(sessions))
	for _, r := range sessions {
		info := keel.SessionInfo{ID: r.SessionID, Updated: time.UnixMicro(r.Updated).UTC()}
		msgs, err := s.db.List[row](ctx, `SELECT seq, data FROM `+s.table+` WHERE session_id = @id AND kind = @kind ORDER BY seq LIMIT `+fmt.Sprint(titleScan),
			cask.Args{"id": r.SessionID, "kind": string(keel.KindMessage)})
		if err != nil {
			return nil, fmt.Errorf("sqlstore: list sessions: %w", err)
		}
		for _, m := range msgs {
			var e keel.Entry
			if json.Unmarshal([]byte(m.Data), &e) == nil {
				if t := keel.Title(e); t != "" {
					info.Title = t
					break
				}
			}
		}
		out = append(out, info)
	}
	return out, nil
}
