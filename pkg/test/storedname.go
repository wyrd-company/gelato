package test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
)

// StoreRepositoryUnder gives the repository stored as name the stored name
// stored, exactly as given, and moves its directory to dir in the data
// path's repos directory. Tests use it for a repository stored under a name
// that the create, import and rename paths do not store, such as one with a
// trailing .git, which data written by an earlier version can hold.
func StoreRepositoryUnder(tb testing.TB, ctx context.Context, dbx *db.DB, dataPath, name, stored, dir string) {
	tb.Helper()
	res, err := dbx.ExecContext(ctx, dbx.Rebind("UPDATE repos SET name = ? WHERE name = ?;"), stored, name)
	if err != nil {
		tb.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		tb.Fatalf("renaming the row of %s to %s: %d rows, %v; want 1", name, stored, n, err)
	}
	repos := filepath.Join(dataPath, "repos")
	if err := os.Rename(filepath.Join(repos, name+".git"), filepath.Join(repos, dir)); err != nil {
		tb.Fatal(err)
	}
}

// StoredRepository returns the row of the repository stored as name, read
// from the database with the name exactly as given.
func StoredRepository(tb testing.TB, ctx context.Context, dbx *db.DB, name string) models.Repo {
	tb.Helper()
	var m models.Repo
	if err := dbx.GetContext(ctx, &m, dbx.Rebind("SELECT * FROM repos WHERE name = ?;"), name); err != nil {
		tb.Fatalf("repository stored as %s: %v", name, err)
	}
	return m
}

// StoredCollaborators returns the number of collaborators of the repository
// stored as name, read from the database with the name exactly as given.
func StoredCollaborators(tb testing.TB, ctx context.Context, dbx *db.DB, name string) int {
	tb.Helper()
	var n int
	if err := dbx.GetContext(ctx, &n, dbx.Rebind(
		"SELECT COUNT(*) FROM collabs JOIN repos ON repos.id = collabs.repo_id WHERE repos.name = ?;"), name); err != nil {
		tb.Fatalf("collaborators of the repository stored as %s: %v", name, err)
	}
	return n
}
