package store

import (
	"context"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
)

// CollaboratorStore is an interface for managing collaborators. A
// repository is named by the name it is stored under, matched exactly.
type CollaboratorStore interface {
	GetCollabByUsernameAndRepo(ctx context.Context, h db.Handler, username string, repo string) (models.Collab, error)
	GetCollabByUserIDAndRepoID(ctx context.Context, h db.Handler, userID int64, repoID int64) (models.Collab, error)
	AddCollabByUsernameAndRepo(ctx context.Context, h db.Handler, username string, repo string, level access.AccessLevel) error
	RemoveCollabByUsernameAndRepo(ctx context.Context, h db.Handler, username string, repo string) error
	ListCollabsByRepo(ctx context.Context, h db.Handler, repo string) ([]models.Collab, error)
	ListCollabsByRepoAsUsers(ctx context.Context, h db.Handler, repo string) ([]models.User, error)
}
