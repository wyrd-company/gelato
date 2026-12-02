package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/test"
)

// failFirstRead is a store whose first lookup of the repository named name
// fails, as a database error just after the repository is recorded would.
type failFirstRead struct {
	store.Store
	name   string
	failed bool
}

func (s *failFirstRead) GetRepoByName(ctx context.Context, tx db.Handler, name string) (models.Repo, error) {
	if name == s.name && !s.failed {
		s.failed = true
		return models.Repo{}, errors.New("injected failure reading the new repository")
	}
	return s.Store.GetRepoByName(ctx, tx, name)
}

// checkNothingRecorded fails the test if a row or a directory is left for
// name.
func checkNothingRecorded(t *testing.T, be *Backend, st store.Store, name string) {
	t.Helper()
	if row, err := st.GetRepoByName(be.ctx, be.db, name); !errors.Is(err, db.ErrRecordNotFound) {
		t.Errorf("row for %s: ID %d, %v; want none", name, row.ID, err)
	}
	if _, err := os.Stat(be.repoPath(name)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("directory for %s: %v, want none", name, err)
	}
}

// An import whose repository cannot be read back once it is recorded fails
// and leaves neither its row nor its directory, so the name is free again.
func TestImportLeavesNothingWhenItsRepositoryCannotBeRead(t *testing.T) {
	be, cfg := newImportBackend(t)
	key := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# source\n")
	source := test.ServeGitOverSSH(t, root, key)
	user := importers(t, be, true)["database user"]
	remote := "ssh://git@" + source.Addr + "/source.git"

	base := be.store
	failure := &failFirstRead{Store: base, name: "ordinary-import"}
	be.store = failure
	_, err := be.ImportRepository(be.ctx, "ordinary-import", user, remote, proto.RepositoryOptions{})
	be.store = base
	if !errors.Is(err, proto.ErrImportFailed) || !failure.failed {
		t.Fatalf("ImportRepository = %v, injected failure used = %t; want %v", err, failure.failed, proto.ErrImportFailed)
	}
	checkNothingRecorded(t, be, base, "ordinary-import")

	if _, err := be.ImportRepository(be.ctx, "ordinary-import", user, remote, proto.RepositoryOptions{}); err != nil {
		t.Errorf("ImportRepository again = %v", err)
	}
}

// A create whose repository cannot be read back once it is recorded fails
// and leaves neither its row nor its directory.
func TestCreateLeavesNothingWhenItsRepositoryCannotBeRead(t *testing.T) {
	s := newTestServer(t)
	base := s.be.store
	failure := &failFirstRead{Store: base, name: "fresh"}
	s.be.store = failure
	_, err := s.be.CreateRepository(s.ctx, "fresh", proto.UserFromContext(s.ctx), proto.RepositoryOptions{})
	s.be.store = base
	if err == nil || !failure.failed {
		t.Fatalf("CreateRepository = %v, injected failure used = %t; want an error", err, failure.failed)
	}
	checkNothingRecorded(t, s.be, base, "fresh")

	if _, err := s.be.CreateRepository(s.ctx, "fresh", proto.UserFromContext(s.ctx), proto.RepositoryOptions{}); err != nil {
		t.Errorf("CreateRepository again = %v", err)
	}
}
