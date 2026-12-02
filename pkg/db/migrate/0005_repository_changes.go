package migrate

import (
	"context"

	"github.com/wyrd-company/gelato/pkg/db"
)

const (
	repositoryChangesName    = "repository changes"
	repositoryChangesVersion = 5
)

// Record the repository changes that are under way, each until its
// database rows and its directory agree again: a create or an import from
// before it claims the directory, a rename from the commit of the new name
// until the directory has moved, and a delete from the commit until the
// directory is gone. A server that starts finds the changes an earlier one
// left unfinished here, and finishes or undoes them. The table has no rows
// while no change is under way, so rolling back drops it.
var repositoryChanges = Migration{
	Name:    repositoryChangesName,
	Version: repositoryChangesVersion,
	Migrate: func(ctx context.Context, tx *db.Tx) error {
		return migrateUp(ctx, tx, repositoryChangesVersion, repositoryChangesName)
	},
	Rollback: func(ctx context.Context, tx *db.Tx) error {
		return migrateDown(ctx, tx, repositoryChangesVersion, repositoryChangesName)
	},
}
