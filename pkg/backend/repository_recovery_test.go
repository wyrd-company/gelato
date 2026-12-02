package backend

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
)

// These tests cover a server that exits in the middle of a create, an
// import, a rename or a delete, between the step that changes the database
// and the step that changes the directory: the next server to start on the
// same data path and database finishes or undoes the change before it
// serves anything, so that every repository is one row with one directory
// holding its files, and no name is left taken by a directory with no
// repository.

// A process-exit test runs its operation in a child process, the test binary
// running the same test, which gets the data path and the database in these
// variables and exits with exitCode at the step named in exitStepEnv (see
// reachedStep).
const (
	exitDataEnv   = "GELATO_EXIT_TEST_DATA_PATH"
	exitDriverEnv = "GELATO_EXIT_TEST_DB_DRIVER"
	exitDSNEnv    = "GELATO_EXIT_TEST_DB_DATA_SOURCE"
	exitStepEnv   = "GELATO_EXIT_TEST_STEP"
	exitCode      = 77
)

// exitTest returns the backend a process-exit test sets its repositories up
// on. In the child process exitAt starts, it instead runs op on the parent's
// data path and database, exits when op reaches the step exitAt names, as a
// server that is killed there does, and so never returns.
func exitTest(t *testing.T, op func(*testServer) error) *testServer {
	t.Helper()
	dataPath := os.Getenv(exitDataEnv)
	if dataPath == "" {
		return newTestServer(t)
	}

	cfg := config.DefaultConfig()
	cfg.DataPath = dataPath
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	cfg.DB.Driver = os.Getenv(exitDriverEnv)
	cfg.DB.DataSource = os.Getenv(exitDSNEnv)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	dbx, err := db.Open(context.Background(), cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	s := startTestServer(t, cfg, dbx)
	step := os.Getenv(exitStepEnv)
	reachedStep = func(name string) {
		if name == step {
			os.Exit(exitCode)
		}
	}
	err = op(s)
	t.Fatalf("the operation ended without reaching %s: %v", step, err)
	return nil
}

// exitAt runs the test's operation (see exitTest) in a child process on s's
// data path and database, and waits for it to exit at step. It then starts
// the backend again on them, as the next server would, and returns it once
// it has recovered (see restart).
func (s *testServer) exitAt(t *testing.T, step string) *testServer {
	t.Helper()
	parts := strings.Split(t.Name(), "/")
	for i, p := range parts {
		parts[i] = "^" + regexp.QuoteMeta(p) + "$"
	}
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run="+strings.Join(parts, "/"), "-test.count=1") //nolint:gosec
	child.Env = append(os.Environ(),
		exitDataEnv+"="+s.cfg.DataPath,
		exitDriverEnv+"="+s.cfg.DB.Driver,
		exitDSNEnv+"="+s.cfg.DB.DataSource,
		exitStepEnv+"="+step,
	)
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != exitCode {
		t.Fatalf("the operation did not exit at %s: %v\n%s", step, err, out)
	}
	return s.restart(t)
}

// restart starts the backend again on s's data path and a new connection to
// its database, and recovers the changes a server left unfinished, as the
// serve command does before it serves anything.
func (s *testServer) restart(t *testing.T) *testServer {
	t.Helper()
	dbx, err := db.Open(s.ctx, s.cfg.DB.Driver, s.cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	next := startTestServer(t, s.cfg, dbx)
	if err := next.be.RecoverRepositoryChanges(next.ctx); err != nil {
		t.Fatalf("recovering unfinished changes: %v", err)
	}
	return next
}

// checkWhole checks that name is the repository with ID id, and that its
// directory is a repository holding the marker content.
func (s *testServer) checkWhole(t *testing.T, name string, id int64, content string) {
	t.Helper()
	r, err := s.be.Repository(s.ctx, name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if r.ID() != id {
		t.Errorf("%s is repository %d, want %d", name, r.ID(), id)
	}
	if !isGitDir(s.be.RepositoryPath(r)) {
		t.Errorf("%s's directory is not a repository", name)
	}
	checkMarker(t, s.be.RepositoryPath(r), content)
}

// checkFree checks that nothing has name: no row, no directory and no LFS
// storage for the repository with ID id, if it is not 0, and that a
// repository can be created under it.
func (s *testServer) checkFree(t *testing.T, name string, id int64) {
	t.Helper()
	if _, err := s.be.Repository(s.ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("%s: %v, want %v", name, err, proto.ErrRepoNotFound)
	}
	if pathExists(t, s.be.repoPath(name)) {
		t.Errorf("%s's directory is still there: %v", name, treeOf(t, s.be.repoPath(name)))
	}
	if id != 0 {
		if _, err := s.be.store.GetRepoByID(s.ctx, s.be.db, id); !errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
			t.Errorf("repository %d: %v, want no row", id, err)
		}
		if lfs := filepath.Join(s.cfg.DataPath, "lfs", strconv.FormatInt(id, 10)); pathExists(t, lfs) {
			t.Errorf("repository %d's LFS storage is still there", id)
		}
	}
	if _, err := s.be.CreateRepository(s.ctx, name, proto.UserFromContext(s.ctx), proto.RepositoryOptions{}); err != nil {
		t.Errorf("CreateRepository(%s) = %v", name, err)
	}
}

// checkNoChanges checks that no unfinished change is recorded.
func (s *testServer) checkNoChanges(t *testing.T) {
	t.Helper()
	changes, err := s.be.store.GetRepositoryChanges(s.ctx, s.be.db)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Errorf("unfinished changes after recovery: %+v", changes)
	}
}

// writeLFSObject puts a file in the LFS storage of the repository r.
func (s *testServer) writeLFSObject(t *testing.T, r proto.Repository) {
	t.Helper()
	dir := filepath.Join(s.cfg.DataPath, "lfs", strconv.FormatInt(r.ID(), 10), "objects")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "object"), []byte("lfs"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A server that exits once a rename has renamed the row, before the new
// name's directory is claimed, leaves the move to the next server, which
// makes it: the repository, with its files, is at its new name, and its old
// name is free.
func TestRenameFinishesAfterAnExitBeforeItsClaim(t *testing.T) {
	s := exitTest(t, func(s *testServer) error { return s.be.RenameRepository(s.ctx, "before", "team/after") })
	r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(r), "original")

	next := s.exitAt(t, "rename:committed")
	next.checkWhole(t, "team/after", r.ID(), "original")
	next.checkNoChanges(t)
	next.checkFree(t, "before", 0)
}

// A server that exits once a rename has claimed the new name's directory,
// before it moves the repository there, leaves the move to the next server,
// which makes it.
func TestRenameFinishesAfterAnExitBeforeItsMove(t *testing.T) {
	s := exitTest(t, func(s *testServer) error { return s.be.RenameRepository(s.ctx, "before", "after") })
	r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(r), "original")

	next := s.exitAt(t, "rename:claimed")
	next.checkWhole(t, "after", r.ID(), "original")
	next.checkNoChanges(t)
	next.checkFree(t, "before", 0)
}

// A server that exits once a delete has removed the row, before it removes
// the directory, leaves the rest to the next server, which removes the
// directory and the LFS storage: the name is free.
func TestDeleteFinishesAfterAnExit(t *testing.T) {
	s := exitTest(t, func(s *testServer) error { return s.be.DeleteRepository(s.ctx, "doomed") })
	r := s.createTestRepo(t, "doomed", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(r), "original")
	s.writeLFSObject(t, r)
	kept := s.createTestRepo(t, "kept", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(kept), "kept")

	next := s.exitAt(t, "delete:committed")
	next.checkNoChanges(t)
	next.checkFree(t, "doomed", r.ID())
	next.checkWhole(t, "kept", kept.ID(), "kept")
}

// A server that exits once a create has claimed its directory, before it
// records the repository, leaves the next server to remove the directory:
// the name is free.
func TestCreateLeavesNothingAfterAnExit(t *testing.T) {
	s := exitTest(t, func(s *testServer) error {
		_, err := s.be.CreateRepository(s.ctx, "half", proto.UserFromContext(s.ctx), proto.RepositoryOptions{})
		return err
	})

	next := s.exitAt(t, "create:claimed")
	next.checkNoChanges(t)
	next.checkFree(t, "half", 0)
}

// A server that exits during a push that created its repository, once the
// push has failed and its repository's row is removed, before the directory
// is, leaves the next server to remove the directory: the name is free.
func TestFailedPushLeavesNothingAfterAnExit(t *testing.T) {
	s := exitTest(t, func(s *testServer) error {
		r, finish, err := s.be.CreateRepositoryForPush(s.ctx, "pushed", proto.UserFromContext(s.ctx), proto.RepositoryOptions{})
		if err != nil {
			return err
		}
		writeMarker(t, s.be.RepositoryPath(r), "pushed")
		finish(false)
		return nil
	})

	next := s.exitAt(t, "discard:committed")
	next.checkNoChanges(t)
	next.checkFree(t, "pushed", 0)
}

// importTest is exitTest for an import of name from a repository served over
// SSH: the operation the child runs imports it.
func importTest(t *testing.T, name string) *testServer {
	t.Helper()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}
	remoteEnv := "GELATO_EXIT_TEST_REMOTE"
	s := exitTest(t, func(s *testServer) error {
		_, err := s.be.ImportRepository(s.ctx, name, proto.UserFromContext(s.ctx), os.Getenv(remoteEnv), proto.RepositoryOptions{})
		return err
	})
	clientKey := test.WriteClientKey(t, s.cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)
	t.Setenv(remoteEnv, "ssh://git@"+srv.Addr+"/source.git")
	return s
}

// A server that exits once an import has claimed its directory, before it
// has cloned into it, leaves the next server to remove the directory: the
// name is free.
func TestImportLeavesNothingAfterAnExitBeforeItsClone(t *testing.T) {
	s := importTest(t, "imported")

	next := s.exitAt(t, "import:claimed")
	next.checkNoChanges(t)
	next.checkFree(t, "imported", 0)
}

// A server that exits once an import has recorded its repository, before
// the import has finished, leaves the next server to remove the repository:
// its row, its directory and its LFS storage. The import did not succeed,
// so nothing of it is left.
func TestImportLeavesNothingAfterAnExitBeforeItFinishes(t *testing.T) {
	s := importTest(t, "imported")

	next := s.exitAt(t, "import:registered")
	next.checkNoChanges(t)
	next.checkFree(t, "imported", 0)
}

// A description set by its new name while a rename is moving the repository
// waits for the move, and is written to the moved repository: it never
// lands in the new name's empty directory, where it would stop the move.
func TestDescriptionSetDuringARenameReachesTheMovedRepository(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "before", proto.RepositoryOptions{Description: "old"})
	writeMarker(t, s.be.RepositoryPath(r), "original")

	setDone := make(chan error, 1)
	dir := renameDir
	renameDir = func(op, np string) error {
		go func() { setDone <- s.be.SetDescription(s.ctx, "after", "set during the move") }()
		select {
		case err := <-setDone:
			// The description was written before the move: hand the
			// result back for the checks below.
			setDone <- err
		case <-time.After(time.Second):
		}
		return dir(op, np)
	}
	t.Cleanup(func() { renameDir = dir })

	if err := s.be.RenameRepository(s.ctx, "before", "after"); err != nil {
		t.Errorf("RenameRepository = %v", err)
	}
	select {
	case err := <-setDone:
		if err != nil {
			t.Errorf("SetDescription(after) during the move = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SetDescription(after) did not end after the rename")
	}

	s.checkWhole(t, "after", r.ID(), "original")
	if got, err := s.be.Description(s.ctx, "after"); err != nil || got != "set during the move" {
		t.Errorf("Description(after) = %q, %v", got, err)
	}
	got, err := os.ReadFile(filepath.Join(s.be.repoPath("after"), "description"))
	if err != nil || string(got) != "set during the move" {
		t.Errorf("description file = %q, %v", got, err)
	}
	if pathExists(t, s.be.repoPath("before")) {
		t.Error("the old name's directory is still there")
	}
}

// A write that holds a repository's name (see HoldRepository) keeps a rename
// and a delete of the repository waiting until it is done, and a hold on a
// repository that has been renamed since it was looked up is refused.
func TestHoldRepositoryKeepsRenamesAndDeletesWaiting(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "repo", proto.RepositoryOptions{})

	release, err := s.be.HoldRepository(s.ctx, r)
	if err != nil {
		t.Fatalf("HoldRepository = %v", err)
	}
	for name, change := range map[string]func(context.Context) error{
		"rename": func(ctx context.Context) error { return s.be.RenameRepository(ctx, "repo", "renamed") },
		"delete": func(ctx context.Context) error { return s.be.DeleteRepository(ctx, "repo") },
	} {
		ctx, cancel := context.WithTimeout(s.ctx, 200*time.Millisecond)
		if err := change(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s while the name is held = %v, want it to wait", name, err)
		}
		cancel()
	}
	release()

	if err := s.be.RenameRepository(s.ctx, "repo", "renamed"); err != nil {
		t.Fatalf("rename once the hold is released = %v", err)
	}
	if _, err := s.be.HoldRepository(s.ctx, r); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("HoldRepository of the repository by its old name = %v, want %v", err, proto.ErrRepoNotFound)
	}
}

// Recovery undoes a rename whose directory cannot be moved because
// something other than the repository is at the new name: the repository
// keeps its old name and its files, and what is at the new name is left.
func TestRecoveryUndoesARenameWhoseNewNameIsTaken(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(r), "original")
	s.recordInterruptedRename(t, r, "before", "after")
	if err := os.MkdirAll(s.be.repoPath("after"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMarker(t, s.be.repoPath("after"), "something else")

	next := s.restart(t)
	next.checkWhole(t, "before", r.ID(), "original")
	next.checkNoChanges(t)
	checkMarker(t, next.be.repoPath("after"), "something else")
	if _, err := next.be.Repository(next.ctx, "after"); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("after: %v, want %v", err, proto.ErrRepoNotFound)
	}
}

// Recovery that can neither finish nor undo a change fails, naming the
// repository, so that the server does not start; the record is kept for
// the next start.
func TestRecoveryStopsWhenItCanNeitherFinishNorUndo(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
	s.recordInterruptedRename(t, r, "before", "after")
	if err := os.RemoveAll(s.be.RepositoryPath(r)); err != nil {
		t.Fatal(err)
	}

	err := s.be.RecoverRepositoryChanges(s.ctx)
	if err == nil || !strings.Contains(err.Error(), `"before"`) {
		t.Errorf("RecoverRepositoryChanges = %v, want an error naming the repository", err)
	}
	changes, err := s.be.store.GetRepositoryChanges(s.ctx, s.be.db)
	if err != nil || len(changes) != 1 {
		t.Errorf("records after the failed recovery = %v, %v; want the rename's", changes, err)
	}
}

// A record a finished rename left behind, because removing it failed,
// changes nothing, also once the repository has been renamed again and its
// old name has been given to another repository.
func TestRecoveryIgnoresTheRecordOfAFinishedRename(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "first", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(r), "original")
	if err := s.be.RenameRepository(s.ctx, "first", "second"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.be.store.AddRepositoryChange(s.ctx, s.be.db, models.RepositoryChange{
		Kind:    changeRename,
		Name:    "first",
		NewName: sql.NullString{String: "second", Valid: true},
		RepoID:  sql.NullInt64{Int64: r.ID(), Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	other := s.createTestRepo(t, "first", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(other), "other")
	if err := s.be.RenameRepository(s.ctx, "second", "third"); err != nil {
		t.Fatal(err)
	}

	next := s.restart(t)
	next.checkNoChanges(t)
	next.checkWhole(t, "third", r.ID(), "original")
	next.checkWhole(t, "first", other.ID(), "other")
}

// recordInterruptedRename renames r's row from oldName to newName and
// records the rename, as a rename that has not moved the directory yet
// leaves them.
func (s *testServer) recordInterruptedRename(t *testing.T, r proto.Repository, oldName, newName string) {
	t.Helper()
	if err := s.be.db.TransactionContext(s.ctx, func(tx *db.Tx) error {
		if err := s.be.store.SetRepoNameByName(s.ctx, tx, oldName, newName); err != nil {
			return err
		}
		_, err := s.be.store.AddRepositoryChange(s.ctx, tx, models.RepositoryChange{
			Kind:    changeRename,
			Name:    oldName,
			NewName: sql.NullString{String: newName, Valid: true},
			RepoID:  sql.NullInt64{Int64: r.ID(), Valid: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
