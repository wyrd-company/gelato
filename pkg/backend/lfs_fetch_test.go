package backend

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/test"
)

// withFakeLFSClient makes every LFS client the backend builds for the rest
// of the test the returned fake, which serves objects. It also returns the
// endpoints clients were built for.
func withFakeLFSClient(t *testing.T, objects []lfsObject) (*fakeLFSClient, *[]string) {
	t.Helper()

	client := &fakeLFSClient{answer: answerWith(objects)}
	var endpoints []string
	orig := newLFSClient
	newLFSClient = func(e lfs.Endpoint) lfs.Client {
		endpoints = append(endpoints, e.String())
		return client
	}
	t.Cleanup(func() { newLFSClient = orig })
	return client, &endpoints
}

func lfsPointerFiles(objects []lfsObject) map[string]string {
	files := make(map[string]string, len(objects))
	for i, o := range objects {
		files[fmt.Sprintf("object-%02d.bin", i)] = o.pointer.String()
	}
	return files
}

// TestImportRepositoryLFSOption checks that an import fetches LFS objects
// only when it asks for them, and then fetches every one, including a last
// batch of fewer than a full batch.
func TestImportRepositoryLFSOption(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, n := range []int{3, lfsBatch + 1} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			be, cfg := newImportBackend(t)
			if !cfg.LFS.Enabled {
				t.Fatal("LFS is off, want it on")
			}
			objects := lfsObjects("import", n)
			client, endpoints := withFakeLFSClient(t, objects)

			clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
			root := t.TempDir()
			test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(objects))
			srv := test.ServeGitOverSSH(t, root, clientKey)
			remote := "ssh://git@" + srv.Addr + "/source.git"

			admin, err := be.CreateUser(context.Background(), "lfs-admin", proto.UserOptions{Admin: true})
			if err != nil {
				t.Fatal(err)
			}

			// Without the option, nothing is fetched and no endpoint is
			// recorded.
			plain, err := importWithin(t, 30*time.Second, be, "plain", admin, remote, proto.RepositoryOptions{})
			if err != nil {
				t.Fatalf("import without LFS: %v", err)
			}
			if len(*endpoints) != 0 || len(client.requested) != 0 {
				t.Errorf("import without LFS built clients for %v and requested %d objects, want none", *endpoints, len(client.requested))
			}
			if files := storedLFSFiles(t, cfg, plain); len(files) != 0 {
				t.Errorf("import without LFS stored %d objects, want none", len(files))
			}

			// With an endpoint, every object is fetched from it.
			endpoint := "https://1.1.1.1/x.git/info/lfs"
			withEndpoint, err := importWithin(t, 30*time.Second, be, "with-endpoint", admin, remote, proto.RepositoryOptions{LFSEndpoint: endpoint})
			if err != nil {
				t.Fatalf("import with an LFS endpoint: %v", err)
			}
			wantEndpoint, err := lfs.NewEndpoint(endpoint)
			if err != nil {
				t.Fatal(err)
			}
			if len(*endpoints) != 1 || (*endpoints)[0] != wantEndpoint.String() {
				t.Errorf("clients built for %v, want [%s]", *endpoints, wantEndpoint)
			}
			if got := len(client.requested); got != n {
				t.Errorf("requested %d objects, want %d", got, n)
			}
			if got := len(storedLFSFiles(t, cfg, withEndpoint)); got != n {
				t.Errorf("stored %d objects, want %d", got, n)
			}

			// --lfs takes the endpoint from the remote.
			fromRemote, err := importWithin(t, 30*time.Second, be, "from-remote", admin, remote, proto.RepositoryOptions{LFS: true})
			if err != nil {
				t.Fatalf("import with --lfs: %v", err)
			}
			want, err := lfs.NewEndpoint(remote)
			if err != nil {
				t.Fatal(err)
			}
			if len(*endpoints) != 2 || (*endpoints)[1] != want.String() {
				t.Errorf("clients built for %v, want the remote's endpoint %s last", *endpoints, want)
			}
			if got := strings.TrimSpace(test.RunGit(t, be.repoPath(fromRemote.Name()), "config", "lfs.url")); got != remote {
				t.Errorf("lfs.url = %q, want %q", got, remote)
			}
			if got := len(storedLFSFiles(t, cfg, fromRemote)); got != n {
				t.Errorf("stored %d objects, want %d", got, n)
			}
		})
	}
}

// TestFetchMirrorLFSObjects checks that a mirror sync fetches every missing
// LFS object from the mirror's recorded endpoint, asks for nothing once all
// are stored, and fetches nothing with LFS off.
func TestFetchMirrorLFSObjects(t *testing.T) {
	admin := ssrf.GitRemotePolicy{AllowAnySSHHost: true}

	for _, n := range []int{3, lfsBatch + 1} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			be, cfg := newImportBackend(t)
			objects := lfsObjects("mirror", n)
			client, _ := withFakeLFSClient(t, objects)

			owner, err := be.CreateUser(context.Background(), "mirror-owner", proto.UserOptions{Admin: true})
			if err != nil {
				t.Fatal(err)
			}
			repo, err := be.CreateRepository(context.Background(), "mirror", owner, proto.RepositoryOptions{Mirror: true})
			if err != nil {
				t.Fatal(err)
			}
			test.CommitFilesToBareRepository(t, be.repoPath("mirror"), lfsPointerFiles(objects))
			test.RunGit(t, be.repoPath("mirror"), "config", "lfs.url", "https://1.1.1.1/x.git/info/lfs")

			cfg.LFS.Enabled = false
			if err := be.FetchMirrorLFSObjects(context.Background(), repo, admin); err != nil {
				t.Fatalf("fetch with LFS off: %v", err)
			}
			if len(client.requested) != 0 {
				t.Errorf("fetch with LFS off requested %d objects, want none", len(client.requested))
			}

			cfg.LFS.Enabled = true
			if err := be.FetchMirrorLFSObjects(be.ctx, repo, admin); err != nil {
				t.Fatalf("first fetch: %v", err)
			}
			if got := len(client.requested); got != n {
				t.Errorf("first fetch requested %d objects, want %d", got, n)
			}
			if got := len(storedLFSFiles(t, cfg, repo)); got != n {
				t.Errorf("stored %d objects, want %d", got, n)
			}

			client.requested = nil
			if err := be.FetchMirrorLFSObjects(be.ctx, repo, admin); err != nil {
				t.Errorf("second fetch: %v, want nil", err)
			}
			if len(client.requested) != 0 {
				t.Errorf("second fetch requested %d objects, want none", len(client.requested))
			}
		})
	}
}
