package backend

import (
	"context"
	"fmt"
	"math/rand"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
)

// testServer is a backend over a migrated, empty database, with the context a
// request handler would give it.
type testServer struct {
	be  *Backend
	cfg *config.Config
	db  *db.DB
	ctx context.Context
}

// newTestServer starts a backend over a new database. It is SQLite, unless the
// environment selects Postgres as it does for the testscripts
// (GELATO_DB_DRIVER=postgres and GELATO_DB_DATA_SOURCE naming a server); then
// it is a new database on that server, dropped when the test ends.
func newTestServer(t *testing.T) *testServer {
	t.Helper()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := log.WithContext(config.WithContext(context.Background(), cfg), log.New(t.Output()))

	t.Logf("database driver: %s", cfg.DB.Driver)
	var dbx *db.DB
	switch cfg.DB.Driver {
	case "postgres":
		dbx = openPostgresTestDB(ctx, t, cfg.DB.DataSource)
	default:
		dsn := filepath.Join(cfg.DataPath, "gelato.db") + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
		var err error
		dbx, err = db.Open(ctx, "sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = dbx.Close() })
	}
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	return startTestServer(t, cfg, dbx)
}

// another starts a second backend, as another server process would, on the
// same database and data directory.
func (s *testServer) another(t *testing.T) *testServer {
	t.Helper()
	return startTestServer(t, s.cfg, s.db)
}

func startTestServer(t *testing.T, cfg *config.Config, dbx *db.DB) *testServer {
	t.Helper()

	ctx := log.WithContext(config.WithContext(context.Background(), cfg), log.New(t.Output()))
	ds := database.New(ctx, dbx)
	ctx = db.WithContext(store.WithContext(ctx, ds), dbx)
	be := New(ctx, cfg, dbx, ds)

	// Requests in the tests come from the initial admin.
	admin, err := be.User(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	ctx = proto.WithUserContext(ctx, admin)
	return &testServer{be: be, cfg: cfg, db: dbx, ctx: ctx}
}

func openPostgresTestDB(ctx context.Context, t *testing.T, dsn string) *db.DB {
	t.Helper()

	admin, err := db.Open(ctx, "postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	name := fmt.Sprintf("gelato_backend_test_%d", rand.New(rand.NewSource(time.Now().UnixNano())).Int63()) //nolint:gosec
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	dbx, err := db.Open(ctx, "postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = dbx.Close()
		if _, err := admin.ExecContext(ctx, "DROP DATABASE "+name); err != nil {
			t.Errorf("drop test database %s: %v", name, err)
		}
	})
	return dbx
}
