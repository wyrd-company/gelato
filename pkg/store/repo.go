package store

import (
	"context"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
)

// RepositoryStore is an interface for managing repositories. A repository
// is named by the name it is stored under, matched exactly: the backend
// resolves the name a request gives before it reaches the store.
type RepositoryStore interface {
	GetRepoByName(ctx context.Context, h db.Handler, name string) (models.Repo, error)
	GetRepoByID(ctx context.Context, h db.Handler, id int64) (models.Repo, error)
	GetAllRepos(ctx context.Context, h db.Handler) ([]models.Repo, error)
	GetUserRepos(ctx context.Context, h db.Handler, userID int64) ([]models.Repo, error)
	CreateRepo(ctx context.Context, h db.Handler, name string, userID int64, projectName string, description string, isPrivate bool, isHidden bool, isMirror bool) error
	DeleteRepoByName(ctx context.Context, h db.Handler, name string) error
	DeleteRepoByID(ctx context.Context, h db.Handler, id int64) error
	SetRepoNameByName(ctx context.Context, h db.Handler, name string, newName string) error

	GetRepoProjectNameByName(ctx context.Context, h db.Handler, name string) (string, error)
	SetRepoProjectNameByName(ctx context.Context, h db.Handler, name string, projectName string) error
	GetRepoDescriptionByName(ctx context.Context, h db.Handler, name string) (string, error)
	SetRepoDescriptionByName(ctx context.Context, h db.Handler, name string, description string) error
	GetRepoIsPrivateByName(ctx context.Context, h db.Handler, name string) (bool, error)
	// SetRepoIsPrivateByName sets the private flag and reports whether it
	// changed. It reports false when the flag already had the value or the
	// repository does not exist.
	SetRepoIsPrivateByName(ctx context.Context, h db.Handler, name string, isPrivate bool) (bool, error)
	GetRepoIsHiddenByName(ctx context.Context, h db.Handler, name string) (bool, error)
	SetRepoIsHiddenByName(ctx context.Context, h db.Handler, name string, isHidden bool) error
	GetRepoIsMirrorByName(ctx context.Context, h db.Handler, name string) (bool, error)
	SetRepoIsMirrorByName(ctx context.Context, h db.Handler, name string, isMirror bool) error
}
