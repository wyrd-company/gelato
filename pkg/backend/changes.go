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

// recordChange records a change under way, in the transaction tx, and
// returns its ID. A record of an earlier change to the same repository or
// names goes: that change is over, since this one holds the names (see
// claimNames) and the server finished or undid every unfinished change when
// it started, and its record is only left because removing it failed.
// Recovery would otherwise find the repository changed since, and stop.
func (d *Backend) recordChange(ctx context.Context, tx db.Handler, change models.RepositoryChange) (int64, error) {
	names := []string{change.Name}
	if change.NewName.Valid {
		names = append(names, change.NewName.String)
	}
	if err := d.store.DeleteRepositoryChangesAbout(ctx, tx, 0, change.RepoID.Int64, names...); err != nil {
		return 0, err
	}
	return d.store.AddRepositoryChange(ctx, tx, change)
}

// recordNewChange records a change under way in a transaction of its own.
func (d *Backend) recordNewChange(ctx context.Context, change models.RepositoryChange) (id int64, err error) {
	err = d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		id, err = d.recordChange(ctx, tx, change)
		return err
	})
	return id, db.WrapError(err)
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
// repository is one row with one directory again. It acts on a change only
// when the repository's row and directories are exactly as one of the
// change's steps leaves them:
//
//   - A rename whose directory is still at the old path, with nothing at the
//     new path but the rename's own empty directory, has its directory
//     moved. One whose directory is at the new path, with nothing at the old
//     path, is done.
//   - A delete has what is left of its directory removed, unless that is a
//     stored repository's directory, and the LFS storage of the repository
//     it deleted.
//   - A create, or an import, that had not finished has its row, if it had
//     recorded one, its directory and its LFS storage removed. A create's
//     directory is removed only while it holds no more than a new, empty
//     repository.
//
// In any other state it stops, keeps the change's record, and returns an
// error that names the repository, the change, and what it found at each
// path: the server then must not start, and starts once an admin has put
// the repository's directories in one of those states. It logs what it
// does. The server calls it once, before it serves anything, while it holds
// the data path's lock (see LockDataPath).
func (d *Backend) RecoverRepositoryChanges(ctx context.Context) error {
	// The records are read again after each change, oldest first: finishing
	// one can remove the record of another.
	for {
		changes, err := d.store.GetRepositoryChanges(ctx, d.db)
		if err != nil {
			return fmt.Errorf("read unfinished repository changes: %w", db.WrapError(err))
		}
		if len(changes) == 0 {
			return nil
		}
		change := changes[0]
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
			return fmt.Errorf("cannot finish or undo the %s of repository %q (change %d): %w", change.Kind, change.Name, change.ID, err)
		}
		if err := d.store.DeleteRepositoryChange(ctx, d.db, change.ID); err != nil {
			return fmt.Errorf("remove the record of change %d: %w", change.ID, db.WrapError(err))
		}
	}
}

// recoverRename finishes a rename whose new name was recorded with the
// repository's row: it moves the directory from the old path to the new
// one, if it has not moved yet.
func (d *Backend) recoverRename(ctx context.Context, change models.RepositoryChange) error {
	if !change.RepoID.Valid || !change.NewName.Valid {
		return errors.New("the record names no repository or new name")
	}
	oldName, newName := change.Name, change.NewName.String
	op, np := d.repoPath(oldName), d.repoPath(newName)
	m, err := d.store.GetRepoByID(ctx, d.db, change.RepoID.Int64)
	if errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
		return fmt.Errorf("no repository has the recorded ID %d", change.RepoID.Int64)
	}
	if err != nil {
		return fmt.Errorf("read the repository: %w", db.WrapError(err))
	}
	if m.Name != newName {
		return fmt.Errorf("the repository with the recorded ID is stored as %q, not under its new name %q", m.Name, newName)
	}

	atOld, atNew := pathState(op), pathState(np)
	switch {
	case atOld == stateRepository && (atNew == stateAbsent || atNew == stateEmpty):
		if err := os.MkdirAll(filepath.Dir(np), os.ModePerm); err != nil {
			return fmt.Errorf("move the repository to %s: %w", np, err)
		}
		if atNew == stateEmpty {
			_, err = moveOntoClaim(op, np)
		} else {
			err = os.Rename(op, np)
		}
		if err != nil {
			return fmt.Errorf("move the repository to %s: %w", np, err)
		}
		d.logger.Info("finished an interrupted rename by moving the repository's directory", "repo", oldName, "new", newName)
		return nil
	case atOld == stateAbsent && atNew == stateRepository:
		d.logger.Info("dropping the record of a finished rename", "repo", oldName, "new", newName)
		return nil
	default:
		return fmt.Errorf("cannot tell where the repository's directory is: the old path %s is %s, and the new path %s is %s", op, atOld, np, atNew)
	}
}

// recoverRemoval finishes a delete whose row was removed: it removes what is
// left of the directory, and the LFS storage of the repository it deleted.
func (d *Backend) recoverRemoval(ctx context.Context, change models.RepositoryChange) error {
	if change.RepoID.Valid {
		if _, err := d.store.GetRepoByID(ctx, d.db, change.RepoID.Int64); err == nil {
			return fmt.Errorf("the deleted repository, ID %d, still has a row", change.RepoID.Int64)
		} else if !errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
			return fmt.Errorf("read the repository: %w", db.WrapError(err))
		}
	}
	if err := d.removeUnclaimedDir(ctx, change.Name, nil); err != nil {
		return err
	}
	if change.RepoID.Valid {
		removeLFSStorage(d, change.RepoID.Int64, change.Name)
	}
	d.logger.Info("finished an interrupted delete", "repo", change.Name)
	return nil
}

// recoverCreation removes what a create or an import that had not finished
// made: its row, if it recorded one, its directory and its LFS storage.
func (d *Backend) recoverCreation(ctx context.Context, change models.RepositoryChange) error {
	if !change.RepoID.Valid {
		// Nothing was recorded, so only the directory is left. A create's
		// directory holds no more than a new repository; an import's holds
		// whatever its clone wrote.
		var check func(string) error
		if change.Kind == changeCreate {
			check = func(dir string) error {
				if !newRepository(dir) {
					return fmt.Errorf("%s holds more than a new, empty repository", dir)
				}
				return nil
			}
		}
		if err := d.removeUnclaimedDir(ctx, change.Name, check); err != nil {
			return err
		}
		d.logger.Info("removed what an interrupted "+change.Kind+" left", "repo", change.Name)
		return nil
	}

	// The import recorded its repository: the row, under the import's name,
	// and its directory go, as when an import fails.
	m, err := d.store.GetRepoByID(ctx, d.db, change.RepoID.Int64)
	if errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
		return fmt.Errorf("no repository has the recorded ID %d", change.RepoID.Int64)
	}
	if err != nil {
		return fmt.Errorf("read the repository: %w", db.WrapError(err))
	}
	if m.Name != change.Name {
		return fmt.Errorf("the repository with the recorded ID is stored as %q", m.Name)
	}
	if dir := d.repoPath(m.Name); pathState(dir) != stateRepository {
		return fmt.Errorf("the repository's directory %s is %s", dir, pathState(dir))
	}
	if err := d.discardRepository(ctx, &repo{path: d.repoPath(m.Name), repo: m}); err != nil {
		return fmt.Errorf("remove the repository: %w", err)
	}
	removeLFSStorage(d, m.ID, m.Name)
	d.logger.Info("removed what an interrupted import left", "repo", change.Name)
	return nil
}

// removeUnclaimedDir removes the directory of name, which has no repository
// row, if it is there, after check, if it is not nil, has accepted it. It
// fails, removing nothing, when a repository is stored under name, or the
// directory is a stored repository's, as it can be on a file system that
// ignores letter case.
func (d *Backend) removeUnclaimedDir(ctx context.Context, name string, check func(string) error) error {
	if _, err := d.store.GetRepoByName(ctx, d.db, name); err == nil {
		return fmt.Errorf("a repository is stored under %q", name)
	} else if !errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
		return fmt.Errorf("read the repository: %w", db.WrapError(err))
	}
	dir := d.repoPath(name)
	if !somethingAt(dir) {
		return nil
	}
	owner, err := d.storedRepositoryAt(ctx, d.db, dir)
	if err != nil {
		return err
	}
	if owner != "" {
		return fmt.Errorf("%s is the directory of repository %q", dir, owner)
	}
	if check != nil {
		if err := check(dir); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove %s: %w", dir, err)
	}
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
	dir := d.repoPath(name)
	if !somethingAt(dir) {
		return false, nil
	}
	owner, err := d.storedRepositoryAt(ctx, h, dir)
	return owner == "", err
}

// storedRepositoryAt returns the name of the stored repository whose
// directory is dir, the same file, or "" if there is none.
func (d *Backend) storedRepositoryAt(ctx context.Context, h db.Handler, dir string) (string, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	repos, err := d.store.GetAllRepos(ctx, h)
	if err != nil {
		return "", db.WrapError(err)
	}
	for _, m := range repos {
		if other, err := os.Stat(d.repoPath(m.Name)); err == nil && os.SameFile(fi, other) {
			return m.Name, nil
		}
	}
	return "", nil
}

// dirState is what recovery finds at a repository path.
type dirState string

const (
	stateAbsent     dirState = "absent"
	stateEmpty      dirState = "an empty directory"
	stateRepository dirState = "a Git repository"
	stateOther      dirState = "something other than a Git repository"
)

// pathState returns what is at path. A Git repository is a directory with a
// HEAD file.
func pathState(path string) dirState {
	switch {
	case !somethingAt(path):
		return stateAbsent
	case isGitDir(path):
		return stateRepository
	}
	if entries, err := os.ReadDir(path); err == nil && len(entries) == 0 {
		return stateEmpty
	}
	return stateOther
}

// newRepository reports whether dir holds no more than a create leaves
// before it records the repository: it is empty, or a bare repository, or
// part of one, with no objects and no refs.
func newRepository(dir string) bool {
	empty := true
	for _, sub := range []string{"objects", "refs"} {
		if err := filepath.WalkDir(filepath.Join(dir, sub), func(_ string, e fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !e.IsDir() {
				empty = false
				return filepath.SkipAll
			}
			return nil
		}); err != nil {
			return false
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, "packed-refs")); err == nil && fi.Size() > 0 {
		return false
	}
	return empty
}

// isGitDir reports whether path is a Git repository's directory.
func isGitDir(path string) bool {
	_, err := os.Stat(filepath.Join(path, "HEAD"))
	return err == nil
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
// name. The removal is recorded as a delete until the directory is gone,
// and replaces the record of the import (see recordChange). The delete webhook is
// prepared and sent if it can be: removing the repository never waits on
// it.
func (d *Backend) discardRepository(ctx context.Context, r proto.Repository) error {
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
