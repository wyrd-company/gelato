package backend

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
)

// Once an import has recorded its clone, the repository is there for whoever
// may read it, also while its LFS objects are still being fetched, as the
// README says: an ordinary signed-in account reads a public import, and its
// name cannot be created again.
func TestImportedRepositoryIsReadableWhileItsLFSObjectsAreFetched(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("visible", 1)
	client, _ := withFakeLFSClient(t, objects)
	started := make(chan struct{})
	release := make(chan struct{})
	client.body = func(p lfs.Pointer) io.ReadCloser {
		close(started)
		<-release
		_, content := client.answer(p)
		return io.NopCloser(strings.NewReader(content))
	}

	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(objects))
	srv := test.ServeGitOverSSH(t, root, clientKey)
	importer := importers(t, be, true)["database user"]
	reader, err := be.CreateUser(be.ctx, "reader", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := be.ImportRepository(be.ctx, "pending", importer, "ssh://git@"+srv.Addr+"/source.git",
			proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		close(release)
		t.Fatalf("import finished before its LFS fetch started: %v", err)
	case <-time.After(30 * time.Second):
		close(release)
		t.Fatal("the LFS fetch did not start")
	}

	r, level := be.Readable(be.ctx, "pending", reader)
	_, createErr := be.CreateRepository(be.ctx, "pending", reader, proto.RepositoryOptions{})
	close(release)
	if r == nil || level != access.ReadOnlyAccess {
		t.Errorf("reader during the LFS fetch: %v, %s; want the repository, read-only", r, level)
	}
	if !errors.Is(createErr, proto.ErrRepoExist) {
		t.Errorf("CreateRepository during the LFS fetch = %v, want %v", createErr, proto.ErrRepoExist)
	}
	if err := <-done; err != nil {
		t.Fatalf("import after its LFS fetch resumed: %v", err)
	}
}

// A failed import removes the repository it recorded by its ID: the row
// with that ID and its directory, wherever its name has gone, and never a
// repository that has come to hold the import's name. Here the import's row
// is moved to another name while its LFS objects are fetched, past the
// import's hold on its name, and another repository is stored under the
// name; the fetch then fails.
func TestFailedImportRemovesItsRepositoryByID(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("discarded", 1)
	client, _ := withFakeLFSClient(t, objects)
	started := make(chan struct{})
	release := make(chan struct{})
	client.body = func(lfs.Pointer) io.ReadCloser {
		close(started)
		<-release
		return io.NopCloser(strings.NewReader("not the object the pointer names"))
	}

	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(objects))
	srv := test.ServeGitOverSSH(t, root, clientKey)
	importer := importers(t, be, true)["database user"]
	ctx := proto.WithUserContext(be.ctx, importer)

	done := make(chan error, 1)
	go func() {
		_, err := be.ImportRepository(ctx, "pending", importer, "ssh://git@"+srv.Addr+"/source.git",
			proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		close(release)
		t.Fatalf("import finished before its LFS fetch started: %v", err)
	case <-time.After(30 * time.Second):
		close(release)
		t.Fatal("the LFS fetch did not start")
	}

	imported := test.StoredRepository(t, be.ctx, be.db, "pending")
	test.StoreRepositoryUnder(t, be.ctx, be.db, cfg.DataPath, "pending", "moved", "moved.git")
	if _, err := be.db.ExecContext(be.ctx, be.db.Rebind(
		"INSERT INTO repos (name, project_name, description, private, mirror, hidden, updated_at) VALUES (?, '', 'other', ?, ?, ?, CURRENT_TIMESTAMP);"),
		"pending", false, false, false); err != nil {
		close(release)
		t.Fatal(err)
	}
	otherHead := test.CommitToBareRepository(t, be.repoPath("pending"), "README.md", "# other\n")
	close(release)

	if err := <-done; err == nil {
		t.Fatal("import with a mismatched LFS object succeeded, want it to fail")
	}
	var n int
	if err := be.db.GetContext(be.ctx, &n, be.db.Rebind("SELECT COUNT(*) FROM repos WHERE id = ?;"), imported.ID); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the import's row (ID %d) is still there", imported.ID)
	}
	if pathExists(t, be.repoPath("moved")) {
		t.Error("the import's directory, now at moved, is still there")
	}
	other := test.StoredRepository(t, be.ctx, be.db, "pending")
	if other.ID == imported.ID || other.Description != "other" {
		t.Errorf("the repository now named pending: %+v, want the other one", other)
	}
	if got := strings.TrimSpace(test.RunGit(t, be.repoPath("pending"), "rev-parse", "refs/heads/main")); got != otherHead {
		t.Errorf("the other repository's main = %q, want %s", got, otherHead)
	}
}
