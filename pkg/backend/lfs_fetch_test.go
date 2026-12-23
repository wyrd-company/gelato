package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/lfsobject"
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

// serveLFS serves objects over the Git LFS batch API and basic transfer, on
// https, at any path ending in /info/lfs, and returns an LFS client builder
// whose HTTP client reaches this server whatever host an endpoint names. It
// also returns how many objects the server has sent and how many batch
// requests it has answered.
func serveLFS(t *testing.T, objects []lfsObject, editBatch func(*lfs.BatchResponse)) (build func(lfs.Endpoint) lfs.Client, sent, batches func() int) {
	t.Helper()

	byOid := make(map[string]lfsObject, len(objects))
	for _, o := range objects {
		byOid[o.pointer.Oid] = o
	}
	var mu sync.Mutex
	objectsSent, batchesAnswered := 0, 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/info/lfs/objects/batch"):
			var req lfs.BatchRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			batchesAnswered++
			mu.Unlock()
			resp := lfs.BatchResponse{Transfer: lfs.TransferBasic, HashAlgo: lfs.HashAlgorithmSHA256}
			for _, p := range req.Objects {
				obj := &lfs.ObjectResponse{Pointer: p}
				if _, ok := byOid[p.Oid]; ok {
					obj.Actions = map[string]*lfs.Link{lfs.ActionDownload: {Href: "https://" + r.Host + "/objects/" + p.Oid}}
				} else {
					obj.Error = &lfs.ObjectError{Code: http.StatusNotFound, Message: "not found"}
				}
				resp.Objects = append(resp.Objects, obj)
			}
			if editBatch != nil {
				editBatch(&resp)
			}
			w.Header().Set("Content-Type", lfs.MediaType)
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/objects/"):
			o, ok := byOid[strings.TrimPrefix(r.URL.Path, "/objects/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			objectsSent++
			mu.Unlock()
			_, _ = io.WriteString(w, o.content)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	transport := srv.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com"
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	client := &http.Client{Transport: transport}
	count := func(n *int) func() int {
		return func() int {
			mu.Lock()
			defer mu.Unlock()
			return *n
		}
	}
	return func(e lfs.Endpoint) lfs.Client { return lfs.NewHTTPClient(e, client) },
		count(&objectsSent), count(&batchesAnswered)
}

// withLFSClients makes the backend build its LFS clients with build for the
// rest of the test, and returns the endpoints clients were built for.
func withLFSClients(t *testing.T, build func(lfs.Endpoint) lfs.Client) *[]string {
	t.Helper()
	var endpoints []string
	orig := newLFSClient
	newLFSClient = func(e lfs.Endpoint) lfs.Client {
		endpoints = append(endpoints, e.String())
		return build(e)
	}
	t.Cleanup(func() { newLFSClient = orig })
	return &endpoints
}

// TestImportRepositoryLFSOption checks that an import, by a database admin
// or a certificate admin, fetches LFS objects only when it asks for them,
// and then fetches every one over HTTPS from the endpoint it names,
// including a last batch of fewer than a full batch. An import that asks for
// them from an ssh endpoint is refused before cloning.
func TestImportRepositoryLFSOption(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, kind := range []string{"database user", "certificate"} {
		for _, n := range []int{3, lfsBatch + 1} {
			t.Run(kind+" "+strconv.Itoa(n), func(t *testing.T) {
				testImportRepositoryLFSOption(t, kind, n)
			})
		}
	}
}

// testImportRepositoryLFSOption runs TestImportRepositoryLFSOption for an
// admin of the given kind (see importers) and n objects.
func testImportRepositoryLFSOption(t *testing.T, kind string, n int) {
	be, cfg := newImportBackend(t)
	if !cfg.LFS.Enabled {
		t.Fatal("LFS is off, want it on")
	}
	objects := lfsObjects("import", n)
	build, sent, _ := serveLFS(t, objects, nil)
	endpoints := withLFSClients(t, build)

	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(objects))
	srv := test.ServeGitOverSSH(t, root, clientKey)
	remote := "ssh://git@" + srv.Addr + "/source.git"

	admin := importers(t, be, true)[kind]

	// Without the option, nothing is fetched and no endpoint is
	// recorded.
	plain, err := importWithin(t, 30*time.Second, be, "plain", admin, remote, proto.RepositoryOptions{})
	if err != nil {
		t.Fatalf("import without LFS: %v", err)
	}
	if len(*endpoints) != 0 || sent() != 0 {
		t.Errorf("import without LFS built clients for %v and fetched %d objects, want none", *endpoints, sent())
	}
	if files := storedLFSFiles(t, cfg, plain); len(files) != 0 {
		t.Errorf("import without LFS stored %d objects, want none", len(files))
	}

	// With an https endpoint, every object is fetched from it.
	endpoint := "https://1.1.1.1/source.git"
	withEndpoint, err := importWithin(t, 30*time.Second, be, "with-endpoint", admin, remote, proto.RepositoryOptions{LFSEndpoint: endpoint})
	if err != nil {
		t.Fatalf("import with an LFS endpoint: %v", err)
	}
	if want := "https://1.1.1.1/source.git/info/lfs"; len(*endpoints) != 1 || (*endpoints)[0] != want {
		t.Errorf("clients built for %v, want [%s]", *endpoints, want)
	}
	if got := sent(); got != n {
		t.Errorf("fetched %d objects, want %d", got, n)
	}
	if got := len(storedLFSFiles(t, cfg, withEndpoint)); got != n {
		t.Errorf("stored %d objects, want %d", got, n)
	}

	// An ssh remote, or an ssh endpoint, gives no endpoint the
	// server can fetch from: the import is refused before cloning.
	before := srv.Connections()
	for _, opts := range []proto.RepositoryOptions{
		{LFS: true},
		{LFSEndpoint: remote},
	} {
		_, err := importWithin(t, 30*time.Second, be, "ssh-lfs", admin, remote, opts)
		if !errors.Is(err, proto.ErrUnsupportedLFSEndpoint) {
			t.Errorf("import with %+v: error = %v, want %v", opts, err, proto.ErrUnsupportedLFSEndpoint)
		}
	}
	if srv.Connections() != before {
		t.Error("refused imports connected to the remote")
	}
}

// TestImportLFSEndpoint checks which LFS endpoint an import asks for.
func TestImportLFSEndpoint(t *testing.T) {
	admin := ssrf.GitRemotePolicy{AllowAnySSHHost: true}
	for _, tt := range []struct {
		name, remote string
		opts         proto.RepositoryOptions
		want         string
		wantErr      error
	}{
		{"no option", "https://1.1.1.1/x.git", proto.RepositoryOptions{}, "", nil},
		{"https remote", "https://1.1.1.1/x.git", proto.RepositoryOptions{LFS: true}, "https://1.1.1.1/x.git/info/lfs", nil},
		{"http remote", "http://1.1.1.1/x", proto.RepositoryOptions{LFS: true}, "http://1.1.1.1/x.git/info/lfs", nil},
		{"git remote gives https", "git://1.1.1.1/x.git", proto.RepositoryOptions{LFS: true}, "https://1.1.1.1/x.git/info/lfs", nil},
		{"ssh remote", "ssh://git@1.1.1.1/x.git", proto.RepositoryOptions{LFS: true}, "", proto.ErrUnsupportedLFSEndpoint},
		{"scp remote", "git@1.1.1.1:x.git", proto.RepositoryOptions{LFS: true}, "", proto.ErrUnsupportedLFSEndpoint},
		{"https endpoint", "git@1.1.1.1:x.git", proto.RepositoryOptions{LFSEndpoint: "https://1.0.0.1/x.git"}, "https://1.0.0.1/x.git/info/lfs", nil},
		{"endpoint wins over lfs with an ssh remote", "git@1.1.1.1:x.git", proto.RepositoryOptions{LFS: true, LFSEndpoint: "https://1.0.0.1/x.git"}, "https://1.0.0.1/x.git/info/lfs", nil},
		{"ssh endpoint", "https://1.1.1.1/x.git", proto.RepositoryOptions{LFSEndpoint: "ssh://git@1.0.0.1/x.git"}, "", proto.ErrUnsupportedLFSEndpoint},
		{"git endpoint given explicitly", "https://1.1.1.1/x.git", proto.RepositoryOptions{LFSEndpoint: "git://1.0.0.1/x.git"}, "", proto.ErrUnsupportedLFSEndpoint},
		{"http endpoint", "git://1.1.1.1/x.git", proto.RepositoryOptions{LFSEndpoint: "http://1.0.0.1/x"}, "http://1.0.0.1/x.git/info/lfs", nil},
		{"internal endpoint", "https://1.1.1.1/x.git", proto.RepositoryOptions{LFSEndpoint: "https://127.0.0.1/x.git"}, "", proto.ErrInvalidRemote},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, ep, err := importLFSEndpoint(context.Background(), tt.remote, tt.opts, admin)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("importLFSEndpoint() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("importLFSEndpoint() = %v", err)
			}
			got := ""
			if ep != nil {
				got = ep.String()
			}
			if got != tt.want {
				t.Errorf("endpoint = %q, want %q", got, tt.want)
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
			build, sent, batches := serveLFS(t, objects, nil)
			withLFSClients(t, build)

			owner, err := be.CreateUser(context.Background(), "mirror-owner", proto.UserOptions{Admin: true})
			if err != nil {
				t.Fatal(err)
			}
			repo, err := be.CreateRepository(context.Background(), "mirror", owner, proto.RepositoryOptions{Mirror: true})
			if err != nil {
				t.Fatal(err)
			}
			test.CommitFilesToBareRepository(t, be.repoPath("mirror"), lfsPointerFiles(objects))
			test.RunGit(t, be.repoPath("mirror"), "config", "lfs.url", "https://1.1.1.1/x.git")

			cfg.LFS.Enabled = false
			if err := be.FetchMirrorLFSObjects(context.Background(), repo, admin); err != nil {
				t.Fatalf("fetch with LFS off: %v", err)
			}
			if batches() != 0 {
				t.Errorf("fetch with LFS off made %d batch requests, want none", batches())
			}

			cfg.LFS.Enabled = true
			if err := be.FetchMirrorLFSObjects(be.ctx, repo, admin); err != nil {
				t.Fatalf("first fetch: %v", err)
			}
			if got := sent(); got != n {
				t.Errorf("first fetch got %d objects, want %d", got, n)
			}
			if got := len(storedLFSFiles(t, cfg, repo)); got != n {
				t.Errorf("stored %d objects, want %d", got, n)
			}

			before := batches()
			if err := be.FetchMirrorLFSObjects(be.ctx, repo, admin); err != nil {
				t.Errorf("second fetch: %v, want nil", err)
			}
			if got := batches() - before; got != 0 {
				t.Errorf("second fetch made %d batch requests, want none", got)
			}
		})
	}
}

func TestFetchMirrorLFSObjectsContinuesAfterObjectErrors(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("mirror-mixed", lfsBatch+5)
	refused, transfer, missingAction, corrupt := objects[0], objects[1], objects[2], objects[3]
	served := append([]lfsObject(nil), objects[1:]...)
	served[2].content = strings.Repeat("x", len(corrupt.content))
	build, sent, batches := serveLFS(t, served, func(resp *lfs.BatchResponse) {
		failures := 0
		for i, obj := range resp.Objects {
			switch obj.Oid {
			case transfer.pointer.Oid:
				obj.Actions[lfs.ActionDownload].Href += "-missing"
			case missingAction.pointer.Oid:
				delete(obj.Actions, lfs.ActionDownload)
			case refused.pointer.Oid, corrupt.pointer.Oid:
			default:
				continue
			}
			// Put failures first so this batch must continue past them.
			resp.Objects[i], resp.Objects[failures] = resp.Objects[failures], obj
			failures++
		}
	})
	withLFSClients(t, build)

	owner, err := be.CreateUser(be.ctx, "mirror-owner", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := be.CreateRepository(be.ctx, "mirror", owner, proto.RepositoryOptions{Mirror: true})
	if err != nil {
		t.Fatal(err)
	}
	test.CommitFilesToBareRepository(t, be.repoPath("mirror"), lfsPointerFiles(objects))
	test.RunGit(t, be.repoPath("mirror"), "config", "lfs.url", "https://1.1.1.1/x.git")

	failures := map[string]string{
		refused.pointer.Oid:       "not found",
		transfer.pointer.Oid:      "request failed with status 404 Not Found",
		missingAction.pointer.Oid: "missing action 'download'",
		corrupt.pointer.Oid:       "LFS object content does not match",
	}
	policy := ssrf.GitRemotePolicy{AllowAnySSHHost: true}
	for attempt := 1; attempt <= 2; attempt++ {
		err := be.FetchMirrorLFSObjects(be.ctx, repo, policy)
		for oid, message := range failures {
			if want := fmt.Sprintf("LFS object %q: %s", oid, message); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("sync %d: error = %v, want %q", attempt, err, want)
			}
		}
		// Only the corrupt object sends data again on the second sync.
		if got, want := sent(), len(objects)-len(failures)+attempt; got != want {
			t.Errorf("sync %d: server sent %d objects in total, want %d", attempt, got, want)
		}
		if got, want := batches(), attempt+1; got != want {
			t.Errorf("sync %d: server answered %d batches in total, want %d", attempt, got, want)
		}

		for _, obj := range objects {
			p := obj.pointer
			record, recordErr := be.store.GetLFSObjectByOid(be.ctx, be.db, repo.ID(), p.Oid)
			name := filepath.Join(lfsobject.Root(cfg.DataPath, repo.ID()), lfsobject.ObjectName(p.Oid))
			content, readErr := os.ReadFile(name)
			if _, failed := failures[p.Oid]; failed {
				if !errors.Is(recordErr, db.ErrRecordNotFound) || !errors.Is(readErr, os.ErrNotExist) {
					t.Errorf("sync %d: failed object %s: record error %v, file error %v, want both absent", attempt, p.Oid, recordErr, readErr)
				}
				continue
			}
			if recordErr != nil || record.Size != p.Size {
				t.Errorf("sync %d: object %s: record = %+v, error = %v, want size %d", attempt, p.Oid, record, recordErr, p.Size)
			}
			if readErr != nil || string(content) != obj.content {
				t.Errorf("sync %d: object %s: content = %q, error = %v, want %q", attempt, p.Oid, content, readErr, obj.content)
			}
		}
	}
}

// lfsLeftovers lists what is under the LFS storage of every repository:
// files, and directories other than the per-repository roots.
func lfsLeftovers(t *testing.T, dataPath string) []string {
	t.Helper()
	root := filepath.Join(dataPath, "lfs")
	var left []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == root {
			return nil //nolint:nilerr
		}
		rel, _ := filepath.Rel(root, p)
		left = append(left, filepath.ToSlash(rel))
		return nil
	})
	return left
}

// countRows counts the rows of table.
func countRows(t *testing.T, be *Backend, table string) int {
	t.Helper()
	var n int
	if err := be.db.GetContext(context.Background(), &n, "SELECT COUNT(*) FROM "+table); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestImportRepositoryLFSFailureLeavesNothing checks that an import, by a
// database admin or a certificate admin, whose LFS fetch fails after some
// objects were stored, or that the LFS server answers without every object,
// fails and leaves no repository, no LFS records and nothing in LFS
// storage, and that the name can be imported again.
func TestImportRepositoryLFSFailureLeavesNothing(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, tc := range []struct {
		name    string
		breakIt func(c *fakeLFSClient, objects []lfsObject)
	}{
		{"fails after one object", func(c *fakeLFSClient, _ []lfsObject) { c.failAfter = 1 }},
		{"leaves an object out", func(c *fakeLFSClient, objects []lfsObject) {
			c.omit = map[string]bool{objects[2].pointer.Oid: true}
		}},
	} {
		for _, kind := range []string{"database user", "certificate"} {
			t.Run(kind+" "+tc.name, func(t *testing.T) {
				testImportLFSFailureLeavesNothing(t, kind, tc.breakIt)
			})
		}
	}
}

// testImportLFSFailureLeavesNothing runs
// TestImportRepositoryLFSFailureLeavesNothing for an admin of the given kind
// (see importers), with the LFS client broken by breakIt.
func testImportLFSFailureLeavesNothing(t *testing.T, kind string, breakIt func(c *fakeLFSClient, objects []lfsObject)) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("late", 3)
	client, _ := withFakeLFSClient(t, objects)
	breakIt(client, objects)

	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), lfsPointerFiles(objects))
	srv := test.ServeGitOverSSH(t, root, clientKey)
	remote := "ssh://git@" + srv.Addr + "/source.git"
	opts := proto.RepositoryOptions{LFSEndpoint: "https://1.1.1.1/source.git"}

	admin := importers(t, be, true)[kind]

	_, err := importWithin(t, 30*time.Second, be, "late", admin, remote, opts)
	if err == nil || err.Error() != "import failed" {
		t.Fatalf("import error = %v, want %q", err, "import failed")
	}
	if _, err := be.Repository(context.Background(), "late"); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("repository after the failed import: %v, want %v", err, proto.ErrRepoNotFound)
	}
	if n := countRows(t, be, "repos"); n != 0 {
		t.Errorf("%d repository rows after the failed import, want 0", n)
	}
	if n := countRows(t, be, "lfs_objects"); n != 0 {
		t.Errorf("%d LFS object rows after the failed import, want 0", n)
	}
	if left := lfsLeftovers(t, cfg.DataPath); len(left) != 0 {
		t.Errorf("LFS storage after the failed import holds %q, want nothing", left)
	}
	if _, err := os.Stat(be.repoPath("late")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("repository directory after the failed import: %v, want it absent", err)
	}

	// The name can be imported again.
	client.failAfter, client.omit = 0, nil
	repo, err := importWithin(t, 30*time.Second, be, "late", admin, remote, opts)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if got := len(storedLFSFiles(t, cfg, repo)); got != len(objects) {
		t.Errorf("second import stored %d objects, want %d", got, len(objects))
	}
}

// TestFetchMirrorLFSObjectsRequiresEveryObject checks that a mirror's LFS
// fetch fails when the LFS server leaves out an object or returns one
// twice.
func TestFetchMirrorLFSObjectsRequiresEveryObject(t *testing.T) {
	admin := ssrf.GitRemotePolicy{AllowAnySSHHost: true}
	for _, tc := range []struct {
		name    string
		breakIt func(c *fakeLFSClient, objects []lfsObject)
	}{
		{"leaves an object out", func(c *fakeLFSClient, objects []lfsObject) {
			c.omit = map[string]bool{objects[0].pointer.Oid: true}
		}},
		{"returns an object twice", func(c *fakeLFSClient, objects []lfsObject) {
			c.repeat = map[string]bool{objects[0].pointer.Oid: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, _ := newImportBackend(t)
			objects := lfsObjects("mirror-every", 3)
			client, _ := withFakeLFSClient(t, objects)
			tc.breakIt(client, objects)

			owner, err := be.CreateUser(context.Background(), "mirror-owner", proto.UserOptions{Admin: true})
			if err != nil {
				t.Fatal(err)
			}
			repo, err := be.CreateRepository(context.Background(), "mirror", owner, proto.RepositoryOptions{Mirror: true})
			if err != nil {
				t.Fatal(err)
			}
			test.CommitFilesToBareRepository(t, be.repoPath("mirror"), lfsPointerFiles(objects))
			test.RunGit(t, be.repoPath("mirror"), "config", "lfs.url", "https://1.1.1.1/x.git")

			if err := be.FetchMirrorLFSObjects(be.ctx, repo, admin); err == nil {
				t.Error("mirror LFS fetch succeeded, want an error")
			}
		})
	}
}

// TestFetchMirrorLFSObjectsChecksEndpointFirst checks that a mirror's stored
// LFS endpoint is checked before any LFS client is made for it: an https
// endpoint on a public address fetches the objects, while an endpoint on an
// internal address, or one that git configuration would rewrite, is refused
// with no client made.
func TestFetchMirrorLFSObjectsChecksEndpointFirst(t *testing.T) {
	admin := ssrf.GitRemotePolicy{AllowAnySSHHost: true}
	be, cfg := newImportBackend(t)
	objects := lfsObjects("checked", 3)
	build, sent, _ := serveLFS(t, objects, nil)
	endpoints := withLFSClients(t, build)

	owner, err := be.CreateUser(context.Background(), "mirror-owner", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	mirror := func(name, endpoint string, config ...[2]string) proto.Repository {
		t.Helper()
		repo, err := be.CreateRepository(context.Background(), name, owner, proto.RepositoryOptions{Mirror: true})
		if err != nil {
			t.Fatal(err)
		}
		test.CommitFilesToBareRepository(t, be.repoPath(name), lfsPointerFiles(objects))
		test.RunGit(t, be.repoPath(name), "config", "lfs.url", endpoint)
		for _, kv := range config {
			test.RunGit(t, be.repoPath(name), "config", kv[0], kv[1])
		}
		return repo
	}

	// The control: an https endpoint on a public address.
	control := mirror("control", "https://1.1.1.1/x.git")
	if err := be.FetchMirrorLFSObjects(be.ctx, control, admin); err != nil {
		t.Fatalf("fetch from an https endpoint: %v", err)
	}
	if len(*endpoints) != 1 || sent() != len(objects) {
		t.Fatalf("control: built %d clients and fetched %d objects, want 1 and %d", len(*endpoints), sent(), len(objects))
	}
	if got := len(storedLFSFiles(t, cfg, control)); got != len(objects) {
		t.Fatalf("control stored %d objects, want %d", got, len(objects))
	}

	for _, tc := range []struct {
		name, endpoint string
		config         [][2]string
	}{
		{"internal", "http://127.0.0.1:1/x.git", nil},
		{"rewritten", "https://1.0.0.1/x.git", [][2]string{{"url.https://8.8.8.8/.insteadOf", "https://1.0.0.1/"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := mirror(tc.name, tc.endpoint, tc.config...)
			built, fetched := len(*endpoints), sent()
			if err := be.FetchMirrorLFSObjects(be.ctx, repo, admin); err == nil {
				t.Error("fetch succeeded, want the endpoint refused")
			}
			if len(*endpoints) != built || sent() != fetched {
				t.Errorf("refused endpoint: %d more clients built and %d more objects fetched, want none",
					len(*endpoints)-built, sent()-fetched)
			}
		})
	}
}
