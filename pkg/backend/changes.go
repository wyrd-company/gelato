package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/webhook"
)

// The kinds of repository change recorded while they are under way (see
// models.RepositoryChange).
const (
	changeCreate = "create"
	changeImport = "import"
	changeRename = "rename"
	changeDelete = "delete"
)

// reachedStep is called as a repository change passes each step at which
// its row and its directory disagree until the next one. Tests replace it to
// stop the process there.
var reachedStep = func(string) {}

// recordChange records a change under way and returns its ID.
func (d *Backend) recordChange(ctx context.Context, h db.Handler, change models.RepositoryChange) (int64, error) {
	return d.store.AddRepositoryChange(ctx, h, change)
}

// clearChange removes the record of a change that is done or undone. A
// failure is logged: the server that starts next finds the record and the
// repository as the change left it, and only removes the record.
func (d *Backend) clearChange(ctx context.Context, id int64) {
	if err := d.store.DeleteRepositoryChange(context.WithoutCancel(ctx), d.db, id); err != nil {
		d.logger.Error("failed to remove the record of a repository change", "id", id, "err", err)
	}
}

// RecoverRepositoryChanges finishes or undoes every repository change a
// server left unfinished by exiting in the middle of it, so that each
// repository is one row with one directory again. A rename whose new name
// was recorded has its directory moved, or, when that cannot be done, is
// given its old name back. A delete has its directory removed. A create or
// an import that had not finished has its row, its directory and its LFS
// storage removed. It logs what it does, and returns an error, naming the
// change, when it can neither finish nor undo one: the server then must not
// serve the repository. The server calls it once, before it serves
// anything, while it holds the data path's lock (see LockDataPath).
func (d *Backend) RecoverRepositoryChanges(ctx context.Context) error {
	changes, err := d.store.GetRepositoryChanges(ctx, d.db)
	if err != nil {
		return fmt.Errorf("read unfinished repository changes: %w", db.WrapError(err))
	}
	for _, change := range changes {
		var err error
		switch change.Kind {
		case changeRename:
			err = d.recoverRename(ctx, change)
		case changeDelete:
			err = d.recoverRemoval(ctx, change)
		case changeCreate, changeImport:
			err = d.recoverCreation(ctx, change)
		default:
			err = fmt.Errorf("unknown kind %q", change.Kind)
		}
		if err != nil {
			return fmt.Errorf("%s of repository %q (change %d): %w", change.Kind, change.Name, change.ID, err)
		}
		if err := d.store.DeleteRepositoryChange(ctx, d.db, change.ID); err != nil {
			return fmt.Errorf("remove the record of change %d: %w", change.ID, db.WrapError(err))
		}
	}
	return nil
}

// recoverRename finishes a rename whose new name was recorded: the row has
// the new name, and the directory moves there unless it already has. When
// the directory cannot move, because something other than the repository
// is at the new name's directory, the row gets its old name back instead.
// A record the rename left behind after it finished, because removing it
// failed, changes nothing.
func (d *Backend) recoverRename(ctx context.Context, change models.RepositoryChange) error {
	if !change.RepoID.Valid || !change.NewName.Valid {
		return errors.New("the record names no repository or new name")
	}
	oldName, newName := change.Name, change.NewName.String
	m, err := d.store.GetRepoByID(ctx, d.db, change.RepoID.Int64)
	if errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
		d.logger.Info("dropping the record of a rename: the repository has since been deleted", "repo", oldName, "new", newName)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the repository: %w", db.WrapError(err))
	}
	op, np := d.repoPath(oldName), d.repoPath(newName)

	switch m.Name {
	case newName:
	case oldName:
		// The rename was undone, and only the record is left. An empty
		// directory at the new name is the rename's claim.
		if emptyOrAbsent(np) {
			_ = os.Remove(np)
		}
		d.logger.Info("dropping the record of a rename that was undone", "repo", oldName, "new", newName)
		return nil
	default:
		d.logger.Info("dropping the record of a rename: the repository has since been renamed again", "repo", oldName, "new", newName, "now", m.Name)
		return nil
	}

	switch {
	case isGitDir(np):
		// The directory moved: only the record is left.
		d.logger.Info("dropping the record of a finished rename", "repo", oldName, "new", newName)
		return nil
	case isGitDir(op) && emptyOrAbsent(np):
		if err := os.MkdirAll(filepath.Dir(np), os.ModePerm); err != nil {
			return fmt.Errorf("move the repository to its new name: %w", err)
		}
		if somethingAt(np) {
			_, err = moveOntoClaim(op, np)
		} else {
			err = os.Rename(op, np)
		}
		if err != nil {
			return fmt.Errorf("move the repository to its new name: %w", err)
		}
		d.logger.Info("finished an interrupted rename by moving the repository's directory", "repo", oldName, "new", newName)
		return nil
	case isGitDir(op):
		// Something other than the repository is at the new name: the
		// rename is undone, and what is there is left for an admin.
		if err := d.setRepoName(ctx, newName, oldName); err != nil {
			return err
		}
		d.logger.Warn("undid an interrupted rename: something else is at the new name's directory", "repo", oldName, "new", newName, "path", np)
		return nil
	default:
		return fmt.Errorf("the repository's directory is at neither %s nor %s", op, np)
	}
}

// setRepoName renames a repository's row.
func (d *Backend) setRepoName(ctx context.Context, from, to string) error {
	if err := d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		return d.store.SetRepoNameByName(ctx, tx, from, to)
	}); err != nil {
		return fmt.Errorf("rename the repository's row from %q to %q: %w", from, to, db.WrapError(err))
	}
	return nil
}

// recoverRemoval finishes a delete whose row was removed: its directory goes
// too, unless the directory is a stored repository's.
func (d *Backend) recoverRemoval(ctx context.Context, change models.RepositoryChange) error {
	leftover, err := d.leftoverDir(ctx, d.db, change.Name)
	if err != nil {
		return err
	}
	if leftover {
		if err := os.RemoveAll(d.repoPath(change.Name)); err != nil {
			return fmt.Errorf("remove the directory: %w", err)
		}
		d.logger.Info("finished an interrupted delete by removing its directory", "repo", change.Name)
	}
	if change.RepoID.Valid {
		removeLFSStorage(d, change.RepoID.Int64, change.Name)
	}
	return nil
}

// recoverCreation removes what a create or an import that had not finished
// made: its row, when it was recorded, its directory, unless that is a
// stored repository's, and its LFS storage.
func (d *Backend) recoverCreation(ctx context.Context, change models.RepositoryChange) error {
	if change.RepoID.Valid {
		m, err := d.store.GetRepoByID(ctx, d.db, change.RepoID.Int64)
		switch {
		case err == nil:
			if err := d.db.TransactionContext(ctx, func(tx *db.Tx) error {
				return d.store.DeleteRepoByID(ctx, tx, m.ID)
			}); err != nil {
				return fmt.Errorf("remove the repository's row: %w", db.WrapError(err))
			}
			if err := os.RemoveAll(d.repoPath(m.Name)); err != nil {
				return fmt.Errorf("remove the directory: %w", err)
			}
		case !errors.Is(db.WrapError(err), db.ErrRecordNotFound):
			return fmt.Errorf("read the repository: %w", db.WrapError(err))
		}
		removeLFSStorage(d, change.RepoID.Int64, change.Name)
	}
	leftover, err := d.leftoverDir(ctx, d.db, change.Name)
	if err != nil {
		return err
	}
	if leftover {
		if err := os.RemoveAll(d.repoPath(change.Name)); err != nil {
			return fmt.Errorf("remove the directory: %w", err)
		}
	}
	d.logger.Info("removed what an interrupted "+change.Kind+" left", "repo", change.Name)
	return nil
}

// removeLFSStorage removes a repository's LFS storage, logging a failure.
func removeLFSStorage(d *Backend, repoID int64, name string) {
	lfsRoot := filepath.Join(d.cfg.DataPath, "lfs", strconv.FormatInt(repoID, 10))
	if err := os.RemoveAll(lfsRoot); err != nil {
		d.logger.Error("failed to remove lfs storage", "repo", name, "err", err)
	}
}

// leftoverDir reports whether something is at the directory of name, which
// has no repository row, and it is not the directory of a stored
// repository, which it can be on a file system that ignores letter case:
// a directory with no repository, to remove.
func (d *Backend) leftoverDir(ctx context.Context, h db.Handler, name string) (bool, error) {
	fi, err := os.Stat(d.repoPath(name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	repos, err := d.store.GetAllRepos(ctx, h)
	if err != nil {
		return false, db.WrapError(err)
	}
	for _, m := range repos {
		if other, err := os.Stat(d.repoPath(m.Name)); err == nil && os.SameFile(fi, other) {
			return false, nil
		}
	}
	return true, nil
}

// isGitDir reports whether path is a Git repository's directory.
func isGitDir(path string) bool {
	_, err := os.Stat(filepath.Join(path, "HEAD"))
	return err == nil
}

// emptyOrAbsent reports whether nothing is at path or it is an empty
// directory.
func emptyOrAbsent(path string) bool {
	entries, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return err == nil && len(entries) == 0
}

// somethingAt reports whether anything is at path.
func somethingAt(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// discardRepository removes the repository r, by its ID: the row with r's
// ID and the directory of the name that row has. A failed import, or a
// push that created a repository and failed, removes its repository this
// way, so it never removes another repository that has come to hold the
// name. changeID is the change the removal finishes, or 0; the removal is
// recorded as a delete until the directory is gone. The delete webhook is
// prepared and sent if it can be: removing the repository never waits on
// it.
func (d *Backend) discardRepository(ctx context.Context, r proto.Repository, changeID int64) error {
	wh, whErr := webhook.NewRepositoryEvent(ctx, proto.UserFromContext(ctx), r, webhook.RepositoryEventActionDelete)
	if whErr != nil {
		d.logger.Error("failed to prepare the delete webhook", "repo", r.Name(), "err", whErr)
	}

	// The row goes first, by its ID, and the directory of the name it had
	// once that is committed.
	dir := d.RepositoryPath(r)
	var removal int64
	if err := d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		m, err := d.store.GetRepoByID(ctx, tx, r.ID())
		if err != nil {
			return err
		}
		dir = d.repoPath(m.Name)
		if err := d.store.DeleteRepoByID(ctx, tx, r.ID()); err != nil {
			return err
		}
		if changeID != 0 {
			if err := d.store.DeleteRepositoryChange(ctx, tx, changeID); err != nil {
				return err
			}
		}
		removal, err = d.recordChange(ctx, tx, models.RepositoryChange{
			Kind:   changeDelete,
			Name:   m.Name,
			RepoID: sql.NullInt64{Int64: m.ID, Valid: true},
		})
		return err
	}); err != nil {
		return wrapRepoError(err)
	}
	reachedStep("discard:committed")
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	d.clearChange(ctx, removal)

	if whErr == nil {
		if err := webhook.SendEvent(ctx, wh); err != nil {
			d.logger.Error("failed to send the delete webhook", "repo", r.Name(), "err", err)
		}
	}
	return nil
}
