package migrate

import (
	"context"

	"github.com/wyrd-company/gelato/pkg/db"
)

const (
	optionalRepoOwnerName    = "optional repo owner"
	optionalRepoOwnerVersion = 4
)

// Let a repository have no owning user. A user authenticated by an OpenBao
// SSH certificate has no row in users, so the repository they create is
// stored with a NULL user_id. See wyrd-company/gelato#28.
//
// Both databases change the constraint in place with
// ALTER TABLE ... ALTER COLUMN, inside the migration's transaction. For
// SQLite this needs SQLite 3.53, which modernc.org/sqlite bundles; an older
// SQLite rejects the statement and the migration fails without changing
// anything. Rebuilding the table instead would cascade-delete the rows that
// reference repos, because foreign keys cannot be turned off inside a
// transaction.
//
// Rolling back gives each unowned repository to the first admin user, then
// requires an owner again. Without an admin user, rollback fails and leaves
// the schema as it was.
var optionalRepoOwner = Migration{
	Name:    optionalRepoOwnerName,
	Version: optionalRepoOwnerVersion,
	Migrate: func(ctx context.Context, tx *db.Tx) error {
		return migrateUp(ctx, tx, optionalRepoOwnerVersion, optionalRepoOwnerName)
	},
	Rollback: func(ctx context.Context, tx *db.Tx) error {
		return migrateDown(ctx, tx, optionalRepoOwnerVersion, optionalRepoOwnerName)
	},
}
