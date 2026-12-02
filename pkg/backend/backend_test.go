package backend

import (
	"context"
	"io"
	"testing"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test/testdb"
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

	dbx := testdb.Open(ctx, t, cfg)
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
	return startLoggingTestServer(t, cfg, dbx, t.Output())
}

// startLoggingTestServer is startTestServer with the backend's log written
// to w.
func startLoggingTestServer(t *testing.T, cfg *config.Config, dbx *db.DB, w io.Writer) *testServer {
	t.Helper()

	ctx := log.WithContext(config.WithContext(context.Background(), cfg), log.New(w))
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
