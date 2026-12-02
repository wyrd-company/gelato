package backend

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/hooks"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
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

// restartLogging is restart with the new backend's log also written to the
// returned buffer.
func (s *testServer) restartLogging(t *testing.T) (*testServer, *lockedBuffer) {
	t.Helper()
	dbx, err := db.Open(s.ctx, s.cfg.DB.Driver, s.cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	logged := &lockedBuffer{}
	next := startLoggingTestServer(t, s.cfg, dbx, io.MultiWriter(logged, t.Output()))
	if err := next.be.RecoverRepositoryChanges(next.ctx); err != nil {
		t.Fatalf("recovering unfinished changes: %v", err)
	}
	return next, logged
}

// lockedBuffer is a buffer that is safe to write from several goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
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
// records the repository, leaves its directory to the next server, which
// leaves it as it is: the name stays taken until a server admin deletes it.
func TestCreateLeavesItsDirectoryAfterAnExit(t *testing.T) {
	s := exitTest(t, func(s *testServer) error {
		_, err := s.be.CreateRepository(s.ctx, "half", proto.UserFromContext(s.ctx), proto.RepositoryOptions{})
		return err
	})

	next := s.exitAt(t, "create:claimed")
	next.checkNoChanges(t)
	next.checkTaken(t, "half")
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
// has cloned into it, leaves its directory to the next server, which leaves
// it as it is: the name stays taken until a server admin deletes it.
func TestImportLeavesItsDirectoryAfterAnExitBeforeItsClone(t *testing.T) {
	s := importTest(t, "imported")

	next := s.exitAt(t, "import:claimed")
	next.checkNoChanges(t)
	next.checkTaken(t, "imported")
}

// A server that exits once an import has recorded its repository, before
// the import has finished, leaves the next server to remove the
// repository's row and LFS storage. Its directory stays as it is, and the
// name stays taken until a server admin deletes it.
func TestImportLeavesItsDirectoryAfterAnExitBeforeItFinishes(t *testing.T) {
	s := importTest(t, "imported")

	next := s.exitAt(t, "import:registered")
	next.checkNoChanges(t)
	if repos, err := next.be.store.GetAllRepos(next.ctx, next.be.db); err != nil || len(repos) != 0 {
		t.Errorf("rows after recovery = %v, %v; want none", repos, err)
	}
	next.checkTaken(t, "imported")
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

// ambiguousStates are states of a repository's row and directories that no
// step of an interrupted change leaves. Each sets one up on s, with the
// change's record, and returns the paths whose content must stay as it is
// and the words the recovery error must contain.
var ambiguousStates = []struct {
	name  string
	setUp func(t *testing.T, s *testServer) (kept []string, says []string)
}{
	{"rename with a Git repository at both paths", func(t *testing.T, s *testServer) ([]string, []string) {
		r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
		writeMarker(t, s.be.repoPath("before"), "original")
		s.recordInterruptedRename(t, r, "before", "after")
		plantRepository(t, s.be.repoPath("after"))
		return []string{s.be.repoPath("before"), s.be.repoPath("after")}, []string{`"before"`, s.be.repoPath("before"), s.be.repoPath("after")}
	}},
	{"rename with something else at the new path", func(t *testing.T, s *testServer) ([]string, []string) {
		r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
		writeMarker(t, s.be.repoPath("before"), "original")
		s.recordInterruptedRename(t, r, "before", "after")
		if err := os.MkdirAll(s.be.repoPath("after"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeMarker(t, s.be.repoPath("after"), "something else")
		return []string{s.be.repoPath("before"), s.be.repoPath("after")}, []string{`"before"`, s.be.repoPath("after")}
	}},
	{"rename with the directory at neither path", func(t *testing.T, s *testServer) ([]string, []string) {
		r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
		s.recordInterruptedRename(t, r, "before", "after")
		if err := os.RemoveAll(s.be.repoPath("before")); err != nil {
			t.Fatal(err)
		}
		return nil, []string{`"before"`, s.be.repoPath("before"), s.be.repoPath("after")}
	}},
	{"rename whose row is not under the new name", func(t *testing.T, s *testServer) ([]string, []string) {
		r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
		writeMarker(t, s.be.repoPath("before"), "original")
		s.addChange(t, models.RepositoryChange{
			Kind: changeRename, Name: "before",
			NewName: sql.NullString{String: "after", Valid: true}, RepoID: sql.NullInt64{Int64: r.ID(), Valid: true},
		})
		return []string{s.be.repoPath("before")}, []string{`"before"`, `"after"`}
	}},
	{"delete whose repository still has its row", func(t *testing.T, s *testServer) ([]string, []string) {
		r := s.createTestRepo(t, "kept", proto.RepositoryOptions{})
		writeMarker(t, s.be.repoPath("kept"), "kept")
		s.addChange(t, models.RepositoryChange{Kind: changeDelete, Name: "kept", RepoID: sql.NullInt64{Int64: r.ID(), Valid: true}})
		return []string{s.be.repoPath("kept")}, []string{`"kept"`, "still has a row"}
	}},
	{"delete of a name a repository is stored under", func(t *testing.T, s *testServer) ([]string, []string) {
		s.createTestRepo(t, "kept", proto.RepositoryOptions{})
		writeMarker(t, s.be.repoPath("kept"), "kept")
		s.addChange(t, models.RepositoryChange{Kind: changeDelete, Name: "kept"})
		return []string{s.be.repoPath("kept")}, []string{`"kept"`, "stored under"}
	}},
	{"delete whose directory is another repository's", func(t *testing.T, s *testServer) ([]string, []string) {
		s.createTestRepo(t, "Team/kept", proto.RepositoryOptions{})
		if !pathExists(t, s.be.repoPath("team/kept")) {
			t.Skip("needs a data path that ignores letter case")
		}
		writeMarker(t, s.be.repoPath("Team/kept"), "kept")
		s.addChange(t, models.RepositoryChange{Kind: changeDelete, Name: "team/kept"})
		return []string{s.be.repoPath("Team/kept")}, []string{`"team/kept"`, `directory of repository "Team/kept"`}
	}},
	{"import whose repository is stored under another name", func(t *testing.T, s *testServer) ([]string, []string) {
		r := s.createTestRepo(t, "moved", proto.RepositoryOptions{})
		writeMarker(t, s.be.repoPath("moved"), "kept")
		s.addChange(t, models.RepositoryChange{Kind: changeImport, Name: "imported", RepoID: sql.NullInt64{Int64: r.ID(), Valid: true}})
		return []string{s.be.repoPath("moved")}, []string{`"imported"`, `"moved"`}
	}},
	{"import whose recorded repository has no row", func(t *testing.T, s *testServer) ([]string, []string) {
		plantRepository(t, s.be.repoPath("imported"))
		s.addChange(t, models.RepositoryChange{Kind: changeImport, Name: "imported", RepoID: sql.NullInt64{Int64: 9999, Valid: true}})
		return []string{s.be.repoPath("imported")}, []string{`"imported"`, "9999"}
	}},
}

// In a state no step of an interrupted change leaves, recovery stops with an
// error that names the repository and what it found, keeps the change's
// record, and changes nothing, so the server does not start until an admin
// has looked.
func TestRecoveryStopsOnAnAmbiguousState(t *testing.T) {
	for _, tt := range ambiguousStates {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			kept, says := tt.setUp(t, s)
			before, err := s.be.store.GetRepositoryChanges(s.ctx, s.be.db)
			if err != nil {
				t.Fatal(err)
			}
			trees := make(map[string][]string)
			for _, dir := range kept {
				trees[dir] = treeOf(t, dir)
			}
			rows, err := s.be.store.GetAllRepos(s.ctx, s.be.db)
			if err != nil {
				t.Fatal(err)
			}

			err = s.be.RecoverRepositoryChanges(s.ctx)
			if err == nil {
				t.Fatal("RecoverRepositoryChanges = nil, want it to stop")
			}
			for _, want := range says {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("RecoverRepositoryChanges = %q, want it to say %q", err, want)
				}
			}
			after, err := s.be.store.GetRepositoryChanges(s.ctx, s.be.db)
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Errorf("records after the refusal = %+v, %v; want them kept: %+v", after, err, before)
			}
			for dir, tree := range trees {
				if got := treeOf(t, dir); !reflect.DeepEqual(got, tree) {
					t.Errorf("%s after the refusal = %v, want %v", dir, got, tree)
				}
			}
			if got, err := s.be.store.GetAllRepos(s.ctx, s.be.db); err != nil || len(got) != len(rows) {
				t.Errorf("rows after the refusal = %v, %v; want %v", got, err, rows)
			} else {
				for i := range rows {
					if got[i].ID != rows[i].ID || got[i].Name != rows[i].Name {
						t.Errorf("row %d after the refusal = %d %q, want %d %q", i, got[i].ID, got[i].Name, rows[i].ID, rows[i].Name)
					}
				}
			}
		})
	}
}

// Once an admin removes what should not be at the new path, the next start
// finishes the rename it refused: the reviewer's case, a Git repository
// planted at the new path while the repository is still at the old one.
func TestRecoveryFinishesARenameOnceTheNewPathIsCleared(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
	writeMarker(t, s.be.repoPath("before"), "original")
	s.recordInterruptedRename(t, r, "before", "after")
	plantRepository(t, s.be.repoPath("after"))
	writeMarker(t, s.be.repoPath("after"), "foreign")

	if err := s.be.RecoverRepositoryChanges(s.ctx); err == nil {
		t.Fatal("RecoverRepositoryChanges with a Git repository at both paths = nil, want it to stop")
	}
	checkMarker(t, s.be.repoPath("before"), "original")
	checkMarker(t, s.be.repoPath("after"), "foreign")

	if err := os.RemoveAll(s.be.repoPath("after")); err != nil {
		t.Fatal(err)
	}
	next := s.restart(t)
	next.checkWhole(t, "after", r.ID(), "original")
	next.checkNoChanges(t)
	next.checkFree(t, "before", 0)
}

// The record of a rename that finished, left because removing it failed, is
// dropped at the next start when the directory is at the new path and
// nothing is at the old one.
func TestRecoveryDropsTheRecordOfAFinishedRename(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "first", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(r), "original")
	if err := s.be.RenameRepository(s.ctx, "first", "second"); err != nil {
		t.Fatal(err)
	}
	s.addChange(t, models.RepositoryChange{
		Kind: changeRename, Name: "first",
		NewName: sql.NullString{String: "second", Valid: true}, RepoID: sql.NullInt64{Int64: r.ID(), Valid: true},
	})

	next := s.restart(t)
	next.checkNoChanges(t)
	next.checkWhole(t, "second", r.ID(), "original")
}

// The record a finished rename left, because removing it failed, goes with
// the next change to the repository or to either of its names, so the next
// start does not stop on a repository that has changed since.
func TestALaterChangeRemovesTheRecordAFinishedRenameLeft(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "first", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(r), "original")
	if err := s.be.RenameRepository(s.ctx, "first", "second"); err != nil {
		t.Fatal(err)
	}
	s.addChange(t, models.RepositoryChange{
		Kind: changeRename, Name: "first",
		NewName: sql.NullString{String: "second", Valid: true}, RepoID: sql.NullInt64{Int64: r.ID(), Valid: true},
	})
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

// A rename whose move failed, and whose row could then not be given its old
// name back, keeps its record: the row is under the new name and the files
// are still at the old path. A create of the new name, and a delete of
// either name, is refused while it is so and leaves the record, so the
// next start finishes the move.
func TestAnUnfinishedRenameKeepsItsRecordFromLaterChanges(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "before", proto.RepositoryOptions{})
	writeMarker(t, s.be.repoPath("before"), "original")
	base := s.be.store
	s.be.store = failRestore{Store: base, from: "after", to: "before"}
	existing := renameDir
	renameDir = func(string, string) error { return errors.New("injected move failure") }
	if err := s.be.RenameRepository(s.ctx, "before", "after"); err == nil {
		t.Fatal("RenameRepository with a failed move = nil, want an error")
	}
	renameDir = existing
	s.be.store = base

	user := proto.UserFromContext(s.ctx)
	if _, err := s.be.CreateRepository(s.ctx, "after", user, proto.RepositoryOptions{}); !errors.Is(err, proto.ErrRepoChangeUnfinished) {
		t.Errorf("CreateRepository(after) = %v, want %v", err, proto.ErrRepoChangeUnfinished)
	}
	for _, name := range []string{"after", "before"} {
		if err := s.be.DeleteRepository(s.ctx, name); !errors.Is(err, proto.ErrRepoChangeUnfinished) {
			t.Errorf("DeleteRepository(%s) = %v, want %v", name, err, proto.ErrRepoChangeUnfinished)
		}
	}
	changes, err := s.be.store.GetRepositoryChanges(s.ctx, s.be.db)
	if err != nil || len(changes) != 1 || changes[0].Kind != changeRename {
		t.Fatalf("records = %+v, %v; want the rename's", changes, err)
	}
	if m, err := s.be.store.GetRepoByID(s.ctx, s.be.db, r.ID()); err != nil || m.Name != "after" {
		t.Errorf("row = %q, %v; want it under the new name", m.Name, err)
	}
	checkMarker(t, s.be.repoPath("before"), "original")

	next := s.restart(t)
	next.checkNoChanges(t)
	next.checkWhole(t, "after", r.ID(), "original")
	next.checkFree(t, "before", 0)
}

// checkTaken checks that the name has no repository and that something at
// its path keeps it taken: a create of it finds it taken, and a user who is
// not a server admin gets no access to it. A delete, which only a server
// admin can ask for (see the SSH repo delete command), then frees it.
func (s *testServer) checkTaken(t *testing.T, name string) {
	t.Helper()
	if _, err := s.be.Repository(s.ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("%s: %v, want %v", name, err, proto.ErrRepoNotFound)
	}
	if !pathExists(t, s.be.repoPath(name)) {
		t.Fatalf("nothing is at %s's path", name)
	}
	user, err := s.be.CreateUser(s.ctx, "someone-"+strings.ReplaceAll(name, "/", "-"), proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.be.CreateRepository(s.ctx, name, user, proto.RepositoryOptions{}); !errors.Is(err, proto.ErrRepoExist) {
		t.Errorf("CreateRepository(%s) = %v, want %v", name, err, proto.ErrRepoExist)
	}
	if got := s.be.AccessLevelForUser(s.ctx, name, user); got != access.NoAccess {
		t.Errorf("access to %s for a user who is not a server admin = %s, want %s", name, got, access.NoAccess)
	}
	if err := s.be.DeleteRepository(s.ctx, name); err != nil {
		t.Fatalf("DeleteRepository(%s) = %v", name, err)
	}
	s.checkFree(t, name, 0)
}

// pathEntry is what a path holds: its mode, and a file's content or a
// symbolic link's target.
type pathEntry struct {
	Mode    fs.FileMode
	Content string
	Target  string
}

// snapshot returns what is at root and under it, by path relative to root,
// without following symbolic links.
func snapshot(t *testing.T, root string) map[string]pathEntry {
	t.Helper()
	entries := make(map[string]pathEntry)
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return entries
	}
	if err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		e := pathEntry{Mode: fi.Mode()}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			if e.Target, err = os.Readlink(p); err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.Content = string(data)
		}
		entries[filepath.ToSlash(rel)] = e
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return entries
}

// leftStates are what a create or an import that did not finish can leave
// at its path, or anything else that can be there. Each puts its state at
// dir and returns another path whose content must stay as it is, or "".
var leftStates = []struct {
	name    string
	imports bool // only an import's record is tested with this state
	setUp   func(t *testing.T, s *testServer, name, dir string) string
}{
	{"nothing", false, func(*testing.T, *testServer, string, string) string { return "" }},
	{"an empty directory", false, func(t *testing.T, _ *testServer, _, dir string) string {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return ""
	}},
	{"a new repository", false, func(t *testing.T, s *testServer, name, dir string) string {
		newRegisteredRepository(t, s, name, dir)
		return ""
	}},
	{"a new repository and a photo", false, func(t *testing.T, s *testServer, name, dir string) string {
		newRegisteredRepository(t, s, name, dir)
		writeFile(t, filepath.Join(dir, "photo.jpg"), "photo")
		return ""
	}},
	{"a file at the path", false, func(t *testing.T, _ *testServer, _, dir string) string {
		writeFile(t, dir, "photo")
		return ""
	}},
	{"a symbolic link in place of a file git init writes", false, func(t *testing.T, s *testServer, name, dir string) string {
		newRegisteredRepository(t, s, name, dir)
		outside := filepath.Join(t.TempDir(), "outside.txt")
		writeFile(t, outside, "outside")
		if err := os.Remove(filepath.Join(dir, "description")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "description")); err != nil {
			t.Fatal(err)
		}
		return outside
	}},
	{"a part-way mirror clone", true, func(t *testing.T, _ *testServer, _, dir string) string {
		plantClone(t, dir)
		return ""
	}},
	{"a photo under objects", true, func(t *testing.T, _ *testServer, _, dir string) string {
		writeFile(t, filepath.Join(dir, "objects", "photo.jpg"), "photo")
		return ""
	}},
	{"a config lock with any content", true, func(t *testing.T, _ *testServer, _, dir string) string {
		writeFile(t, filepath.Join(dir, "config.lock"), "\x00photo")
		return ""
	}},
	{"a temporary object with any content", true, func(t *testing.T, _ *testServer, _, dir string) string {
		writeFile(t, filepath.Join(dir, "objects", "ab", "tmp_obj_Ab12Cd"), "photo")
		return ""
	}},
}

// newRegisteredRepository makes dir what a create leaves once it has
// initialised the repository and written what registering it writes.
func newRegisteredRepository(t *testing.T, s *testServer, name, dir string) {
	t.Helper()
	initRepository(t, dir)
	writeFile(t, filepath.Join(dir, "description"), "half")
	writeFile(t, filepath.Join(dir, "git-daemon-export-ok"), "")
	if err := hooks.GenerateHooks(s.ctx, s.cfg, name); err != nil {
		t.Fatal(err)
	}
}

// Recovery of a create, or of an import that recorded no repository, drops
// the record and leaves whatever is at the path exactly as it is: the
// server starts, the log names the path, and the name stays taken until a
// server admin deletes it.
func TestRecoveryLeavesWhatACreateOrAnImportLeft(t *testing.T) {
	for _, kind := range []string{changeCreate, changeImport} {
		for _, state := range leftStates {
			if state.imports && kind != changeImport {
				continue
			}
			t.Run(kind+" with "+state.name, func(t *testing.T) {
				s := newTestServer(t)
				dir := s.be.repoPath("left")
				outside := state.setUp(t, s, "left", dir)
				s.addChange(t, models.RepositoryChange{Kind: kind, Name: "left"})
				before := snapshot(t, dir)
				var outsideBefore map[string]pathEntry
				if outside != "" {
					outsideBefore = snapshot(t, outside)
				}

				next, logged := s.restartLogging(t)
				next.checkNoChanges(t)
				if got := snapshot(t, dir); !reflect.DeepEqual(got, before) {
					t.Errorf("%s after recovery = %v, want it untouched: %v", dir, got, before)
				}
				if outside != "" {
					if got := snapshot(t, outside); !reflect.DeepEqual(got, outsideBefore) {
						t.Errorf("%s after recovery = %v, want it untouched", outside, got)
					}
				}
				if !strings.Contains(logged.String(), dir) {
					t.Errorf("the log does not name %s:\n%s", dir, logged)
				}
				if len(before) == 0 {
					next.checkFree(t, "left", 0)
					return
				}
				next.checkTaken(t, "left")
			})
		}
	}
}

// Recovery of an import that recorded its repository removes the row, while
// it is under the import's name, and the repository's LFS storage, and
// leaves the directory as it is: the name stays taken until a server admin
// deletes it.
func TestRecoveryRemovesAnImportsRowAndLeavesItsDirectory(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "imported", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(r), "imported")
	writeFile(t, filepath.Join(s.be.RepositoryPath(r), "objects", "photo.jpg"), "photo")
	s.writeLFSObject(t, r)
	s.addChange(t, models.RepositoryChange{Kind: changeImport, Name: "imported", RepoID: sql.NullInt64{Int64: r.ID(), Valid: true}})
	dir := s.be.repoPath("imported")
	before := snapshot(t, dir)

	next, logged := s.restartLogging(t)
	next.checkNoChanges(t)
	if _, err := next.be.store.GetRepoByID(next.ctx, next.be.db, r.ID()); !errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
		t.Errorf("the import's row after recovery: %v, want it gone", err)
	}
	if pathExists(t, filepath.Join(s.cfg.DataPath, "lfs", strconv.FormatInt(r.ID(), 10))) {
		t.Error("the import's LFS storage is still there")
	}
	if got := snapshot(t, dir); !reflect.DeepEqual(got, before) {
		t.Errorf("%s after recovery = %v, want it untouched", dir, got)
	}
	if !strings.Contains(logged.String(), dir) {
		t.Errorf("the log does not name %s:\n%s", dir, logged)
	}
	next.checkTaken(t, "imported")
}

// A delete of a name with no row removes whatever is at its path, and in
// the same transaction the record of an earlier delete, create or import
// of the name that recorded no repository. A rename's record, or that of an
// import that recorded its repository, is not over: the delete is refused,
// and the record and the directory are kept.
func TestDeleteOfANameWithNoRowTakesOverItsRecords(t *testing.T) {
	for _, tt := range []struct {
		name    string
		record  func(t *testing.T, s *testServer) models.RepositoryChange
		removes bool
	}{
		{"an earlier delete", func(*testing.T, *testServer) models.RepositoryChange {
			return models.RepositoryChange{Kind: changeDelete, Name: "left", RepoID: sql.NullInt64{Int64: 77, Valid: true}}
		}, true},
		{"a create", func(*testing.T, *testServer) models.RepositoryChange {
			return models.RepositoryChange{Kind: changeCreate, Name: "left"}
		}, true},
		{"an import that recorded no repository", func(*testing.T, *testServer) models.RepositoryChange {
			return models.RepositoryChange{Kind: changeImport, Name: "left"}
		}, true},
		{"a rename", func(t *testing.T, s *testServer) models.RepositoryChange {
			r := s.createTestRepo(t, "moved", proto.RepositoryOptions{})
			return models.RepositoryChange{Kind: changeRename, Name: "left", NewName: sql.NullString{String: "moved", Valid: true}, RepoID: sql.NullInt64{Int64: r.ID(), Valid: true}}
		}, false},
		{"an import that recorded its repository", func(t *testing.T, s *testServer) models.RepositoryChange {
			r := s.createTestRepo(t, "elsewhere", proto.RepositoryOptions{})
			return models.RepositoryChange{Kind: changeImport, Name: "left", RepoID: sql.NullInt64{Int64: r.ID(), Valid: true}}
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			dir := s.be.repoPath("left")
			newRegisteredRepository(t, s, "left", dir)
			writeFile(t, filepath.Join(dir, "photo.jpg"), "photo")
			if err := os.Symlink(t.TempDir(), filepath.Join(dir, "link")); err != nil {
				t.Fatal(err)
			}
			record := tt.record(t, s)
			s.addChange(t, record)
			if record.Kind == changeDelete {
				s.writeLFSObject(t, &repo{repo: models.Repo{ID: 77, Name: "left"}})
			}
			before := snapshot(t, dir)

			err := s.be.DeleteRepository(s.ctx, "left")
			changes, cerr := s.be.store.GetRepositoryChanges(s.ctx, s.be.db)
			if cerr != nil {
				t.Fatal(cerr)
			}
			if tt.removes {
				if err != nil {
					t.Fatalf("DeleteRepository = %v", err)
				}
				if pathExists(t, dir) || len(changes) != 0 {
					t.Errorf("after the delete: directory there %t, records %+v; want neither", pathExists(t, dir), changes)
				}
				if pathExists(t, filepath.Join(s.cfg.DataPath, "lfs", "77")) {
					t.Error("the earlier delete's LFS storage is still there")
				}
				s.checkFree(t, "left", 0)
				return
			}
			if !errors.Is(err, proto.ErrRepoChangeUnfinished) {
				t.Errorf("DeleteRepository = %v, want %v", err, proto.ErrRepoChangeUnfinished)
			}
			if len(changes) != 1 || changes[0].Kind != record.Kind {
				t.Errorf("records after the refusal = %+v, want the %s's", changes, record.Kind)
			}
			if got := snapshot(t, dir); !reflect.DeepEqual(got, before) {
				t.Errorf("%s after the refusal = %v, want it untouched", dir, got)
			}
		})
	}
}

// failRestore is a store that fails to rename the row from from to to, as
// the restore after a failed move does.
type failRestore struct {
	store.Store
	from, to string
}

func (s failRestore) SetRepoNameByName(ctx context.Context, tx db.Handler, oldName string, newName string) error {
	if oldName == s.from && newName == s.to {
		return errors.New("injected failure giving the row its old name back")
	}
	return s.Store.SetRepoNameByName(ctx, tx, oldName, newName)
}

// initRepository makes a new, empty bare repository at dir, as a create
// does.
func initRepository(t *testing.T, dir string) {
	t.Helper()
	if _, err := git.Init(dir, true); err != nil {
		t.Fatal(err)
	}
}

// plantClone makes dir a bare mirror clone of a small repository, as an
// import's clone writes it, part way through another fetch: a loose object,
// a ref and its lock, a temporary pack and a config lock beside the clone.
func plantClone(t *testing.T, dir string) {
	t.Helper()
	source := filepath.Join(t.TempDir(), "source.git")
	head := strings.TrimSpace(test.CommitToBareRepository(t, source, "README.md", "# source\n"))
	test.RunGit(t, filepath.Dir(source), "clone", "--mirror", "--no-local", "--quiet", source, dir)
	blob := strings.TrimSpace(runGitWithInput(t, dir, "loose object\n", "hash-object", "-w", "--stdin"))
	writeFile(t, filepath.Join(dir, "refs", "heads", "feature"), head+"\n")
	writeFile(t, filepath.Join(dir, "refs", "heads", "other.lock"), blob+"\n")
	writeFile(t, filepath.Join(dir, "objects", "pack", "tmp_pack_Ab12Cd"), "PACK\x00\x00\x00\x02")
	writeFile(t, filepath.Join(dir, "config.lock"), "[core]\n")
}

// runGitWithInput runs git in dir with input on its standard input and
// returns its standard output.
func runGitWithInput(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

// addChange records change as an interrupted change would have.
func (s *testServer) addChange(t *testing.T, change models.RepositoryChange) {
	t.Helper()
	if _, err := s.be.store.AddRepositoryChange(s.ctx, s.be.db, change); err != nil {
		t.Fatal(err)
	}
}

// plantRepository makes dir look like a Git repository: a directory with a
// HEAD file.
func plantRepository(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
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
