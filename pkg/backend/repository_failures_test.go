package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
)

// These tests cover what a create, an import, a rename or a delete leaves
// when it fails or is cancelled part way: the repository row, its directory
// and the hold on its name stay consistent, a retry succeeds, and no other
// repository is touched.

// pauseAfterWrite is a store that, once a rename or a delete has written its
// row, signals reached and waits for resume or for the request to end.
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
