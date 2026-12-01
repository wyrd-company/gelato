package migrate

import (
	"context"
	"fmt"
	"math/rand"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
)

// openMigrationTestDB opens an empty database the way the server would. It is
// SQLite with foreign keys enforced, unless the environment selects Postgres
// as it does for the testscripts (GELATO_DB_DRIVER=postgres and
// GELATO_DB_DATA_SOURCE naming a server); then it is a new database on that
// server, dropped when the test ends.
func openMigrationTestDB(ctx context.Context, t *testing.T) *db.DB {
	t.Helper()

	cfg := migrationTestConfig(t)
	t.Logf("database driver: %s", cfg.DB.Driver)
	switch cfg.DB.Driver {
	case "postgres":
		return openPostgresTestDB(ctx, t, cfg.DB.DataSource)
	default:
		dsn := filepath.Join(t.TempDir(), "gelato.db") + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
		dbx, err := db.Open(ctx, "sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = dbx.Close() })
		return dbx
	}
}

// migrationTestConfig is the configuration the environment selects, as the
// testscripts read it.
func migrationTestConfig(t *testing.T) *config.Config {
	t.Helper()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func openPostgresTestDB(ctx context.Context, t *testing.T, dsn string) *db.DB {
	t.Helper()

	admin, err := db.Open(ctx, "postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	name := fmt.Sprintf("gelato_migrate_test_%d", rand.New(rand.NewSource(time.Now().UnixNano())).Int63()) //nolint:gosec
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

// migrateThrough runs the migrations up to and including version.
func migrateThrough(ctx context.Context, t *testing.T, dbx *db.DB, version int) {
	t.Helper()

	all := migrations
	t.Cleanup(func() { migrations = all })
	migrations = all[:version]
	if err := Migrate(ctx, dbx); err != nil {
		t.Fatalf("Migrate() through version %d => %v", version, err)
	}
	migrations = all
}

// populate fills every table with rows that reference each other.
func populate(ctx context.Context, t *testing.T, dbx *db.DB) {
	t.Helper()

	for _, stmt := range []string{
		`INSERT INTO users (username, admin, updated_at) VALUES ('user1', false, CURRENT_TIMESTAMP)`,
		`INSERT INTO public_keys (user_id, public_key, updated_at) VALUES (2, 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEz4y user1', CURRENT_TIMESTAMP)`,
		`INSERT INTO repos (name, project_name, description, private, mirror, hidden, user_id, updated_at)
			VALUES ('repo1', 'Repo 1', 'owned by admin', false, false, false, 1, CURRENT_TIMESTAMP)`,
		`INSERT INTO repos (name, project_name, description, private, mirror, hidden, user_id, updated_at)
			VALUES ('repo2', 'Repo 2', 'owned by user1', true, false, true, 2, CURRENT_TIMESTAMP)`,
		`INSERT INTO collabs (user_id, repo_id, access_level, updated_at) VALUES (2, 1, 2, CURRENT_TIMESTAMP)`,
		`INSERT INTO lfs_objects (oid, size, repo_id, updated_at) VALUES ('0123456789abcdef', 42, 1, CURRENT_TIMESTAMP)`,
		`INSERT INTO lfs_locks (repo_id, user_id, path, refname, updated_at) VALUES (1, 2, 'big.bin', 'refs/heads/main', CURRENT_TIMESTAMP)`,
		`INSERT INTO access_tokens (token, name, user_id, updated_at) VALUES ('token-hash', 'ci', 2, CURRENT_TIMESTAMP)`,
		`INSERT INTO webhooks (repo_id, url, secret, content_type, active, updated_at)
			VALUES (1, 'https://example.com/hook', 'secret', 1, true, CURRENT_TIMESTAMP)`,
		`INSERT INTO webhook_events (webhook_id, event) VALUES (1, 1)`,
		`INSERT INTO webhook_deliveries (id, webhook_id, event, request_url, request_method, request_headers, request_body, response_status, response_headers, response_body)
			VALUES ('delivery-1', 1, 1, 'https://example.com/hook', 'POST', '{}', '{}', 200, '{}', 'ok')`,
	} {
		if _, err := dbx.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("populate: %v\n%s", err, stmt)
		}
	}
}

var dataTables = []string{
	"settings", "users", "public_keys", "repos", "collabs", "lfs_objects",
	"lfs_locks", "access_tokens", "webhooks", "webhook_events", "webhook_deliveries",
}

// snapshot returns every row of every data table.
func snapshot(ctx context.Context, t *testing.T, dbx *db.DB) map[string][]map[string]interface{} {
	t.Helper()

	snap := make(map[string][]map[string]interface{}, len(dataTables))
	for _, table := range dataTables {
		rows, err := dbx.QueryxContext(ctx, "SELECT * FROM "+table+" ORDER BY id")
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		for rows.Next() {
			row := map[string]interface{}{}
			if err := rows.MapScan(row); err != nil {
				t.Fatalf("read %s: %v", table, err)
			}
			snap[table] = append(snap[table], row)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return snap
}

// schema returns a description of the tables and their columns and
// constraints, for comparing two databases.
func schema(ctx context.Context, t *testing.T, dbx *db.DB) []string {
	t.Helper()

	var query string
	switch dbx.DriverName() {
	case "postgres":
		query = `SELECT table_name || '.' || column_name || ' ' || data_type || ' nullable=' || is_nullable || ' default=' || COALESCE(column_default, '')
			FROM information_schema.columns WHERE table_schema = current_schema()
			UNION ALL
			SELECT conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid)
			FROM pg_constraint WHERE connamespace = current_schema()::regnamespace
			ORDER BY 1`
	default:
		query = `SELECT type || ' ' || name || ' ' || tbl_name || ' ' || COALESCE(sql, '')
			FROM sqlite_master ORDER BY type, name`
	}

	var rows []string
	if err := dbx.SelectContext(ctx, &rows, query); err != nil {
		t.Fatalf("read schema: %v", err)
	}
	return rows
}

func insertUnownedRepo(ctx context.Context, dbx *db.DB, name string) error {
	_, err := dbx.ExecContext(ctx, dbx.Rebind(`INSERT INTO repos (name, project_name, description, private, mirror, hidden, updated_at)
		VALUES (?, '', '', false, false, false, CURRENT_TIMESTAMP)`), name)
	return err
}

func TestOptionalRepoOwnerUpgrade(t *testing.T) {
	ctx := config.WithContext(context.Background(), config.DefaultConfig())
	dbx := openMigrationTestDB(ctx, t)

	// A database as the base release leaves it, holding data in every table.
	migrateThrough(ctx, t, dbx, optionalRepoOwnerVersion-1)
	populate(ctx, t, dbx)
	if err := insertUnownedRepo(ctx, dbx, "unowned"); err == nil {
		t.Fatal("before the upgrade, a repository without an owner was stored; want the NOT NULL failure")
	}
	before := snapshot(ctx, t, dbx)

	if err := Migrate(ctx, dbx); err != nil {
		t.Fatalf("Migrate() => %v", err)
	}

	if after := snapshot(ctx, t, dbx); !reflect.DeepEqual(before, after) {
		t.Errorf("upgrade changed the data\nbefore: %v\nafter:  %v", before, after)
	}

	var version int64
	if err := dbx.GetContext(ctx, &version, "SELECT MAX(version) FROM migrations"); err != nil {
		t.Fatal(err)
	}
	if version != optionalRepoOwnerVersion {
		t.Errorf("migration version = %d, want %d", version, optionalRepoOwnerVersion)
	}

	// A repository can now be stored without an owner.
	if err := insertUnownedRepo(ctx, dbx, "unowned"); err != nil {
		t.Fatalf("store a repository without an owner: %v", err)
	}

	// The owner, when given, must still be a user.
	if _, err := dbx.ExecContext(ctx, `INSERT INTO repos (name, project_name, description, private, mirror, hidden, user_id, updated_at)
		VALUES ('ghost', '', '', false, false, false, 999, CURRENT_TIMESTAMP)`); err == nil {
		t.Error("stored a repository owned by a user that does not exist; want a foreign key failure")
	}

	// The tables that reference repos still do: deleting repo1 removes its
	// collaborators, LFS objects and locks, and webhooks.
	if _, err := dbx.ExecContext(ctx, "DELETE FROM repos WHERE name = 'repo1'"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"collabs", "lfs_objects", "lfs_locks", "webhooks", "webhook_events", "webhook_deliveries"} {
		var n int
		if err := dbx.GetContext(ctx, &n, "SELECT COUNT(*) FROM "+table); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s has %d rows after its repository was deleted, want 0", table, n)
		}
	}
}

func TestOptionalRepoOwnerFreshMatchesUpgraded(t *testing.T) {
	ctx := config.WithContext(context.Background(), config.DefaultConfig())

	fresh := openMigrationTestDB(ctx, t)
	if err := Migrate(ctx, fresh); err != nil {
		t.Fatalf("Migrate() fresh => %v", err)
	}

	upgraded := openMigrationTestDB(ctx, t)
	migrateThrough(ctx, t, upgraded, optionalRepoOwnerVersion-1)
	populate(ctx, t, upgraded)
	if err := Migrate(ctx, upgraded); err != nil {
		t.Fatalf("Migrate() upgrade => %v", err)
	}

	if f, u := schema(ctx, t, fresh), schema(ctx, t, upgraded); !reflect.DeepEqual(f, u) {
		t.Errorf("fresh and upgraded schemas differ\nfresh:    %q\nupgraded: %q", f, u)
	}
}

func TestOptionalRepoOwnerRollback(t *testing.T) {
	ctx := config.WithContext(context.Background(), config.DefaultConfig())
	dbx := openMigrationTestDB(ctx, t)
	if err := Migrate(ctx, dbx); err != nil {
		t.Fatalf("Migrate() => %v", err)
	}
	populate(ctx, t, dbx)
	if err := insertUnownedRepo(ctx, dbx, "unowned"); err != nil {
		t.Fatal(err)
	}

	if err := Rollback(ctx, dbx); err != nil {
		t.Fatalf("Rollback() => %v", err)
	}

	// The unowned repository now belongs to the first admin.
	var owner int64
	if err := dbx.GetContext(ctx, &owner, "SELECT user_id FROM repos WHERE name = 'unowned'"); err != nil {
		t.Fatal(err)
	}
	if owner != 1 {
		t.Errorf("owner after rollback = %d, want 1 (admin)", owner)
	}
	if err := insertUnownedRepo(ctx, dbx, "unowned2"); err == nil {
		t.Error("after rollback, a repository without an owner was stored; want the NOT NULL failure")
	}

	// Migrating again lets repositories have no owner.
	if err := Migrate(ctx, dbx); err != nil {
		t.Fatalf("Migrate() after rollback => %v", err)
	}
	if err := insertUnownedRepo(ctx, dbx, "unowned2"); err != nil {
		t.Errorf("store a repository without an owner after migrating again: %v", err)
	}
}

// A rollback that has no admin user to give unowned repositories to fails,
// and the migration's transaction leaves the schema and data as they were.
func TestOptionalRepoOwnerRollbackWithoutAdmin(t *testing.T) {
	ctx := config.WithContext(context.Background(), config.DefaultConfig())
	dbx := openMigrationTestDB(ctx, t)
	if err := Migrate(ctx, dbx); err != nil {
		t.Fatalf("Migrate() => %v", err)
	}
	populate(ctx, t, dbx)
	if err := insertUnownedRepo(ctx, dbx, "unowned"); err != nil {
		t.Fatal(err)
	}
	if _, err := dbx.ExecContext(ctx, "UPDATE users SET admin = false"); err != nil {
		t.Fatal(err)
	}
	before := snapshot(ctx, t, dbx)

	if err := Rollback(ctx, dbx); err == nil {
		t.Fatal("Rollback() with an unowned repository and no admin succeeded; want an error")
	}

	if after := snapshot(ctx, t, dbx); !reflect.DeepEqual(before, after) {
		t.Errorf("failed rollback changed the data\nbefore: %v\nafter:  %v", before, after)
	}
	var version int64
	if err := dbx.GetContext(ctx, &version, "SELECT MAX(version) FROM migrations"); err != nil {
		t.Fatal(err)
	}
	if version != optionalRepoOwnerVersion {
		t.Errorf("migration version after failed rollback = %d, want %d", version, optionalRepoOwnerVersion)
	}
	if err := insertUnownedRepo(ctx, dbx, "unowned2"); err != nil {
		t.Errorf("after the failed rollback, store a repository without an owner: %v", err)
	}
}

// If another connection holds the write lock, the SQLite migration fails with
// SQLITE_BUSY and leaves no state behind: not on the connection that ran it
// (the pool has one connection, so every query reuses it), not in the schema
// and not in the migration version. It then succeeds once the lock is gone.
func TestOptionalRepoOwnerBusySqlite(t *testing.T) {
	if driver := migrationTestConfig(t).DB.Driver; driver != "sqlite" {
		t.Skipf("SQLite only; the environment selects %s", driver)
	}
	ctx := config.WithContext(context.Background(), config.DefaultConfig())
	dsn := filepath.Join(t.TempDir(), "gelato.db") +
		"?_pragma=busy_timeout(100)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"

	dbx, err := db.Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	dbx.SetMaxOpenConns(1)
	migrateThrough(ctx, t, dbx, optionalRepoOwnerVersion-1)
	populate(ctx, t, dbx)

	other, err := db.Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	hold, err := other.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.ExecContext(ctx, "INSERT INTO settings (key, value, updated_at) VALUES ('hold', 'lock', CURRENT_TIMESTAMP)"); err != nil {
		t.Fatal(err)
	}

	err = Migrate(ctx, dbx)
	if err == nil {
		t.Fatal("Migrate() while another connection holds the write lock succeeded; want SQLITE_BUSY")
	}
	if !strings.Contains(err.Error(), "SQLITE_BUSY") {
		t.Fatalf("Migrate() => %v, want SQLITE_BUSY", err)
	}

	checkState := func(wantVersion int64, wantNotNull bool) {
		t.Helper()
		var writable int
		if err := dbx.GetContext(ctx, &writable, "PRAGMA writable_schema"); err != nil {
			t.Fatal(err)
		}
		if writable != 0 {
			t.Errorf("PRAGMA writable_schema = %d on the migrating connection, want 0", writable)
		}
		var version int64
		if err := dbx.GetContext(ctx, &version, "SELECT MAX(version) FROM migrations"); err != nil {
			t.Fatal(err)
		}
		if version != wantVersion {
			t.Errorf("migration version = %d, want %d", version, wantVersion)
		}
		var notNull bool
		if err := dbx.GetContext(ctx, &notNull, `SELECT "notnull" FROM pragma_table_info('repos') WHERE name = 'user_id'`); err != nil {
			t.Fatal(err)
		}
		if notNull != wantNotNull {
			t.Errorf("repos.user_id NOT NULL = %t, want %t", notNull, wantNotNull)
		}
	}

	// The failed migration left nothing behind.
	checkState(optionalRepoOwnerVersion-1, true)
	if err := insertUnownedRepo(ctx, dbx, "unowned"); err == nil {
		t.Error("after the failed migration, a repository without an owner was stored; want the NOT NULL failure")
	}

	// Once the lock is released, the migration succeeds.
	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, dbx); err != nil {
		t.Fatalf("Migrate() after the lock was released => %v", err)
	}
	checkState(optionalRepoOwnerVersion, false)
	if err := insertUnownedRepo(ctx, dbx, "unowned"); err != nil {
		t.Errorf("store a repository without an owner: %v", err)
	}
}
