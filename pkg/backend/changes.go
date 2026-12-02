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
	"strings"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/hooks"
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
// returns its ID. replaces is the ID of the caller's own record that this
// change takes over, as the removal of a failed import takes over the
// import's, or 0; it goes in the same transaction.
//
// Any other record of a change to the same repository or names must be of
// a change that has finished, left only because removing its record
// failed: that record goes too, so it cannot stop a later start. A change
// that has not finished, such as a rename whose move and restore both
// failed, keeps its record, and this change is refused with
// proto.ErrRepoChangeUnfinished: the next start finishes that change, or
// says why it cannot. The caller records its change before it changes the
// row, so that the rows are as the earlier change left them.
func (d *Backend) recordChange(ctx context.Context, tx db.Handler, change models.RepositoryChange, replaces int64) (int64, error) {
	if replaces != 0 {
		if err := d.store.DeleteRepositoryChange(ctx, tx, replaces); err != nil {
			return 0, err
		}
	}
	names := []string{change.Name}
	if change.NewName.Valid {
		names = append(names, change.NewName.String)
	}
	earlier, err := d.store.GetRepositoryChangesAbout(ctx, tx, change.RepoID.Int64, names...)
	if err != nil {
		return 0, err
	}
	for _, e := range earlier {
		finished, err := d.changeFinished(ctx, tx, e)
		if err != nil {
			return 0, err
		}
		if !finished {
			d.logger.Error("refusing a repository change while an earlier one has not finished",
				"kind", change.Kind, "repo", change.Name, "earlier", e.Kind, "earlier_repo", e.Name, "earlier_id", e.ID)
			return 0, proto.ErrRepoChangeUnfinished
		}
		if err := d.store.DeleteRepositoryChange(ctx, tx, e.ID); err != nil {
			return 0, err
		}
	}
	return d.store.AddRepositoryChange(ctx, tx, change)
}

// changeFinished reports whether the recorded change has finished: the
// repository's row and directories are as recovery finds them when it only
// drops the record. A rename's row is under the new name, its directory is
// at the new path and nothing is at the old one. A delete's repository has
// no row and nothing is at its path. A create or an import left nothing:
// no row under its name, or with its recorded ID, and nothing at its path.
func (d *Backend) changeFinished(ctx context.Context, h db.Handler, change models.RepositoryChange) (bool, error) {
	rowWithID := func() (models.Repo, bool, error) {
		if !change.RepoID.Valid {
			return models.Repo{}, false, nil
		}
		m, err := d.store.GetRepoByID(ctx, h, change.RepoID.Int64)
		if errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
			return models.Repo{}, false, nil
		}
		return m, err == nil, err
	}
	m, found, err := rowWithID()
	if err != nil {
		return false, err
	}
	switch change.Kind {
	case changeRename:
		return found && change.NewName.Valid && m.Name == change.NewName.String &&
			pathState(d.repoPath(change.NewName.String)) == stateRepository &&
			pathState(d.repoPath(change.Name)) == stateAbsent, nil
	case changeDelete:
		return !found && pathState(d.repoPath(change.Name)) == stateAbsent, nil
	case changeCreate, changeImport:
		if found {
			return false, nil
		}
		if _, err := d.store.GetRepoByName(ctx, h, change.Name); err == nil {
			return false, nil
		} else if !errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
			return false, err
		}
		return pathState(d.repoPath(change.Name)) == stateAbsent, nil
	default:
		return false, nil
	}
}

// recordNewChange records a change under way in a transaction of its own.
func (d *Backend) recordNewChange(ctx context.Context, change models.RepositoryChange) (id int64, err error) {
	err = d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		id, err = d.recordChange(ctx, tx, change, 0)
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
//   - A delete has what is left of its directory removed, unless a
//     repository is stored under the name or the directory is a stored
//     repository's, and the LFS storage of the repository it deleted.
//   - A create that had not finished has its directory removed while every
//     file in it is one git init or registering the repository writes.
//   - An import that had not recorded its repository has its directory
//     removed while every file in it is one git init, registering the
//     repository or a clone writes. One that had has its row, directory and
//     LFS storage removed while the row is under the import's name and the
//     directory is a Git repository.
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
		// Nothing was recorded, so only the directory is left, holding no
		// more than the step that stopped can have written: for a create,
		// git init and the files registering the repository writes; for an
		// import, also what its clone can have written.
		written, err := initPaths()
		if err != nil {
			return fmt.Errorf("list what git init writes: %w", err)
		}
		allowed := createWrites(written)
		if change.Kind == changeImport {
			allowed = importWrites(written)
		}
		check := func(dir string) error {
			stray, err := firstStray(dir, allowed)
			if err != nil {
				return err
			}
			if stray != "" {
				return fmt.Errorf("%s holds %s, which the %s does not write", dir, stray, change.Kind)
			}
			return nil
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
	if err := d.discardRepository(ctx, &repo{path: d.repoPath(m.Name), repo: m}, change.ID); err != nil {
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

// initPaths returns what git init --bare writes with this server's git and
// its configuration, templates included: each path, relative to the
// repository and separated by slashes, with whether it is a directory. It
// runs git init in a temporary directory to find out.
func initPaths() (map[string]bool, error) {
	tmp, err := os.MkdirTemp("", "gelato-init-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp) //nolint:errcheck
	dir := filepath.Join(tmp, "new.git")
	if _, err := git.Init(dir, true); err != nil {
		return nil, err
	}
	paths := make(map[string]bool)
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		paths[filepath.ToSlash(rel)] = e.IsDir()
		return nil
	})
	return paths, err
}

// createWrites returns the test for what a create can have written to its
// directory before it recorded the repository: what git init writes
// (written, see initPaths), and the description, the git daemon's export
// file and the hooks that registering the repository writes.
func createWrites(written map[string]bool) func(rel string, isDir bool) bool {
	registered := map[string]bool{
		"description":          false,
		"git-daemon-export-ok": false,
		"hooks":                true,
	}
	for _, hook := range []string{hooks.PreReceiveHook, hooks.UpdateHook, hooks.PostReceiveHook, hooks.PostUpdateHook} {
		registered["hooks/"+hook] = false
		registered["hooks/"+hook+".d"] = true
		registered["hooks/"+hook+".d/soft-serve"] = false
	}
	return func(rel string, isDir bool) bool {
		if dir, ok := written[rel]; ok && dir == isDir {
			return true
		}
		dir, ok := registered[rel]
		return ok && dir == isDir
	}
}

// importWrites returns the test for what an import can have written to its
// directory before it recorded the repository: what a create can (see
// createWrites), and what a clone adds: objects, refs, ref logs, packed
// refs, the fetch head, the shallow file and git's lock files for them.
func importWrites(written map[string]bool) func(rel string, isDir bool) bool {
	created := createWrites(written)
	return func(rel string, isDir bool) bool {
		if created(rel, isDir) {
			return true
		}
		top, _, nested := strings.Cut(rel, "/")
		switch top {
		case "objects", "refs", "logs":
			return true
		}
		if nested {
			return false
		}
		switch strings.TrimSuffix(rel, ".lock") {
		case "packed-refs", "FETCH_HEAD", "shallow", "config", "HEAD":
			return !isDir
		}
		return false
	}
}

// firstStray returns the first path in dir, relative to it, that allowed
// does not accept, or "" if it accepts every one. A symbolic link counts as
// a file.
func firstStray(dir string, allowed func(rel string, isDir bool) bool) (string, error) {
	var stray string
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		if !allowed(filepath.ToSlash(rel), e.IsDir()) {
			stray = filepath.ToSlash(rel)
			return filepath.SkipAll
		}
		return nil
	})
	return stray, err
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
// name. The removal is recorded as a delete until the directory is gone.
// replaces is the record of the import whose repository it removes, or 0;
// the delete's record takes its place (see recordChange). The delete webhook is
// prepared and sent if it can be: removing the repository never waits on
// it.
func (d *Backend) discardRepository(ctx context.Context, r proto.Repository, replaces int64) error {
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
		removal, err = d.recordChange(ctx, tx, models.RepositoryChange{
			Kind:   changeDelete,
			Name:   m.Name,
			RepoID: sql.NullInt64{Int64: m.ID, Valid: true},
		}, replaces)
		if err != nil {
			return err
		}
		return d.store.DeleteRepoByID(ctx, tx, r.ID())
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
