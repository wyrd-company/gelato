package backend

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/test"
)

// These tests cover what a create, an import, a rename or a delete leaves
// when it fails or is cancelled part way: the repository row, its directory
// and the hold on its name stay consistent, a retry succeeds, and no other
// repository is touched.

// failOwnerLookup is a store whose lookups of the user owner fail, as a
// database error while a webhook is prepared would.
type failOwnerLookup struct {
	store.Store
	owner int64
	reads int
}

func (s *failOwnerLookup) GetUserByID(ctx context.Context, tx db.Handler, id int64) (models.User, error) {
	if id == s.owner {
		s.reads++
		return models.User{}, errors.New("injected failure reading the repository's owner")
	}
	return s.Store.GetUserByID(ctx, tx, id)
}

// pauseAfterWrite is a store that, once a rename has written its row,
// signals reached and waits for resume or for the request to end.
type pauseAfterWrite struct {
	store.Store
	reached chan struct{}
	resume  chan struct{}
}

func (s pauseAfterWrite) pause(ctx context.Context) error {
	close(s.reached)
	select {
	case <-s.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s pauseAfterWrite) SetRepoNameByName(ctx context.Context, tx db.Handler, oldName string, newName string) error {
	if err := s.Store.SetRepoNameByName(ctx, tx, oldName, newName); err != nil {
		return err
	}
	return s.pause(ctx)
}

// cancelAfterDelete is a store that, once a delete has removed its row,
// cancels the request and waits until the database has rolled the removal
// back.
type cancelAfterDelete struct {
	store.Store
	cancel context.CancelFunc
}

func (s cancelAfterDelete) DeleteRepoByName(ctx context.Context, tx db.Handler, name string) error {
	if err := s.Store.DeleteRepoByName(ctx, tx, name); err != nil {
		return err
	}
	return cancelAfterRepositoryWrite{cancel: s.cancel}.cancelAndWait(tx)
}

// failLaterRowReads is a store whose lookups of the row named name, after
// the first, fail with an error other than a missing row.
type failLaterRowReads struct {
	store.Store
	name  string
	reads int
}

func (s *failLaterRowReads) GetRepoByName(ctx context.Context, tx db.Handler, name string) (models.Repo, error) {
	if name == s.name {
		s.reads++
		if s.reads > 1 {
			return models.Repo{}, sql.ErrConnDone
		}
	}
	return s.Store.GetRepoByName(ctx, tx, name)
}

// writeMarker writes a file into a repository's directory, to tell later
// whether it is still the same directory.
func writeMarker(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "marker"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// checkMarker fails the test unless the directory still holds the marker.
func checkMarker(t *testing.T, dir, content string) {
	t.Helper()
	if got, err := os.ReadFile(filepath.Join(dir, "marker")); err != nil || string(got) != content {
		t.Errorf("marker in %s = %q, %v; want %q", dir, got, err, content)
	}
}

// Names that differ only in letter case share a hold: while a create,
// rename or delete holds one, an operation on the other waits, and while an
// import holds one, the other is refused.
func TestNameHoldsIgnoreLetterCase(t *testing.T) {
	s := newTestServer(t)
	upper, lower := s.be.repoPath("MANUAL.GIT"), s.be.repoPath("manual.GIT")
	if holdKey(upper) != holdKey(lower) {
		t.Fatalf("holdKey(%q) = %q and holdKey(%q) = %q, want one key", upper, holdKey(upper), lower, holdKey(lower))
	}
	if holdKey(s.be.repoPath("manual")) == holdKey(lower) {
		t.Fatal("manual and manual.GIT share a hold key")
	}

	release, err := claimNames(s.ctx, claimChange, lower)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(s.ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := claimNames(waitCtx, claimChange, upper); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("claim of MANUAL.GIT while manual.GIT is held = %v, want it to wait until the deadline", err)
	}
	release()

	release, err = claimNames(s.ctx, claimImport, lower)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := claimNames(s.ctx, claimChange, upper); !errors.Is(err, errNameImporting) {
		t.Errorf("claim of MANUAL.GIT while manual.GIT is imported = %v, want %v", err, errNameImporting)
	}
}

// A rename that is cancelled after its row was written leaves the repository
// where it was, also when a create of a name that differs from the old one
// only in letter case comes in meanwhile: the create waits for the rename,
// and then, on a data path that ignores letter case, finds the name taken.
// No two rows ever share a directory.
func TestCanceledRenameKeepsTheRepositoryFromACaseVariantCreate(t *testing.T) {
	s := newTestServer(t)
	user := proto.UserFromContext(s.ctx)
	const original, variant, destination = "manual.GIT", "MANUAL.GIT", "handbook"
	r := s.createTestRepo(t, original, proto.RepositoryOptions{})
	old := s.be.repoPath(original)
	caseInsensitive := pathExists(t, s.be.repoPath(variant))
	writeMarker(t, old, "original")

	base := s.be.store
	paused := pauseAfterWrite{Store: base, reached: make(chan struct{}), resume: make(chan struct{})}
	s.be.store = paused
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	renameDone := make(chan error, 1)
	go func() { renameDone <- s.be.RenameRepository(ctx, original, destination) }()
	select {
	case <-paused.reached:
	case err := <-renameDone:
		t.Fatalf("rename ended before writing its row: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("rename did not write its row")
	}

	createDone := make(chan error, 1)
	var created proto.Repository
	go func() {
		var err error
		created, err = s.be.CreateRepository(s.ctx, variant, user, proto.RepositoryOptions{})
		createDone <- err
	}()
	var createErr error
	createEnded := false
	select {
	case createErr = <-createDone:
		createEnded = true
		t.Errorf("create of %s ended while the rename of %s was in flight: %v", variant, original, createErr)
	case <-time.After(200 * time.Millisecond):
	}

	cancel()
	if err := <-renameDone; err == nil {
		t.Error("cancelled rename = nil, want an error")
	}
	if !createEnded {
		createErr = <-createDone
	}
	s.be.store = base

	if got, err := s.be.Repository(s.ctx, original); err != nil || got.ID() != r.ID() {
		t.Fatalf("%s after the cancelled rename = %v, %v", original, got, err)
	}
	checkMarker(t, old, "original")
	if pathExists(t, s.be.repoPath(destination)) {
		t.Error("a directory is at the rename's destination")
	}
	if caseInsensitive {
		if !errors.Is(createErr, proto.ErrRepoExist) {
			t.Errorf("CreateRepository(%s) on a data path that ignores letter case = %v, want %v", variant, createErr, proto.ErrRepoExist)
		}
		return
	}
	if createErr != nil {
		t.Fatalf("CreateRepository(%s) = %v", variant, createErr)
	}
	a, aerr := os.Stat(s.be.RepositoryPath(r))
	b, berr := os.Stat(s.be.RepositoryPath(created))
	if aerr != nil || berr != nil || os.SameFile(a, b) {
		t.Errorf("%s and %s share a directory, or one is missing: %v, %v", original, variant, aerr, berr)
	}
}

// A rename whose directory cannot be moved once its row is renamed gives the
// row its old name back and gives up the new name's claim: the repository
// stays as it was, and a retry succeeds.
func TestRenameKeepsTheRepositoryWhenItsMoveFails(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	writeMarker(t, s.be.repoPath("repo"), "repo")
	existing := renameDir
	renameDir = func(string, string) error { return errors.New("injected move failure") }
	t.Cleanup(func() { renameDir = existing })

	if err := s.be.RenameRepository(s.ctx, "repo", "renamed"); err == nil {
		t.Error("RenameRepository = nil, want an error")
	}
	if got, err := s.be.Repository(s.ctx, "repo"); err != nil || got.ID() != r.ID() {
		t.Errorf("repo after the failed rename = %v, %v", got, err)
	}
	checkMarker(t, s.be.repoPath("repo"), "repo")
	if pathExists(t, s.be.repoPath("renamed")) {
		t.Error("a directory is at the rename's destination")
	}
	if _, err := s.be.Repository(s.ctx, "renamed"); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("renamed after the failed rename: %v, want %v", err, proto.ErrRepoNotFound)
	}

	renameDir = existing
	if err := s.be.RenameRepository(s.ctx, "repo", "renamed"); err != nil {
		t.Fatalf("RenameRepository again = %v", err)
	}
	checkMarker(t, s.be.repoPath("renamed"), "repo")
}

// A rename whose webhook cannot be prepared still renames the repository and
// reports success: the webhook is best effort.
func TestRenameSucceedsWhenItsWebhookCannotBePrepared(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	failure := &failOwnerLookup{Store: s.be.store, owner: proto.UserFromContext(s.ctx).ID()}
	ctx := store.WithContext(s.ctx, failure)

	if err := s.be.RenameRepository(ctx, "repo", "renamed"); err != nil {
		t.Fatalf("RenameRepository = %v, want the rename to succeed", err)
	}
	if failure.reads == 0 {
		t.Fatal("the webhook did not read the owner, so the test proves nothing")
	}
	if _, err := s.be.Repository(s.ctx, "renamed"); err != nil {
		t.Errorf("renamed: %v", err)
	}
}

// A delete that is cancelled after its row was removed, so that the database
// puts the row back, leaves the repository whole, directory included, and a
// retry deletes it.
func TestCanceledDeleteKeepsTheRepository(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	writeMarker(t, s.be.repoPath("repo"), "repo")
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	base := s.be.store
	s.be.store = cancelAfterDelete{Store: base, cancel: cancel}

	if err := s.be.DeleteRepository(ctx, "repo"); err == nil {
		t.Error("DeleteRepository = nil for a cancelled delete, want an error")
	}
	s.be.store = base
	if got, err := s.be.Repository(s.ctx, "repo"); err != nil || got.ID() != r.ID() {
		t.Fatalf("repo after the cancelled delete = %v, %v", got, err)
	}
	checkMarker(t, s.be.repoPath("repo"), "repo")

	if err := s.be.DeleteRepository(s.ctx, "repo"); err != nil {
		t.Fatalf("DeleteRepository again = %v", err)
	}
	checkNothingRecorded(t, s.be, base, "repo")
}

// A delete whose webhook cannot be prepared still deletes the repository,
// row and directory, and the name can be created again.
func TestDeleteSucceedsWhenItsWebhookCannotBePrepared(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	failure := &failOwnerLookup{Store: s.be.store, owner: proto.UserFromContext(s.ctx).ID()}
	ctx := store.WithContext(s.ctx, failure)

	if err := s.be.DeleteRepository(ctx, "repo"); err != nil {
		t.Fatalf("DeleteRepository = %v, want the delete to succeed", err)
	}
	if failure.reads == 0 {
		t.Fatal("the webhook did not read the owner, so the test proves nothing")
	}
	checkNothingRecorded(t, s.be, s.be.store, "repo")
	if _, err := s.be.CreateRepository(s.ctx, "repo", proto.UserFromContext(s.ctx), proto.RepositoryOptions{}); err != nil {
		t.Errorf("CreateRepository after the delete = %v", err)
	}
}

// A delete whose transaction cannot read the repository's row, for a reason
// other than the row missing, removes nothing: the directory is only removed
// as a leftover when there is no row.
func TestDeleteRemovesNothingWhenTheRowCannotBeRead(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	writeMarker(t, s.be.repoPath("repo"), "repo")
	base := s.be.store
	failure := &failLaterRowReads{Store: base, name: "repo"}
	s.be.store = failure

	if err := s.be.DeleteRepository(s.ctx, "repo"); err == nil {
		t.Error("DeleteRepository = nil, want an error")
	}
	s.be.store = base
	if failure.reads < 2 {
		t.Fatalf("the delete read the row %d times, so the test proves nothing", failure.reads)
	}
	checkMarker(t, s.be.repoPath("repo"), "repo")
	if _, err := s.be.Repository(s.ctx, "repo"); err != nil {
		t.Errorf("repo after the failed delete: %v", err)
	}
}

// A delete whose row is removed but whose directory cannot be removed
// reports the failure. The directory left behind keeps the name taken, and
// deleting the name again removes it, after which the name can be created.
func TestDeleteLeavesTheNameTakenUntilItsDirectoryIsRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a directory whatever its permissions")
	}
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	locked := filepath.Join(s.be.repoPath("repo"), "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMarker(t, locked, "locked")
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	if err := s.be.DeleteRepository(s.ctx, "repo"); err == nil {
		t.Error("DeleteRepository = nil with a directory it cannot remove, want an error")
	}
	user := s.createTestUser(t, "someone")
	if got := s.be.AccessLevelForUser(s.ctx, "repo", user); got != access.NoAccess {
		t.Errorf("access to the name while its directory is left = %s, want %s", got, access.NoAccess)
	}
	if _, err := s.be.CreateRepository(s.ctx, "repo", user, proto.RepositoryOptions{}); !errors.Is(err, proto.ErrRepoExist) {
		t.Errorf("CreateRepository while the directory is left = %v, want %v", err, proto.ErrRepoExist)
	}

	if err := os.Chmod(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.be.DeleteRepository(s.ctx, "repo"); err != nil {
		t.Fatalf("DeleteRepository again = %v", err)
	}
	checkNothingRecorded(t, s.be, s.be.store, "repo")
	if _, err := s.be.CreateRepository(s.ctx, "repo", user, proto.RepositoryOptions{}); err != nil {
		t.Errorf("CreateRepository after the leftover is removed = %v", err)
	}
}

// An import that fails after recording its repository, here because the LFS
// server does not return an object, removes the repository even when the
// delete webhook cannot be prepared: the name is free again and a retry
// imports it.
func TestFailedImportLeavesNothingWhenItsWebhookCannotBePrepared(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("cleanup", 1)
	client, _ := withFakeLFSClient(t, objects)
	client.omit = map[string]bool{objects[0].pointer.Oid: true}
	key := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(objects))
	source := test.ServeGitOverSSH(t, root, key)
	user := importers(t, be, true)["database user"]
	remote := "ssh://git@" + source.Addr + "/source.git"

	failure := &failOwnerLookup{Store: be.store, owner: user.ID()}
	backendCtx := be.ctx
	be.ctx = store.WithContext(backendCtx, failure)
	_, err := be.ImportRepository(be.ctx, "fresh", user, remote, proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"})
	be.ctx = backendCtx
	if !errors.Is(err, proto.ErrImportFailed) || failure.reads == 0 {
		t.Fatalf("ImportRepository = %v, owner reads = %d; want %v and an owner read", err, failure.reads, proto.ErrImportFailed)
	}
	checkNothingRecorded(t, be, be.store, "fresh")

	client.omit = nil
	if _, err := be.ImportRepository(be.ctx, "fresh", user, remote, proto.RepositoryOptions{}); err != nil {
		t.Errorf("ImportRepository again = %v", err)
	}
}

// A rename moves its directory only once its new name is recorded, so a
// cancellation that arrives while the directory moves no longer undoes it:
// the rename completes, with the repository's content under the new name. A
// create of a name that differs from the old one only in letter case waits
// for the rename, and is then a new repository in a directory of its own.
// No two rows ever share a directory.
func TestRenameCompletesItsMoveWhileACaseVariantCreateWaits(t *testing.T) {
	s := newTestServer(t)
	user := proto.UserFromContext(s.ctx)
	const original, variant, destination = "manual.GIT", "MANUAL.GIT", "handbook"
	r := s.createTestRepo(t, original, proto.RepositoryOptions{})
	writeMarker(t, s.be.repoPath(original), "original")

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	moved := make(chan struct{})
	resume := make(chan struct{})
	existing := renameDir
	renameDir = func(op, np string) error {
		if err := existing(op, np); err != nil {
			return err
		}
		close(moved)
		<-resume
		return nil
	}
	t.Cleanup(func() { renameDir = existing })

	renameDone := make(chan error, 1)
	go func() { renameDone <- s.be.RenameRepository(ctx, original, destination) }()
	select {
	case <-moved:
	case err := <-renameDone:
		t.Fatalf("rename ended before its directory moved: %v", err)
	case <-time.After(10 * time.Second):
		close(resume)
		t.Fatal("rename did not move its directory")
	}

	createDone := make(chan error, 1)
	var created proto.Repository
	go func() {
		var err error
		created, err = s.be.CreateRepository(s.ctx, variant, user, proto.RepositoryOptions{})
		createDone <- err
	}()
	var createErr error
	createEnded := false
	select {
	case createErr = <-createDone:
		createEnded = true
		t.Errorf("create of %s ended while the rename of %s was in flight: %v", variant, original, createErr)
	case <-time.After(200 * time.Millisecond):
	}

	cancel()
	close(resume)
	if err := <-renameDone; err != nil {
		t.Fatalf("rename whose directory had moved = %v, want it completed", err)
	}
	if !createEnded {
		createErr = <-createDone
	}
	if createErr != nil {
		t.Fatalf("CreateRepository(%s) after the rename = %v", variant, createErr)
	}

	renamed, err := s.be.Repository(s.ctx, destination)
	if err != nil || renamed.ID() != r.ID() {
		t.Fatalf("%s after the rename = %v, %v", destination, renamed, err)
	}
	checkMarker(t, s.be.RepositoryPath(renamed), "original")
	if _, err := s.be.Repository(s.ctx, original); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("%s after the rename: %v, want %v", original, err, proto.ErrRepoNotFound)
	}
	a, aerr := os.Stat(s.be.RepositoryPath(renamed))
	b, berr := os.Stat(s.be.RepositoryPath(created))
	if aerr != nil || berr != nil || os.SameFile(a, b) {
		t.Errorf("%s and %s share a directory, or one is missing: %v, %v", destination, variant, aerr, berr)
	}
}

// A create whose directory is claimed but cannot be made a Git repository
// removes the directory and records nothing, and a retry succeeds.
func TestCreateLeavesNothingWhenItsRepositoryCannotBeInitialised(t *testing.T) {
	s := newTestServer(t)
	path := os.Getenv("PATH")
	// With no git to run, initialising the repository fails.
	t.Setenv("PATH", t.TempDir())
	if _, err := s.be.CreateRepository(s.ctx, "fresh", proto.UserFromContext(s.ctx), proto.RepositoryOptions{}); err == nil {
		t.Fatal("CreateRepository without git = nil, want an error")
	}
	checkNothingRecorded(t, s.be, s.be.store, "fresh")

	t.Setenv("PATH", path)
	if _, err := s.be.CreateRepository(s.ctx, "fresh", proto.UserFromContext(s.ctx), proto.RepositoryOptions{}); err != nil {
		t.Errorf("CreateRepository again = %v", err)
	}
}

// Deleting a name that has no repository removes a directory left behind
// under exactly that name, but never another repository's: on a data path
// that ignores letter case, the directory of secret also answers to SECRET.
func TestDeleteLeavesACaseVariantsDirectoryAlone(t *testing.T) {
	s := newTestServer(t)
	r := s.createTestRepo(t, "secret", proto.RepositoryOptions{Private: true})
	writeMarker(t, s.be.repoPath("secret"), "secret")

	if err := s.be.DeleteRepository(s.ctx, "SECRET"); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("DeleteRepository(SECRET) = %v, want %v", err, proto.ErrRepoNotFound)
	}
	if got, err := s.be.Repository(s.ctx, "secret"); err != nil || got.ID() != r.ID() {
		t.Fatalf("secret after deleting SECRET = %v, %v", got, err)
	}
	checkMarker(t, s.be.repoPath("secret"), "secret")

	// A leftover under exactly the name goes.
	if err := os.MkdirAll(s.be.repoPath("team/left"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.be.DeleteRepository(s.ctx, "team/left"); err != nil {
		t.Errorf("DeleteRepository(team/left) = %v, want the leftover removed", err)
	}
	if pathExists(t, s.be.repoPath("team/left")) {
		t.Error("the leftover directory is still there")
	}
}

// On a data path that ignores letter case, deleting a name with no
// repository row whose directory is another repository's, because its
// parent's name differs from that repository's parent only in letter case,
// removes nothing.
func TestDeleteLeavesARepositoryUnderACaseVariantParentAlone(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "Team/first", proto.RepositoryOptions{})
	if !pathExists(t, s.be.repoPath("team/FIRST")) {
		t.Skip("needs a data path that ignores letter case")
	}
	r := s.createTestRepo(t, "team/second", proto.RepositoryOptions{})
	writeMarker(t, s.be.RepositoryPath(r), "original")

	if err := s.be.DeleteRepository(s.ctx, "Team/second"); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("DeleteRepository(Team/second) = %v, want %v", err, proto.ErrRepoNotFound)
	}
	checkMarker(t, s.be.RepositoryPath(r), "original")
	if got, err := s.be.Repository(s.ctx, "team/second"); err != nil || got.ID() != r.ID() {
		t.Errorf("team/second after the delete = %v, %v", got, err)
	}
}
