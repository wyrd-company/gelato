// Package testdb opens a database of its own for each test.
package testdb

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
)

// Open opens a new, empty database for one test, with the driver cfg names,
// and points cfg at it. With SQLite it is a file in a temporary directory,
// opened the way the server opens it, with foreign keys enforced. With
// PostgreSQL (GELATO_DB_DRIVER=postgres, GELATO_DB_DATA_SOURCE naming a
// server, as the testscripts use) it is a new database on the server
// cfg.DB.DataSource names, dropped when the test ends. The database is not
// migrated.
func Open(ctx context.Context, t testing.TB, cfg *config.Config) *db.DB {
	t.Helper()

	t.Logf("database driver: %s", cfg.DB.Driver)
	var dsn string
	switch cfg.DB.Driver {
	case "postgres":
		dsn = createPostgres(ctx, t, cfg.DB.DataSource)
	default:
		cfg.DB.Driver = "sqlite"
		dsn = filepath.Join(t.TempDir(), "gelato.db") + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	}
	dbx, err := db.Open(ctx, cfg.DB.Driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	cfg.DB.DataSource = dsn
	return dbx
}

// createPostgres creates a database on the server dsn names, schedules it to
// be dropped when the test ends, and returns the data source for it.
func createPostgres(ctx context.Context, t testing.TB, dsn string) string {
	t.Helper()

	admin, err := db.Open(ctx, "postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("gelato_test_%016x", rand.Uint64()) //nolint:gosec
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		_ = admin.Close()
		t.Fatal(err)
	}
	// Registered before the test's own connection is closed, so it runs
	// after it: cleanups run last registered first.
	t.Cleanup(func() {
		defer admin.Close() //nolint:errcheck
		if _, err := admin.ExecContext(context.WithoutCancel(ctx), "DROP DATABASE "+name); err != nil {
			t.Errorf("drop test database %s: %v", name, err)
		}
	})

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}
