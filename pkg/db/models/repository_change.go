package models

import (
	"database/sql"
	"time"
)

// RepositoryChange is a repository change under way, recorded until the
// repository's rows and its directory agree again.
type RepositoryChange struct {
	ID int64 `db:"id"`
	// Kind is the change: create, import, rename or delete.
	Kind string `db:"kind"`
	// Name is the repository's name: the name a create or an import
	// claims, the name a rename starts from, or the name a delete removes.
	Name string `db:"name"`
	// NewName is the name a rename gives.
	NewName sql.NullString `db:"new_name"`
	// RepoID is the repository's ID, once it has a row.
	RepoID    sql.NullInt64 `db:"repo_id"`
	CreatedAt time.Time     `db:"created_at"`
}
