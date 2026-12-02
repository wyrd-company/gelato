package database

import (
	"context"
	"strings"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/store"
)

type repositoryChangeStore struct{}

var _ store.RepositoryChangeStore = (*repositoryChangeStore)(nil)

// AddRepositoryChange implements store.RepositoryChangeStore.
func (*repositoryChangeStore) AddRepositoryChange(ctx context.Context, h db.Handler, change models.RepositoryChange) (int64, error) {
	var id int64
	query := h.Rebind("INSERT INTO repository_changes (kind, name, new_name, repo_id) VALUES (?, ?, ?, ?) RETURNING id;")
	err := h.GetContext(ctx, &id, query, change.Kind, change.Name, change.NewName, change.RepoID)
	return id, db.WrapError(err)
}

// SetRepositoryChangeRepoID implements store.RepositoryChangeStore.
func (*repositoryChangeStore) SetRepositoryChangeRepoID(ctx context.Context, h db.Handler, id int64, repoID int64) error {
	query := h.Rebind("UPDATE repository_changes SET repo_id = ? WHERE id = ?;")
	_, err := h.ExecContext(ctx, query, repoID, id)
	return db.WrapError(err)
}

// DeleteRepositoryChange implements store.RepositoryChangeStore.
func (*repositoryChangeStore) DeleteRepositoryChange(ctx context.Context, h db.Handler, id int64) error {
	query := h.Rebind("DELETE FROM repository_changes WHERE id = ?;")
	_, err := h.ExecContext(ctx, query, id)
	return db.WrapError(err)
}

// GetRepositoryChangesAbout implements store.RepositoryChangeStore.
func (*repositoryChangeStore) GetRepositoryChangesAbout(ctx context.Context, h db.Handler, repoID int64, names ...string) ([]models.RepositoryChange, error) {
	query := "SELECT * FROM repository_changes WHERE repo_id = ?"
	args := []any{repoID}
	if len(names) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")
		query += " OR name IN (" + marks + ") OR new_name IN (" + marks + ")"
		for range 2 {
			for _, name := range names {
				args = append(args, name)
			}
		}
	}
	var changes []models.RepositoryChange
	err := h.SelectContext(ctx, &changes, h.Rebind(query+" ORDER BY id;"), args...)
	return changes, db.WrapError(err)
}

// GetRepositoryChanges implements store.RepositoryChangeStore.
func (*repositoryChangeStore) GetRepositoryChanges(ctx context.Context, h db.Handler) ([]models.RepositoryChange, error) {
	var changes []models.RepositoryChange
	err := h.SelectContext(ctx, &changes, h.Rebind("SELECT * FROM repository_changes ORDER BY id;"))
	return changes, db.WrapError(err)
}
