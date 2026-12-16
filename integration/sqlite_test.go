package integration

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/luminyra/cask"
	_ "modernc.org/sqlite"
)

func sqlite() database {
	return database{
		dialect: cask.SQLite,
		open: func(t *testing.T) *sql.DB {
			pool, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "keel.sqlite")+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			pool.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = pool.Close() })
			return pool
		},
	}
}

func TestSQLite(t *testing.T) { sqlite().suite(t) }
