package backend

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/test"
)

// stalledRemote is a remote that accepts the connection and then stalls.
type stalledRemote struct {
	// url is the remote's URL.
	url string
	// open reports how many of its connections a client still holds open.
	open func() int
}

// stalledRemotes starts the two kinds of stalled ssh remote: one that never
// answers the TCP connection, and one that completes the SSH handshake and
// accepts git's command, then sends nothing. The second presents a host key
// and accepts clientKey.
func stalledRemotes(t *testing.T, cfg *config.Config) map[string]stalledRemote {
	t.Helper()

	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	tcp := test.ServeStalling(t)
	sshSrv := test.ServeStallingGitOverSSH(t, clientKey)
	return map[string]stalledRemote{
		"stalled connection":  {url: "ssh://git@" + tcp.Addr + "/x.git", open: tcp.Open},
		"stalled git command": {url: "ssh://git@" + sshSrv.Addr + "/x.git", open: sshSrv.Open},
	}
}

// waitClosed fails the test unless the client's connections to the remote
// are all closed within a few seconds, which shows that the processes that
// held them have gone.
func waitClosed(t *testing.T, r stalledRemote) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for r.open() != 0 {
		if time.Now().After(deadline) {
			t.Errorf("%d connections to %s still open, want none: a process still holds them", r.open(), r.url)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestRunRemoteGitStopsTheWholeCommand checks that when its context ends,
// runRemoteGit stops git and the ssh client git started, and returns an
// error that says the context ended.
func TestRunRemoteGitStopsTheWholeCommand(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.SSH.ClientKeyPath = filepath.Join(cfg.DataPath, "ssh", "client_ed25519")
	env := []string{gitSSHCommandEnv(cfg)}
	if err := os.MkdirAll(filepath.Dir(knownHostsPath(cfg)), 0o700); err != nil {
		t.Fatal(err)
	}

	for kind, remote := range stalledRemotes(t, cfg) {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			done := make(chan error, 1)
			go func() {
				_, err := runRemoteGit(ctx, t.TempDir(), env, "clone", "--bare", "--quiet", "--end-of-options", remote.url, "x.git")
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("error = %v, want one wrapping %v", err, context.DeadlineExceeded)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("git clone from a stalled remote did not return within 30s of its deadline")
			}
			waitClosed(t, remote)
		})
	}
}

// TestImportRepositoryStopsAtTheTimeLimit checks that an import from a
// remote that accepts the connection and then stalls stops at
// remote_fetch.timeout, returns an error saying so, and leaves nothing
// behind: no repository, no directory and no process still connected to the
// remote. Importers of both kinds are checked, server admins and, with the
// remote's host allowed, users who are not.
func TestImportRepositoryStopsAtTheTimeLimit(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	keyPath := filepath.Join(t.TempDir(), "client_ed25519")
	t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
	remotes := stalledRemotes(t, &config.Config{SSH: config.SSHConfig{ClientKeyPath: keyPath}})
	var hosts []string
	for _, r := range remotes {
		hosts = append(hosts, strings.TrimSuffix(strings.TrimPrefix(r.url, "ssh://git@"), "/x.git"))
	}
	t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", strings.Join(hosts, ","))
	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "2s")

	be, cfg := newImportBackend(t)
	if got := cfg.RemoteFetch.Limit(); got != 2*time.Second {
		t.Fatalf("remote_fetch.timeout = %s, want 2s", got)
	}
	for _, admin := range []bool{true, false} {
		for kind, user := range importers(t, be, admin) {
			for remoteKind, remote := range remotes {
				t.Run(fmt.Sprintf("%s admin=%t %s", kind, admin, remoteKind), func(t *testing.T) {
					name := strings.NewReplacer(" ", "-", "=", "-").Replace(fmt.Sprintf("stalled-%s-admin=%t-%s", kind, admin, remoteKind))
					start := time.Now()
					repo, err := importWithin(t, 30*time.Second, be, name, user, remote.url, proto.RepositoryOptions{Mirror: true})
					if repo != nil {
						t.Errorf("import returned repository %q, want none", repo.Name())
					}
					if !errors.Is(err, proto.ErrImportTimedOut) || err.Error() != "import timed out after 2s" {
						t.Fatalf("import error = %v, want %q", err, "import timed out after 2s")
					}
					if elapsed := time.Since(start); elapsed < 2*time.Second {
						t.Errorf("import stopped after %s, before the 2s limit", elapsed)
					}
					if _, err := be.Repository(context.Background(), name); !errors.Is(err, proto.ErrRepoNotFound) {
						t.Errorf("repository after a stopped import: %v, want %v", err, proto.ErrRepoNotFound)
					}
					if _, err := os.Stat(be.repoPath(name)); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("repository directory after a stopped import: %v, want it absent", err)
					}
					waitClosed(t, remote)
				})
			}
		}
	}
}

// stallLFS serves the Git LFS batch API on https, at any path, by accepting
// each request and never answering it until the request is given up or the
// test ends. It returns an LFS client builder whose HTTP client, which has
// no time limit of its own, reaches this server whatever host an endpoint
// names, and a function that counts the requests the server has received.
func stallLFS(t *testing.T) (build func(lfs.Endpoint) lfs.Client, requests func() int) {
	t.Helper()

	received := make(chan struct{}, 100)
	testDone := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		received <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-testDone:
		}
	}))
	t.Cleanup(srv.Close)
	// Cleanups run last first: the handlers return before the server closes.
	t.Cleanup(func() { close(testDone) })

	transport := srv.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com"
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	client := &http.Client{Transport: transport}
	return func(e lfs.Endpoint) lfs.Client { return lfs.NewHTTPClient(e, client) },
		func() int { return len(received) }
}

// TestImportRepositoryLFSFetchStopsAtTheTimeLimit checks that the time limit
// covers an import's LFS fetch too: an import whose clone succeeds but whose
// LFS server accepts the request and then stalls stops at
// remote_fetch.timeout and leaves no repository, directory or LFS storage
// behind, for a database admin and a certificate admin.
func TestImportRepositoryLFSFetchStopsAtTheTimeLimit(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "3s")
	be, cfg := newImportBackend(t)
	if !cfg.LFS.Enabled {
		t.Fatal("LFS is off, want it on")
	}
	build, requests := stallLFS(t)
	withLFSClients(t, build)

	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(lfsObjects("stalled", 3)))
	srv := test.ServeGitOverSSH(t, root, clientKey)
	remote := "ssh://git@" + srv.Addr + "/source.git"

	for kind, user := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			name := "lfs-stalled-" + strings.ReplaceAll(kind, " ", "-")
			before := requests()
			_, err := importWithin(t, 30*time.Second, be, name, user, remote, proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"})
			if !errors.Is(err, proto.ErrImportTimedOut) {
				t.Fatalf("import error = %v, want %v", err, proto.ErrImportTimedOut)
			}
			if requests() == before {
				t.Fatal("the import did not reach the LFS server, so the test proves nothing")
			}
			if _, err := be.Repository(context.Background(), name); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("repository after a stopped import: %v, want %v", err, proto.ErrRepoNotFound)
			}
			if _, err := os.Stat(be.repoPath(name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("repository directory after a stopped import: %v, want it absent", err)
			}
			if entries, err := os.ReadDir(filepath.Join(cfg.DataPath, "lfs")); err == nil && len(entries) != 0 {
				t.Errorf("LFS storage after a stopped import: %d entries, want none", len(entries))
			}
		})
	}
}

// stallLookups makes remote hostnames resolve, for the rest of the test,
// with a lookup that never answers: it returns only when its context ends.
// It returns a function that counts the lookups made.
func stallLookups(t *testing.T) func() int {
	t.Helper()

	var mu sync.Mutex
	n := 0
	testDone := make(chan struct{})
	restore := ssrf.SetLookupHostForTesting(func(ctx context.Context, _ string) ([]net.IPAddr, error) {
		mu.Lock()
		n++
		mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-testDone:
			return nil, errors.New("the test ended")
		}
	})
	t.Cleanup(func() {
		close(testDone)
		restore()
	})
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// TestImportRepositoryTimeLimitCoversRemoteChecks checks that the time limit
// starts before the import checks its remote and LFS endpoint: an import
// whose hostname lookup never answers stops at remote_fetch.timeout with the
// timeout error and leaves nothing behind, for importers of both kinds,
// admins and not.
func TestImportRepositoryTimeLimitCoversRemoteChecks(t *testing.T) {
	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "1s")
	be, _ := newImportBackend(t)
	lookups := stallLookups(t)

	for _, admin := range []bool{true, false} {
		for kind, user := range importers(t, be, admin) {
			for _, tc := range []struct {
				name, remote string
				opts         proto.RepositoryOptions
			}{
				{"remote", "https://stalled.example/x.git", proto.RepositoryOptions{}},
				{"lfs endpoint", "https://1.1.1.1/x.git", proto.RepositoryOptions{LFSEndpoint: "https://stalled.example/x.git"}},
			} {
				t.Run(fmt.Sprintf("%s admin=%t %s", kind, admin, tc.name), func(t *testing.T) {
					name := strings.NewReplacer(" ", "-", "=", "-").Replace(fmt.Sprintf("lookup-%s-admin=%t-%s", kind, admin, tc.name))
					before := lookups()
					_, err := importWithin(t, 30*time.Second, be, name, user, tc.remote, tc.opts)
					if lookups() == before {
						t.Fatal("the import did not look the hostname up, so the test proves nothing")
					}
					if !errors.Is(err, proto.ErrImportTimedOut) || err.Error() != "import timed out after 1s" {
						t.Errorf("import error = %v, want %q", err, "import timed out after 1s")
					}
					if _, err := be.Repository(context.Background(), name); !errors.Is(err, proto.ErrRepoNotFound) {
						t.Errorf("repository after a stopped import: %v, want %v", err, proto.ErrRepoNotFound)
					}
					if _, err := os.Stat(be.repoPath(name)); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("repository directory after a stopped import: %v, want it absent", err)
					}
				})
			}
		}
	}
}

// TestImportStopsWhenTheLFSPointerSearchReachesTheTimeLimit checks that an
// import whose time limit passes while git reads the repository's blobs to
// find LFS pointers, before any pointer is found, stops with the timeout
// error and leaves nothing behind, rather than finishing without its LFS
// objects. Database and certificate admins are checked.
func TestImportStopsWhenTheLFSPointerSearchReachesTheTimeLimit(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "3s")
	be, cfg := newImportBackend(t)
	if !cfg.LFS.Enabled {
		t.Fatal("LFS is off, want it on")
	}
	client, _ := withFakeLFSClient(t, lfsObjects("held", 1))

	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(lfsObjects("held", 1)))
	srv := test.ServeGitOverSSH(t, root, clientKey)

	// git cat-file --batch, which reads the blobs, takes what it is given
	// and then answers nothing.
	dir := t.TempDir()
	test.WriteGitWrapper(t, dir, `if [ "$1" = cat-file ] && [ "$2" = --batch ]; then cat >/dev/null; exec sleep 60; fi`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	for kind, user := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			name := "scan-held-" + strings.ReplaceAll(kind, " ", "-")
			_, err := importWithin(t, 30*time.Second, be, name, user, "ssh://git@"+srv.Addr+"/source.git", proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"})
			if !errors.Is(err, proto.ErrImportTimedOut) {
				t.Errorf("import error = %v, want %v", err, proto.ErrImportTimedOut)
			}
			if _, err := be.Repository(context.Background(), name); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("repository after a stopped import: %v, want %v", err, proto.ErrRepoNotFound)
			}
			if _, err := os.Stat(be.repoPath(name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("repository directory after a stopped import: %v, want it absent", err)
			}
		})
	}
	if n := len(client.requested); n != 0 {
		t.Errorf("the LFS server was asked for %d objects, want none: no pointer was found", n)
	}
}
