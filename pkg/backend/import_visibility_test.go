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
