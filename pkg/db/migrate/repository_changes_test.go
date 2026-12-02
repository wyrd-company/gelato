package migrate

import (
	"context"
	"testing"

	"github.com/wyrd-company/gelato/pkg/config"
)

// Migration 5 adds the table that records repository changes under way.
// Rolling it back drops the table, and migrating again adds it back, empty.
func TestRepositoryChangesMigration(t *testing.T) {
	latestIs(t, repositoryChangesVersion)
	ctx := config.WithContext(context.Background(), config.DefaultConfig())
	dbx := openMigrationTestDB(ctx, t)
	if err := Migrate(ctx, dbx); err != nil {
		t.Fatalf("Migrate() => %v", err)
	}

	count := func() (int, error) {
		var n int
		err := dbx.GetContext(ctx, &n, "SELECT COUNT(*) FROM repository_changes")
		return n, err
	}
	if _, err := dbx.ExecContext(ctx, dbx.Rebind(`INSERT INTO repository_changes (kind, name, new_name, repo_id) VALUES (?, ?, ?, ?)`),
		"rename", "before", "after", 1); err != nil {
		t.Fatalf("record a change: %v", err)
	}
	if n, err := count(); err != nil || n != 1 {
		t.Fatalf("recorded changes = %d, %v; want 1", n, err)
	}

	if err := Rollback(ctx, dbx); err != nil {
		t.Fatalf("Rollback() => %v", err)
	}
	if _, err := count(); err == nil {
		t.Error("the table of repository changes is still there after the rollback")
	}
	var version int64
	if err := dbx.GetContext(ctx, &version, "SELECT MAX(version) FROM migrations"); err != nil {
		t.Fatal(err)
	}
	if version != repositoryChangesVersion-1 {
		t.Errorf("migration version after rollback = %d, want %d", version, repositoryChangesVersion-1)
	}

	if err := Migrate(ctx, dbx); err != nil {
		t.Fatalf("Migrate() after rollback => %v", err)
	}
	if n, err := count(); err != nil || n != 0 {
		t.Errorf("recorded changes after migrating again = %d, %v; want 0", n, err)
	}
}
