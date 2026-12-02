package store

import (
	"context"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
)

// RepositoryChangeStore records the repository changes under way.
type RepositoryChangeStore interface {
	// AddRepositoryChange records a change and returns its ID.
	AddRepositoryChange(ctx context.Context, h db.Handler, change models.RepositoryChange) (int64, error)
	// SetRepositoryChangeRepoID records the ID of the repository a change
	// recorded.
	SetRepositoryChangeRepoID(ctx context.Context, h db.Handler, id int64, repoID int64) error
	// DeleteRepositoryChange removes a change's record.
	DeleteRepositoryChange(ctx context.Context, h db.Handler, id int64) error
	// GetRepositoryChangesAbout returns the records of changes to the
	// repository with ID repoID or to any of names, as old or new name,
	// oldest first.
	GetRepositoryChangesAbout(ctx context.Context, h db.Handler, repoID int64, names ...string) ([]models.RepositoryChange, error)
	// GetRepositoryChanges returns every change recorded, oldest first.
	GetRepositoryChanges(ctx context.Context, h db.Handler) ([]models.RepositoryChange, error)
}
