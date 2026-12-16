//go:build integration

package integration

import (
	"database/sql"
	"os"
	"testing"

	_ "github.com/go-sql-driver/mysql"
	"github.com/luminyra/cask/mysql"
)

func TestMySQL(t *testing.T) {
	dsn := os.Getenv("MYSQL_DSN")
	if dsn == "" {
		t.Skip("set MYSQL_DSN or run make integration")
	}
	database{
		dialect: mysql.Dialect,
		open: func(t *testing.T) *sql.DB {
			pool, err := sql.Open("mysql", dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pool.Close() })
			return pool
		},
	}.suite(t)
}
