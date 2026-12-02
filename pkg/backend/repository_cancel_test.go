package backend

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
)

// cancelAfterRepositoryWrite is a store that, once a rename or a create has
// written its row, cancels the request and waits until the database has
// rolled the transaction back, as happens when a request ends mid-write.
type cancelAfterRepositoryWrite struct {
	store.Store
	cancel context.CancelFunc
}

func (s cancelAfterRepositoryWrite) SetRepoNameByName(ctx context.Context, tx db.Handler, oldName string, newName string) error {
	if err := s.Store.SetRepoNameByName(ctx, tx, oldName, newName); err != nil {
		return err
	}
	return s.cancelAndWait(tx)
}

func (s cancelAfterRepositoryWrite) CreateRepo(ctx context.Context, tx db.Handler, name string, userID int64, projectName, description string, private, hidden, mirror bool) error {
	if err := s.Store.CreateRepo(ctx, tx, name, userID, projectName, description, private, hidden, mirror); err != nil {
		return err
	}
	return s.cancelAndWait(tx)
}

func (s cancelAfterRepositoryWrite) cancelAndWait(tx db.Handler) error {
	s.cancel()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := tx.ExecContext(context.Background(), "SELECT 1"); errors.Is(err, sql.ErrTxDone) {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return errors.New("the transaction was not rolled back")
}

// A rename whose request is cancelled after the row was updated, so that the
// database rolls the update back, fails and leaves the repository where it
// was, under its old name, with nothing at the new name.
func TestCanceledRenameKeepsTheRepository(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "original", proto.RepositoryOptions{Description: "kept"})
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.be.store = cancelAfterRepositoryWrite{Store: s.be.store, cancel: cancel}

	if err := s.be.RenameRepository(ctx, "original", "renamed"); err == nil {
		t.Error("RenameRepository = nil for a cancelled rename, want an error")
	}
	r, err := s.be.Repository(s.ctx, "original")
	if err != nil {
		t.Fatalf("original after the cancelled rename: %v", err)
	}
	if r.Description() != "kept" {
		t.Errorf("original's description = %q, want %q", r.Description(), "kept")
	}
	if _, err := os.Stat(filepath.Join(s.be.repoPath("original"), "HEAD")); err != nil {
		t.Errorf("original's directory: %v", err)
	}
	if pathExists(t, s.be.repoPath("renamed")) {
		t.Error("a directory is at the new name after the cancelled rename")
	}
	if _, err := s.be.Repository(s.ctx, "renamed"); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("renamed after the cancelled rename: %v, want %v", err, proto.ErrRepoNotFound)
	}
}

// A create whose request is cancelled after the row was written, so that the
// database rolls it back, fails and gives up its directory: the name can be
// created again.
func TestCanceledCreateReleasesItsDirectory(t *testing.T) {
	s := newTestServer(t)
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	base := s.be.store
	s.be.store = cancelAfterRepositoryWrite{Store: base, cancel: cancel}
	user := proto.UserFromContext(s.ctx)

	if _, err := s.be.CreateRepository(ctx, "fresh", user, proto.RepositoryOptions{}); err == nil {
		t.Error("CreateRepository = nil for a cancelled create, want an error")
	}
	if pathExists(t, s.be.repoPath("fresh")) {
		t.Error("a directory is at the name after the cancelled create")
	}

	s.be.store = base
	if _, err := s.be.CreateRepository(s.ctx, "fresh", user, proto.RepositoryOptions{}); err != nil {
		t.Errorf("CreateRepository after the cancelled create = %v", err)
	}
}
