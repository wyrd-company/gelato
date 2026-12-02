package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/lfs"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test"
	"github.com/wyrd-company/gelato/pkg/test/testdb"
	"golang.org/x/crypto/ssh"
)

// mirrorHarness is a backend on a database of its own, of the kind the
// environment selects, with the context the mirror job runs in.
type mirrorHarness struct {
	ctx context.Context
	cfg *config.Config
	be  *backend.Backend
}

func newMirrorHarness(t *testing.T) *mirrorHarness {
	t.Helper()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	ctx := log.WithContext(config.WithContext(context.Background(), cfg), log.New(io.Discard))
	dbx := testdb.Open(ctx, t, cfg)
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	st := database.New(ctx, dbx)
	ctx = db.WithContext(ctx, dbx)
	ctx = store.WithContext(ctx, st)
	be := backend.New(ctx, cfg, dbx, st)
	ctx = backend.WithContext(ctx, be)
	return &mirrorHarness{ctx: ctx, cfg: cfg, be: be}
}

// mirror creates a mirror repository owned by owner whose remotes are the
// given name and URL pairs, and returns its path.
func (h *mirrorHarness) mirror(t *testing.T, name string, owner proto.User, remotes ...[2]string) string {
	t.Helper()

	repo, err := h.be.CreateRepository(h.ctx, name, owner, proto.RepositoryOptions{Mirror: true})
	if err != nil {
		t.Fatal(err)
	}
	r, err := repo.Open()
	if err != nil {
		t.Fatal(err)
	}
	for _, remote := range remotes {
		test.RunGit(t, r.Path, "remote", "add", "--mirror=fetch", remote[0], remote[1])
	}
	return r.Path
}

// sync runs one mirror job pass and waits for it to finish.
func (h *mirrorHarness) sync() {
	mirrorPull{}.Func(h.ctx)()
}

func certificateUser(principals ...string) proto.User {
	return certauth.NewIdentity(&ssh.Certificate{CertType: ssh.UserCert, KeyId: principals[0], ValidPrincipals: principals})
}

// TestMirrorSyncRefusesInternalRemotes checks that a mirror sync does not
// reach a stored remote on a loopback address, from any of the mirror's
// remotes or its LFS endpoint, and does not use an ssh remote for a mirror
// whose owner is not a server admin. Nothing connects to such a remote.
func TestMirrorSyncRefusesInternalRemotes(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	addr, connections := test.CountConnections(t)

	clientKey := test.WriteClientKey(t, h.cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	// The source points to an LFS object, so a sync of the LFS mirror below
	// has an object to fetch from its endpoint.
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), map[string]string{
		"README.md": "# Source\n",
		"object.bin": "version https://git-lfs.github.com/spec/v1\n" +
			"oid sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824\n" +
			"size 5\n",
	})
	srv := test.ServeGitOverSSH(t, root, clientKey)
	source := "ssh://git@" + srv.Addr + "/source.git"

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	user, err := h.be.CreateUser(h.ctx, "mirror-user", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ownerless := certificateUser("user:certwriter", "access-level:read-write")

	h.mirror(t, "http-origin-user", user, [2]string{"origin", "http://" + addr + "/x.git"})
	h.mirror(t, "http-origin-admin", admin, [2]string{"origin", "http://" + addr + "/x.git"})
	h.mirror(t, "http-origin-ownerless", ownerless, [2]string{"origin", "http://" + addr + "/x.git"})
	h.mirror(t, "git-origin-admin", admin, [2]string{"origin", "git://" + addr + "/x.git"})
	h.mirror(t, "git-origin-encoded-admin", admin, [2]string{"origin", "git://" + addr + "%2F@1.1.1.1/x.git"})
	h.mirror(t, "ssh-origin-user", user, [2]string{"origin", "ssh://git@" + addr + "/x.git"})
	// The sync fetches from every remote, so an internal second remote
	// stops the sync of an allowed origin too.
	h.mirror(t, "second-remote-admin", admin,
		[2]string{"origin", source},
		[2]string{"upstream", "http://" + addr + "/x.git"},
	)
	// A rule in the mirror's own configuration that rewrites its remote is
	// refused, though the remote as written is public and the rewritten one
	// is an ssh host the admin owner could use.
	rewritten := h.mirror(t, "rewritten-origin-admin", admin, [2]string{"origin", "git://1.1.1.1/x.git"})
	test.RunGit(t, rewritten, "config", "url.ssh://git@"+addr+"/.insteadOf", "git://1.1.1.1/")
	// The LFS endpoint stored at import is checked before the object the
	// synced source points to is fetched from it.
	lfsMirror := h.mirror(t, "lfs-endpoint-admin", admin, [2]string{"origin", source})
	test.RunGit(t, lfsMirror, "config", "lfs.url", "http://"+addr+"/x.git")

	h.sync()

	if n := connections(); n != 0 {
		t.Errorf("mirror sync made %d connections to the loopback address, want 0", n)
	}
	if got := strings.TrimSpace(test.RunGit(t, lfsMirror, "for-each-ref", "--format=%(refname)", "refs/heads/main")); got != "refs/heads/main" {
		t.Errorf("mirror with an allowed origin did not sync main: %q", got)
	}
	// The LFS client's own address check would also stop the fetch, so the
	// log shows that the endpoint check refused it first.
	if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "repo=lfs-endpoint-admin") && strings.Contains(line, "lfs endpoint not allowed")
	}) {
		t.Errorf("no LFS endpoint refusal logged for lfs-endpoint-admin:\n%s", logs.String())
	}
}

// TestMirrorSyncOverSSH checks that a mirror syncs from an ssh remote with
// the server's client key when its owner is a server admin or it has no
// owning user, not when its owner is another user, and that a configured
// allowed ssh host lets a mirror owned by any user sync.
func TestMirrorSyncOverSSH(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, tc := range []struct {
		name      string
		allowHost bool
		owner     string
		wantSync  bool
	}{
		{"admin owner", false, "admin", true},
		{"no owning user", false, "none", true},
		{"user owner", false, "user", false},
		{"user owner, host allowed", true, "user", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keyPath := filepath.Join(t.TempDir(), "client_ed25519")
			clientKey := test.WriteClientKey(t, keyPath)
			root := t.TempDir()
			head := test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
			srv := test.ServeGitOverSSH(t, root, clientKey)

			t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
			if tc.allowHost {
				t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", srv.Addr)
			}
			h := newMirrorHarness(t)

			var owner proto.User
			switch tc.owner {
			case "admin":
				u, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
				if err != nil {
					t.Fatal(err)
				}
				owner = u
			case "user":
				u, err := h.be.CreateUser(h.ctx, "mirror-user", proto.UserOptions{})
				if err != nil {
					t.Fatal(err)
				}
				owner = u
			default:
				owner = certificateUser("user:certwriter", "access-level:read-write")
			}
			path := h.mirror(t, "mirror", owner, [2]string{"origin", "ssh://git@" + srv.Addr + "/source.git"})

			h.sync()

			got := strings.TrimSpace(test.RunGit(t, path, "for-each-ref", "--format=%(objectname)", "refs/heads/main"))
			if synced := got == head; synced != tc.wantSync {
				t.Errorf("main after sync = %q (synced %t), want synced %t", got, synced, tc.wantSync)
			}
			if !tc.wantSync && srv.Connections() != 0 {
				t.Errorf("refused sync made %d ssh connections, want 0", srv.Connections())
			}
		})
	}
}

// TestMirrorSyncStopsAtTheTimeLimit checks that a mirror sync from a remote
// that accepts the connection and then stalls stops at remote_fetch.timeout
// and logs why, that no process stays connected to the remote, and that the
// pass goes on to sync the other mirrors. Mirrors owned by a server admin,
// by no user (a certificate user's) and by a user whose remote's host is
// allowed are checked.
func TestMirrorSyncStopsAtTheTimeLimit(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	keyPath := filepath.Join(t.TempDir(), "client_ed25519")
	clientKey := test.WriteClientKey(t, keyPath)
	stalled := test.ServeStallingGitOverSSH(t, clientKey)
	root := t.TempDir()
	head := test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
	healthy := test.ServeGitOverSSH(t, root, clientKey)

	t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
	t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", stalled.Addr+","+healthy.Addr)
	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "2s")
	h := newMirrorHarness(t)
	var logs syncBuffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	user, err := h.be.CreateUser(h.ctx, "mirror-user", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	owners := map[string]proto.User{
		"admin": admin,
		"none":  certificateUser("user:certwriter", "access-level:read-write"),
		"user":  user,
	}
	var paths []string
	for kind, owner := range owners {
		h.mirror(t, "stalled-"+kind, owner, [2]string{"origin", "ssh://git@" + stalled.Addr + "/x.git"})
		paths = append(paths, h.mirror(t, "healthy-"+kind, owner, [2]string{"origin", "ssh://git@" + healthy.Addr + "/source.git"}))
	}

	done := make(chan struct{})
	go func() {
		h.sync()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("mirror sync pass did not finish within a minute")
	}

	if n := stalled.Connections(); n != len(owners) {
		t.Errorf("stalled remote got %d connections, want %d", n, len(owners))
	}
	deadline := time.Now().Add(10 * time.Second)
	for stalled.Open() != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if n := stalled.Open(); n != 0 {
		t.Errorf("%d connections to the stalled remote still open, want none", n)
	}
	if n := strings.Count(logs.String(), "mirror sync stopped at the time limit"); n != len(owners) {
		t.Errorf("logged %d stopped syncs, want %d:\n%s", n, len(owners), logs.String())
	}
	for _, path := range paths {
		if got := strings.TrimSpace(test.RunGit(t, path, "for-each-ref", "--format=%(objectname)", "refs/heads/main")); got != head {
			t.Errorf("%s main after sync = %q, want %s", filepath.Base(path), got, head)
		}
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

// stallLFS makes the backend's LFS clients, for the rest of the test, reach
// an https server that accepts each request and never answers it until the
// request is given up or the test ends. It returns a function that counts
// the requests the server has received.
func stallLFS(t *testing.T) func() int {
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
	t.Cleanup(backend.SetLFSClientForTesting(func(e lfs.Endpoint) lfs.Client { return lfs.NewHTTPClient(e, client) }))
	return func() int { return len(received) }
}

// TestMirrorSyncTimeLimitCoversRemoteChecks checks that the time limit
// starts before a mirror sync checks its remotes and its LFS endpoint: a
// sync whose hostname lookup never answers stops at remote_fetch.timeout and
// logs why, and the pass finishes.
func TestMirrorSyncTimeLimitCoversRemoteChecks(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	keyPath := filepath.Join(t.TempDir(), "client_ed25519")
	clientKey := test.WriteClientKey(t, keyPath)
	root := t.TempDir()
	head := test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)

	t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "1s")
	h := newMirrorHarness(t)
	var logs syncBuffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	lookups := stallLookups(t)

	owner := certificateUser("user:certwriter", "access-level:read-write")
	h.mirror(t, "remote-lookup", owner, [2]string{"origin", "https://stalled.example/x.git"})
	lfsPath := h.mirror(t, "lfs-lookup", owner, [2]string{"origin", "ssh://git@" + srv.Addr + "/source.git"})
	test.RunGit(t, lfsPath, "config", "lfs.url", "https://stalled.example/x.git/info/lfs")

	done := make(chan struct{})
	go func() {
		h.sync()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("mirror sync pass did not finish within a minute")
	}

	if n := lookups(); n < 2 {
		t.Fatalf("%d hostname lookups, want one for the remote and one for the LFS endpoint", n)
	}
	for _, want := range []string{
		"mirror sync stopped at the time limit while checking its remotes",
		"mirror sync stopped at the time limit while fetching lfs objects",
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log does not say %q:\n%s", want, logs.String())
		}
	}
	if got := strings.TrimSpace(test.RunGit(t, lfsPath, "for-each-ref", "--format=%(objectname)", "refs/heads/main")); got != head {
		t.Errorf("main after sync = %q, want %s: the fetch comes before the LFS endpoint check", got, head)
	}
}

// TestMirrorSyncLFSFetchStopsAtTheTimeLimit checks that a mirror sync whose
// LFS server accepts the request and then stalls stops at
// remote_fetch.timeout and logs why, after fetching the refs, for a mirror
// owned by a server admin and one with no owning user.
func TestMirrorSyncLFSFetchStopsAtTheTimeLimit(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	keyPath := filepath.Join(t.TempDir(), "client_ed25519")
	clientKey := test.WriteClientKey(t, keyPath)
	root := t.TempDir()
	files := map[string]string{}
	for i := range 3 {
		content := fmt.Sprintf("stalled object %d\n", i)
		sum := sha256.Sum256([]byte(content))
		files[fmt.Sprintf("object-%d.bin", i)] = fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%x\nsize %d\n", sum, len(content))
	}
	head := test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), files)
	srv := test.ServeGitOverSSH(t, root, clientKey)

	t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "2s")
	h := newMirrorHarness(t)
	if !h.cfg.LFS.Enabled {
		t.Fatal("LFS is off, want it on")
	}
	var logs syncBuffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	requests := stallLFS(t)

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for kind, owner := range map[string]proto.User{
		"admin": admin,
		"none":  certificateUser("user:certwriter", "access-level:read-write"),
	} {
		path := h.mirror(t, "lfs-"+kind, owner, [2]string{"origin", "ssh://git@" + srv.Addr + "/source.git"})
		test.RunGit(t, path, "config", "lfs.url", "https://1.1.1.1/source.git/info/lfs")
		paths = append(paths, path)
	}

	done := make(chan struct{})
	go func() {
		h.sync()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("mirror sync pass did not finish within a minute")
	}

	if n := requests(); n < len(paths) {
		t.Fatalf("the LFS server got %d requests, want at least %d: the test proves nothing", n, len(paths))
	}
	if n := strings.Count(logs.String(), "mirror sync stopped at the time limit while fetching lfs objects"); n != len(paths) {
		t.Errorf("logged %d syncs stopped while fetching LFS objects, want %d:\n%s", n, len(paths), logs.String())
	}
	for _, path := range paths {
		if got := strings.TrimSpace(test.RunGit(t, path, "for-each-ref", "--format=%(objectname)", "refs/heads/main")); got != head {
			t.Errorf("%s main after sync = %q, want %s", filepath.Base(path), got, head)
		}
	}
}

// TestMirrorSyncStopsWhenTheLFSPointerSearchReachesTheTimeLimit checks that
// a mirror sync whose time limit passes while git reads the repository's
// blobs to find LFS pointers, before any pointer is found, is logged as
// stopped at the limit rather than as finished.
func TestMirrorSyncStopsWhenTheLFSPointerSearchReachesTheTimeLimit(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	keyPath := filepath.Join(t.TempDir(), "client_ed25519")
	clientKey := test.WriteClientKey(t, keyPath)
	root := t.TempDir()
	content := "held object\n"
	sum := sha256.Sum256([]byte(content))
	head := test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), map[string]string{
		"object.bin": fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%x\nsize %d\n", sum, len(content)),
	})
	srv := test.ServeGitOverSSH(t, root, clientKey)

	t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "3s")
	h := newMirrorHarness(t)
	var logs syncBuffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	requests := stallLFS(t)

	owner := certificateUser("user:certwriter", "access-level:read-write")
	path := h.mirror(t, "scan-held", owner, [2]string{"origin", "ssh://git@" + srv.Addr + "/source.git"})
	test.RunGit(t, path, "config", "lfs.url", "https://1.1.1.1/source.git/info/lfs")

	// git cat-file --batch, which reads the blobs, takes what it is given
	// and then answers nothing.
	dir := t.TempDir()
	test.WriteGitWrapper(t, dir, `if [ "$1" = cat-file ] && [ "$2" = --batch ]; then cat >/dev/null; exec sleep 60; fi`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	done := make(chan struct{})
	go func() {
		h.sync()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("mirror sync pass did not finish within a minute")
	}

	if got := strings.TrimSpace(test.RunGit(t, path, "for-each-ref", "--format=%(objectname)", "refs/heads/main")); got != head {
		t.Fatalf("main after sync = %q, want %s: the fetch comes before the pointer search", got, head)
	}
	if n := requests(); n != 0 {
		t.Errorf("the LFS server got %d requests, want none: no pointer was found", n)
	}
	if !strings.Contains(logs.String(), "mirror sync stopped at the time limit while fetching lfs objects") {
		t.Errorf("log does not say the sync stopped at the time limit:\n%s", logs.String())
	}
}

// syncBuffer is a bytes.Buffer that the mirror job's workers may write to
// at once.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// oldGitChild marks the child process of TestMirrorSyncStopsWhenGitIsTooOld.
const oldGitChild = "GELATO_TEST_MIRROR_OLD_GIT"

// TestMirrorSyncStopsWhenGitIsTooOld checks that a mirror sync does nothing
// when the installed git is too old to apply the checks on remotes. The git
// version is read once per process, so the sync runs in a child process whose
// git reports an old version.
func TestMirrorSyncStopsWhenGitIsTooOld(t *testing.T) {
	if os.Getenv(oldGitChild) == "1" {
		mirrorSyncWithOldGit(t)
		return
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}
	bin := t.TempDir()
	test.WriteGitWrapper(t, bin, `if [ "$1" = version ] || [ "$1" = --version ]; then
  echo 'git version 2.30.2'
  exit 0
fi`)

	// The child gets its own time limit, and the parent stops waiting for
	// it, or for processes that still hold its output, soon after that.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], //nolint:gosec
		"-test.run=^TestMirrorSyncStopsWhenGitIsTooOld$", "-test.v", "-test.timeout=90s")
	cmd.Env = append(os.Environ(), oldGitChild+"=1", "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mirror sync with an old git: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: TestMirrorSyncStopsWhenGitIsTooOld") {
		t.Fatalf("child did not run the sync:\n%s", out)
	}
}

// mirrorSyncWithOldGit runs one mirror sync of a mirror that would sync over
// ssh if git were new enough, and checks that it made no connection.
func mirrorSyncWithOldGit(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "client_ed25519")
	clientKey := test.WriteClientKey(t, keyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)

	t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
	h := newMirrorHarness(t)

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	path := h.mirror(t, "mirror", admin, [2]string{"origin", "ssh://git@" + srv.Addr + "/source.git"})

	h.sync()

	if n := srv.Connections(); n != 0 {
		t.Errorf("mirror sync with an old git made %d ssh connections, want 0", n)
	}
	if got := strings.TrimSpace(test.RunGit(t, path, "for-each-ref", "refs/heads/main")); got != "" {
		t.Errorf("mirror synced main (%s) with an old git", got)
	}
}

// TestMirrorSyncRefusalLogOmitsCredentials checks that the warning logged
// for a mirror whose remote git configuration would rewrite carries no part
// of the remote URL, which can hold a password.
func TestMirrorSyncRefusalLogOmitsCredentials(t *testing.T) {
	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	path := h.mirror(t, "rewritten", admin, [2]string{"origin", "https://mirror-user:secret-word@1.1.1.1/x.git"})
	test.RunGit(t, path, "config", "url.https://1.0.0.1/.insteadOf", "https://mirror-user:secret-word@1.1.1.1/")

	h.sync()

	if !strings.Contains(logs.String(), "skipping mirror sync") {
		t.Fatalf("no refusal logged:\n%s", logs.String())
	}
	for _, part := range []string{"secret-word", "mirror-user", "1.1.1.1"} {
		if strings.Contains(logs.String(), part) {
			t.Errorf("log contains %q:\n%s", part, logs.String())
		}
	}
}

// TestMirrorSyncChecksRedirectSettings checks that a mirror sync is skipped
// while the mirror's git configuration could follow HTTP redirects for its
// https remote.
func TestMirrorSyncChecksRedirectSettings(t *testing.T) {
	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	path := h.mirror(t, "redirects-admin", admin, [2]string{"origin", "https://1.1.1.1/x.git"})
	test.RunGit(t, path, "config", "http.https://1.1.1.1/.followRedirects", "true")

	h.sync()

	if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "skipping mirror sync: cannot prepare the git environment") &&
			strings.Contains(line, "repo=redirects-admin")
	}) {
		t.Errorf("mirror sync not skipped for its redirect setting:\n%s", logs.String())
	}
}

// TestMirrorSyncPinsTheCheckedAddress checks that a mirror sync is given the
// address that was checked: for mirrors of https and git:// remotes on a
// made-up hostname, the sync runs one git fetch naming the mirror's remote,
// and no git ls-remote or git remote update, and the fetch receives every
// pin the check produced.
func TestMirrorSyncPinsTheCheckedAddress(t *testing.T) {
	t.Cleanup(ssrf.SetLookupHostForTesting(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
	}))
	h := newMirrorHarness(t)
	calls := test.RecordGit(t, "fetch", "ls-remote", "remote-update")

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	mirrors := map[string]string{}
	for i, remote := range []string{"https://pinned.example/x.git", "git://pinned.example/x.git"} {
		path := h.mirror(t, fmt.Sprintf("pinned-%d", i), admin, [2]string{"origin", remote})
		dir, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		mirrors[dir] = remote
	}

	h.sync()

	type command struct{ dir, name string }
	ran := map[command]int{}
	for _, c := range calls() {
		remote, ok := mirrors[c.Dir]
		if !ok {
			continue
		}
		name := c.Args[0]
		if slices.Equal(c.Args[:min(2, len(c.Args))], []string{"remote", "update"}) {
			name = "remote update"
		}
		ran[command{c.Dir, name}]++
		if !slices.Contains(c.Args, "origin") {
			t.Errorf("git %v for %s does not name the remote", c.Args, remote)
		}
		v, err := ssrf.ValidateGitRemote(context.Background(), remote, ssrf.GitRemotePolicy{})
		if err != nil || len(v.Config) == 0 {
			t.Fatalf("no pin for %s: %v", remote, err)
		}
		for _, pin := range v.Config {
			if !c.Has(pin.Key, pin.Value) {
				t.Errorf("git %v for %s lacks %s=%s: %v", c.Args, remote, pin.Key, pin.Value, c.Config)
			}
		}
	}
	for dir, remote := range mirrors {
		for name, want := range map[string]int{"fetch": 1, "ls-remote": 0, "remote update": 0} {
			if n := ran[command{dir, name}]; n != want {
				t.Errorf("mirror of %s ran git %s %d times, want %d", remote, name, n, want)
			}
		}
	}
}

// TestMirrorSyncFetchesOnlyFromItsRemotes checks that a mirror sync fetches
// from the mirror's checked remotes by name, never from a destination git
// would choose itself. Neither a branch.<name>.remote that names a URL nor a
// remotes.default group leads the sync anywhere else, and the mirror still
// syncs from its remote. A remotes.<group> setting with the name of a remote
// skips the sync. Nothing connects to the URLs those settings name.
func TestMirrorSyncFetchesOnlyFromItsRemotes(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	addr, connections := test.CountConnections(t)
	elsewhere := "http://" + addr + "/x.git"

	clientKey := test.WriteClientKey(t, h.cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)
	source := "ssh://git@" + srv.Addr + "/source.git"

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	branchRemote := h.mirror(t, "branch-remote", admin, [2]string{"origin", source})
	test.RunGit(t, branchRemote, "config", "branch.main.remote", elsewhere)
	defaultGroup := h.mirror(t, "default-group", admin, [2]string{"origin", source})
	test.RunGit(t, defaultGroup, "config", "remotes.default", elsewhere)
	sameNameGroup := h.mirror(t, "same-name-group", admin, [2]string{"origin", source})
	test.RunGit(t, sameNameGroup, "config", "remotes.origin", elsewhere+" "+elsewhere+"/2")

	h.sync()

	if n := connections(); n != 0 {
		t.Errorf("mirror sync made %d connections to URLs those settings name, want 0", n)
	}
	for _, path := range []string{branchRemote, defaultGroup} {
		if got := strings.TrimSpace(test.RunGit(t, path, "for-each-ref", "--format=%(refname)", "refs/heads/main")); got != "refs/heads/main" {
			t.Errorf("mirror %s did not sync main from its remote: %q", filepath.Base(path), got)
		}
	}
	if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "skipping mirror sync: remote not allowed") && strings.Contains(line, "repo=same-name-group")
	}) {
		t.Errorf("mirror sync with a remote group named like its remote was not skipped:\n%s", logs.String())
	}
}

// syncSources serves bare repositories over ssh for mirror sync tests, with
// the server's client key, and returns the ssh URL of each, a function that
// adds a commit writing content to README.md on main in one of them, and the
// directory that holds them (each is <name>.git there).
func syncSources(t *testing.T, h *mirrorHarness, names ...string) (map[string]string, func(name, content string), string) {
	t.Helper()

	clientKey := test.WriteClientKey(t, h.cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	srv := test.ServeGitOverSSH(t, root, clientKey)
	urls := map[string]string{}
	for _, name := range names {
		urls[name] = "ssh://git@" + srv.Addr + "/" + name + ".git"
	}
	commit := func(name, content string) {
		t.Helper()
		test.CommitToBareRepository(t, filepath.Join(root, name+".git"), "README.md", content)
	}
	return urls, commit, root
}

// mirrorReadme returns README.md at ref in the mirror at path, or "" if the
// ref does not exist.
func mirrorReadme(t *testing.T, path, ref string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", "show", ref+":README.md")
	cmd.Dir = path
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// eventRecorder records the repository events published through it.
type eventRecorder struct {
	mu     sync.Mutex
	events []messages.RepositoryEvent
}

func (r *eventRecorder) PublishRepositoryEvent(_ context.Context, event messages.RepositoryEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
	return nil
}

func (r *eventRecorder) Close() error { return nil }

// pulled counts the remote-pulled events and checks that they have no actor.
func (r *eventRecorder) pulled(t *testing.T, repo string) int {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.events {
		if e.Type == messages.EventRepositoryRemotePulled && e.Repository == repo {
			if e.Actor != "" {
				t.Errorf("scheduled pull for %s has actor %q, want no actor", repo, e.Actor)
			}
			n++
		}
	}
	return n
}

// TestMirrorSyncWithARemoteNamedDefault checks that a mirror with two
// remotes, one of them named "default", syncs from both, whether "default"
// comes first or last in the mirror's list of remotes: after each of two
// syncs, each remote's branch holds the content last committed to that
// remote's source, and the sync has published its remote-pulled event.
func TestMirrorSyncWithARemoteNamedDefault(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	published := &eventRecorder{}
	h.ctx = events.WithPublisher(h.ctx, published)
	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}

	// git remote lists remotes by name: "backup" comes before "default",
	// "origin" after it.
	cases := map[string][]string{"default-last": {"backup", "default"}, "default-first": {"default", "origin"}}
	var sources []string
	for name, remotes := range cases {
		for _, remote := range remotes {
			sources = append(sources, name+"-"+remote)
		}
	}
	urls, commit, _ := syncSources(t, h, sources...)
	paths := map[string]string{}
	for name, remotes := range cases {
		path := h.mirror(t, name, admin)
		for _, remote := range remotes {
			commit(name+"-"+remote, "# "+name+" "+remote+" 1\n")
			test.RunGit(t, path, "remote", "add", remote, urls[name+"-"+remote])
		}
		paths[name] = path
	}

	for round := 1; round <= 2; round++ {
		if round == 2 {
			for name, remotes := range cases {
				for _, remote := range remotes {
					commit(name+"-"+remote, fmt.Sprintf("# %s %s %d\n", name, remote, round))
				}
			}
		}
		h.sync()
		for name, remotes := range cases {
			if n := published.pulled(t, name); n != round {
				t.Errorf("after sync %d, %s has %d remote-pulled events, want %d", round, name, n, round)
			}
			for _, remote := range remotes {
				want := fmt.Sprintf("# %s %s %d\n", name, remote, round)
				if got := mirrorReadme(t, paths[name], "refs/remotes/"+remote+"/main"); got != want {
					t.Errorf("sync %d of %s: %s's main has README %q, want %q", round, name, remote, got, want)
				}
			}
		}
	}
	if strings.Contains(logs.String(), "error syncing mirror") || strings.Contains(logs.String(), "skipping mirror sync") {
		t.Errorf("mirror sync logged an error:\n%s", logs.String())
	}
}

// TestMirrorSyncSkipsRemotesLeftOutOfUpdates checks that a mirror sync
// fetches from the remotes git's remote update fetches from: a remote whose
// remote.<name>.skipDefaultUpdate or remote.<name>.skipFetchAll is true is
// left out, so its branch is not fetched and nothing connects to it, while
// the mirror's other remote syncs.
func TestMirrorSyncSkipsRemotesLeftOutOfUpdates(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	addr, connections := test.CountConnections(t)
	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	urls, commit, _ := syncSources(t, h, "origin", "skipped-update", "skipped-fetch-all")
	path := h.mirror(t, "opted-out", admin)
	for name, url := range urls {
		commit(name, "# "+name+"\n")
		test.RunGit(t, path, "remote", "add", name, url)
	}
	test.RunGit(t, path, "config", "remote.skipped-update.skipDefaultUpdate", "true")
	test.RunGit(t, path, "config", "remote.skipped-fetch-all.skipFetchAll", "yes")
	test.RunGit(t, path, "remote", "add", "skipped-internal", "http://"+addr+"/x.git")
	test.RunGit(t, path, "config", "remote.skipped-internal.skipDefaultUpdate", "true")

	h.sync()

	if got := mirrorReadme(t, path, "refs/remotes/origin/main"); got != "# origin\n" {
		t.Errorf("origin's main has README %q, want it synced", got)
	}
	for _, name := range []string{"skipped-update", "skipped-fetch-all"} {
		if got := mirrorReadme(t, path, "refs/remotes/"+name+"/main"); got != "" {
			t.Errorf("%s's main was fetched (README %q), want it left out", name, got)
		}
	}
	if n := connections(); n != 0 {
		t.Errorf("mirror sync made %d connections to a remote left out of updates, want 0", n)
	}
}

// TestMirrorSyncKeepsEveryRemotesRefs checks that a mirror sync keeps the
// refs each of the mirror's remotes provides when one remote's refspec
// covers another's: a mirror remote with +refs/*:refs/* beside a tracking
// remote whose refs/remotes/<name>/* falls under it, whichever of the two
// comes first in the mirror's list of remotes. Neither remote is pruned, so
// after each of two syncs both remotes' branches are there with the content
// last committed to their sources, branches deleted at a remote stay as
// they were, and the sync has published its remote-pulled event.
func TestMirrorSyncKeepsEveryRemotesRefs(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	published := &eventRecorder{}
	h.ctx = events.WithPublisher(h.ctx, published)
	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}

	// git remote lists remotes by name: "upstream" comes after the mirror
	// remote "origin", "backup" before it.
	cases := map[string]string{"tracking-last": "upstream", "tracking-first": "backup"}
	var sources []string
	for name := range cases {
		sources = append(sources, name+"-mirror", name+"-tracking")
	}
	urls, commit, root := syncSources(t, h, sources...)
	branch := func(source string, args ...string) {
		t.Helper()
		test.RunGit(t, filepath.Join(root, source+".git"), append([]string{"branch"}, args...)...)
	}
	paths := map[string]string{}
	for name, tracking := range cases {
		commit(name+"-mirror", "# "+name+" mirror 1\n")
		branch(name+"-mirror", "feature", "main")
		commit(name+"-tracking", "# "+name+" tracking 1\n")
		branch(name+"-tracking", "topic", "main")
		path := h.mirror(t, name, admin, [2]string{"origin", urls[name+"-mirror"]})
		test.RunGit(t, path, "remote", "add", tracking, urls[name+"-tracking"])
		paths[name] = path
	}

	check := func(round int) {
		t.Helper()
		for name, tracking := range cases {
			want := map[string]string{
				"refs/heads/main":                    fmt.Sprintf("# %s mirror %d\n", name, round),
				"refs/remotes/" + tracking + "/main": fmt.Sprintf("# %s tracking %d\n", name, round),
			}
			// Branches deleted at their remote before the second sync are
			// kept: neither remote prunes.
			want["refs/heads/feature"] = "# " + name + " mirror 1\n"
			want["refs/remotes/"+tracking+"/topic"] = "# " + name + " tracking 1\n"
			for ref, readme := range want {
				if got := mirrorReadme(t, paths[name], ref); got != readme {
					t.Errorf("after sync %d of %s, %s has README %q, want %q", round, name, ref, got, readme)
				}
			}
			if n := published.pulled(t, name); n != round {
				t.Errorf("after sync %d, %s has %d remote-pulled events, want %d", round, name, n, round)
			}
		}
	}

	h.sync()
	check(1)

	for name := range cases {
		commit(name+"-mirror", "# "+name+" mirror 2\n")
		branch(name+"-mirror", "-D", "feature")
		commit(name+"-tracking", "# "+name+" tracking 2\n")
		branch(name+"-tracking", "-D", "topic")
	}
	h.sync()
	check(2)

	if strings.Contains(logs.String(), "error syncing mirror") || strings.Contains(logs.String(), "skipping mirror sync") {
		t.Errorf("mirror sync logged an error:\n%s", logs.String())
	}
}

// mirrorRef returns the object ref names in the repository at path, or ""
// if there is no such ref.
func mirrorRef(t *testing.T, path, ref string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", "rev-parse", "--verify", "--quiet", ref)
	cmd.Dir = path
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// newSyncedMirror creates a mirror owned by a server admin, with remotes added
// as given (name, URL, and whether it is a mirror remote with
// +refs/*:refs/*), and returns its path.
func newSyncedMirror(t *testing.T, h *mirrorHarness, name string, remotes ...[3]string) string {
	t.Helper()
	admin, err := h.be.User(h.ctx, "mirror-admin")
	if err != nil {
		admin, err = h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
		if err != nil {
			t.Fatal(err)
		}
	}
	path := h.mirror(t, name, admin)
	for _, r := range remotes {
		args := []string{"remote", "add", r[0], r[1]}
		if r[2] == "mirror" {
			args = []string{"remote", "add", "--mirror=fetch", r[0], r[1]}
		}
		test.RunGit(t, path, args...)
	}
	return path
}

// TestMirrorSyncPrunesThroughGit checks that a mirror sync removes refs that
// are gone from their remote where nothing but that remote's fetch writes
// them: for a mirror whose only remote has +refs/*:refs/*, for a lone
// tracking remote, and for two tracking remotes, each with its own
// refs/remotes/<name>/*. A branch deleted at its remote is gone after the
// next sync and the other branches are refreshed; for the mirror, a tag
// deleted at the source is gone too, the source's other tag stays, and a
// branch that exists only in the mirror is removed.
func TestMirrorSyncPrunesThroughGit(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	sources := []string{"mirror", "lone", "origin", "backup"}
	urls, commit, root := syncSources(t, h, sources...)
	for _, source := range sources {
		commit(source, "# "+source+" 1\n")
		test.RunGit(t, filepath.Join(root, source+".git"), "branch", "topic", "main")
	}
	test.RunGit(t, filepath.Join(root, "mirror.git"), "tag", "gone", "main")
	test.RunGit(t, filepath.Join(root, "mirror.git"), "tag", "kept", "main")
	mirror := newSyncedMirror(t, h, "lone-mirror", [3]string{"origin", urls["mirror"], "mirror"})
	lone := newSyncedMirror(t, h, "lone-tracking", [3]string{"origin", urls["lone"], ""})
	tracking := newSyncedMirror(t, h, "two-tracking",
		[3]string{"origin", urls["origin"], ""}, [3]string{"backup", urls["backup"], ""})
	refs := map[string]map[string]string{
		mirror:   {"refs/heads/main": "mirror", "refs/heads/topic": "mirror", "refs/tags/gone": "mirror", "refs/tags/kept": "mirror"},
		lone:     {"refs/remotes/origin/main": "lone", "refs/remotes/origin/topic": "lone"},
		tracking: {"refs/remotes/origin/main": "origin", "refs/remotes/origin/topic": "origin", "refs/remotes/backup/main": "backup", "refs/remotes/backup/topic": "backup"},
	}

	h.sync()
	for path, want := range refs {
		for ref, source := range want {
			if got := mirrorReadme(t, path, ref); got != "# "+source+" 1\n" {
				t.Errorf("after sync 1 of %s, %s has README %q, want %q", filepath.Base(path), ref, got, "# "+source+" 1\n")
			}
		}
	}

	for _, source := range sources {
		commit(source, "# "+source+" 2\n")
		test.RunGit(t, filepath.Join(root, source+".git"), "branch", "-D", "topic")
	}
	test.RunGit(t, filepath.Join(root, "mirror.git"), "tag", "-d", "gone")
	// A ref that exists only in the mirror, as if pushed to it, is removed:
	// the mirror reproduces its source.
	test.RunGit(t, mirror, "update-ref", "refs/heads/local-only", mirrorRef(t, mirror, "refs/heads/main"))
	h.sync()
	if got := mirrorRef(t, mirror, "refs/heads/local-only"); got != "" {
		t.Errorf("after sync 2, the mirror's local-only branch is still there (%s), want it removed", got)
	}
	for path, want := range refs {
		for ref, source := range want {
			wantReadme := "# " + source + " 2\n"
			switch {
			case strings.HasSuffix(ref, "/topic"), ref == "refs/tags/gone":
				wantReadme = ""
			case ref == "refs/tags/kept":
				wantReadme = "# " + source + " 1\n"
			}
			if got := mirrorReadme(t, path, ref); got != wantReadme {
				t.Errorf("after sync 2 of %s, %s has README %q, want %q", filepath.Base(path), ref, got, wantReadme)
			}
		}
	}
}

// TestMirrorSyncKeepsRefsOtherRemotesWrite checks that a mirror sync does not
// prune a remote whose refs another remote of the mirror can write: through
// a destination git expands (remotes/origin/extra), or through a symbolic
// ref that points into refs/remotes/origin/. The ref the other remote wrote
// stays over two syncs, the remote's own branch is refreshed, and its
// branch deleted at the remote stays too.
func TestMirrorSyncKeepsRefsOtherRemotesWrite(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, tc := range []struct {
		name, refspec, symref string
	}{
		{"abbreviated destination", "+refs/heads/extra:remotes/origin/extra", ""},
		{"symbolic ref destination", "+refs/heads/extra:refs/heads/alias", "refs/heads/alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMirrorHarness(t)
			urls, commit, root := syncSources(t, h, "origin", "backup")
			commit("origin", "# origin 1\n")
			test.RunGit(t, filepath.Join(root, "origin.git"), "branch", "topic", "main")
			commit("backup", "# backup extra\n")
			test.RunGit(t, filepath.Join(root, "backup.git"), "branch", "extra", "main")
			path := newSyncedMirror(t, h, "written", [3]string{"origin", urls["origin"], ""}, [3]string{"backup", urls["backup"], ""})
			test.RunGit(t, path, "config", "--replace-all", "remote.backup.fetch", tc.refspec)
			if tc.symref != "" {
				test.RunGit(t, path, "symbolic-ref", tc.symref, "refs/remotes/origin/extra")
			}

			for round := 1; round <= 2; round++ {
				if round == 2 {
					commit("origin", "# origin 2\n")
					test.RunGit(t, filepath.Join(root, "origin.git"), "branch", "-D", "topic")
				}
				h.sync()
				for ref, want := range map[string]string{
					"refs/remotes/origin/extra": "# backup extra\n",
					"refs/remotes/origin/main":  fmt.Sprintf("# origin %d\n", round),
					"refs/remotes/origin/topic": "# origin 1\n",
				} {
					if got := mirrorReadme(t, path, ref); got != want {
						t.Errorf("after sync %d, %s has README %q, want %q", round, ref, got, want)
					}
				}
			}
		})
	}
}

// TestMirrorSyncPrunesOnlyFromItsFetch checks that a mirror sync removes
// refs only through git fetch, judged by what the remote advertised to that
// fetch: it runs no git ls-remote and no git update-ref of its own. A
// stand-in for those commands answers with an empty listing, or with one
// that differs from the remote, and nothing calls it. The pruned tracking
// remote's branch is refreshed, its deleted branch is removed, and the tag
// stays.
func TestMirrorSyncPrunesOnlyFromItsFetch(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, tc := range []struct{ name, listing string }{
		{"empty listing", ""},
		{"differing listing", "0000000000000000000000000000000000000000\trefs/heads/main\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMirrorHarness(t)
			urls, commit, root := syncSources(t, h, "source")
			source := filepath.Join(root, "source.git")
			commit("source", "# source 1\n")
			test.RunGit(t, source, "tag", "v1", "main")
			test.RunGit(t, source, "branch", "topic", "main")
			path := newSyncedMirror(t, h, "mirror", [3]string{"origin", urls["source"], ""})
			h.sync()

			commit("source", "# source 2\n")
			test.RunGit(t, source, "branch", "-D", "topic")
			calls := test.RecordGitAnswering(t, 0, tc.listing, "ls-remote", "update-ref")
			h.sync()

			if n := len(calls()); n != 0 {
				t.Errorf("mirror sync ran %d git ls-remote or update-ref commands of its own, want none: %v", n, calls())
			}
			if got := mirrorReadme(t, path, "refs/remotes/origin/main"); got != "# source 2\n" {
				t.Errorf("main has README %q, want it refreshed", got)
			}
			if got := mirrorRef(t, path, "refs/remotes/origin/topic"); got != "" {
				t.Errorf("topic = %q, want it removed: its branch was deleted at the remote", got)
			}
			if got, want := mirrorRef(t, path, "refs/tags/v1"), mirrorRef(t, source, "refs/tags/v1"); got == "" || got != want {
				t.Errorf("tag v1 = %q, want %q", got, want)
			}
		})
	}
}

// TestMirrorSyncKeepsExactObjectRefspecs checks that a mirror sync keeps a
// ref its remote's refspec fetches by exact object ID while git prunes that
// remote: the ref names that object after each of two syncs, while the
// remote's branch moves on.
func TestMirrorSyncKeepsExactObjectRefspecs(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	urls, commit, root := syncSources(t, h, "source")
	commit("source", "# source 1\n")
	source := filepath.Join(root, "source.git")
	first := mirrorRef(t, source, "refs/heads/main")
	test.RunGit(t, source, "config", "uploadpack.allowReachableSHA1InWant", "true")
	path := newSyncedMirror(t, h, "exact", [3]string{"origin", urls["source"], ""})
	test.RunGit(t, path, "config", "--add", "remote.origin.fetch", "+"+first+":refs/remotes/origin/pinned")

	for round := 1; round <= 2; round++ {
		if round == 2 {
			commit("source", "# source 2\n")
		}
		h.sync()
		if got := mirrorRef(t, path, "refs/remotes/origin/pinned"); got != first {
			t.Errorf("after sync %d, refs/remotes/origin/pinned = %q, want %s", round, got, first)
		}
		if got, want := mirrorRef(t, path, "refs/remotes/origin/main"), mirrorRef(t, source, "refs/heads/main"); got != want {
			t.Errorf("after sync %d, refs/remotes/origin/main = %q, want %s", round, got, want)
		}
	}
}

// TestMirrorSyncKeepsTagsWhenTagPruningIsOn checks that a mirror sync does
// not prune a remote for which tag pruning is on, from remote.<name>.pruneTags
// or fetch.pruneTags: the remote's tag deleted at its source stays, its
// other tag stays, and a tag a second remote fetches stays, also when that
// remote's tagOpt is --no-tags and tag pruning makes it fetch tags.
func TestMirrorSyncKeepsTagsWhenTagPruningIsOn(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, tc := range []struct {
		name   string
		config [][2]string
		other  bool
	}{
		{"remote setting, one remote", [][2]string{{"remote.origin.pruneTags", "true"}}, false},
		{"fetch setting, one remote", [][2]string{{"fetch.pruneTags", "true"}}, false},
		{"fetch setting beside a remote with --no-tags", [][2]string{{"fetch.pruneTags", "true"}, {"remote.backup.tagOpt", "--no-tags"}}, true},
		{"remote settings beside a remote with --no-tags", [][2]string{
			{"remote.origin.pruneTags", "true"}, {"remote.backup.pruneTags", "true"}, {"remote.backup.tagOpt", "--no-tags"},
		}, true},
		{"remote setting beside a remote that fetches tags", [][2]string{{"remote.origin.pruneTags", "true"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMirrorHarness(t)
			urls, commit, root := syncSources(t, h, "origin", "backup")
			origin, backup := filepath.Join(root, "origin.git"), filepath.Join(root, "backup.git")
			commit("origin", "# origin\n")
			test.RunGit(t, origin, "tag", "gone", "main")
			test.RunGit(t, origin, "tag", "kept", "main")
			commit("backup", "# backup\n")
			test.RunGit(t, backup, "tag", "backup-tag", "main")

			remotes := [][3]string{{"origin", urls["origin"], ""}}
			if tc.other {
				remotes = append(remotes, [3]string{"backup", urls["backup"], ""})
			}
			path := newSyncedMirror(t, h, "tags", remotes...)
			for _, kv := range tc.config {
				test.RunGit(t, path, "config", kv[0], kv[1])
			}

			h.sync()
			test.RunGit(t, origin, "tag", "-d", "gone")
			h.sync()

			want := []string{"gone", "kept"}
			if tc.other {
				want = append(want, "backup-tag")
			}
			for _, tag := range want {
				if mirrorRef(t, path, "refs/tags/"+tag) == "" {
					t.Errorf("after sync 2, tag %s is missing", tag)
				}
			}
		})
	}
}

// TestMirrorSyncWithSymlinkSymbolicRefs checks that a mirror sync runs on a
// repository holding a symbolic ref in the older format, a symbolic link in
// the ref directory, made by hand as older git made it. The remote's branch
// is refreshed and nothing is logged as an error. With the link pointing
// into the remote's refs, or at a name under refs/ that is not a valid ref
// name, the remote is not pruned and its branch deleted at the source
// stays; with the link pointing at a valid ref name elsewhere, the remote
// is pruned and that branch is removed.
func TestMirrorSyncWithSymlinkSymbolicRefs(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links")
	}

	for _, tc := range []struct {
		name, target string
		pruned       bool
	}{
		{"link into the remote's refs", "refs/remotes/origin/main", false},
		{"link elsewhere", "refs/heads/elsewhere", true},
		{"link to an invalid name ending in .lock", "refs/heads/x.lock", false},
		{"link to an invalid name with ..", "refs/heads/../x", false},
		{"link to an invalid name with an empty component", "refs//x", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMirrorHarness(t)
			var logs bytes.Buffer
			h.ctx = log.WithContext(h.ctx, log.New(&logs))
			urls, commit, root := syncSources(t, h, "source")
			source := filepath.Join(root, "source.git")
			commit("source", "# source 1\n")
			test.RunGit(t, source, "branch", "topic", "main")
			path := newSyncedMirror(t, h, "linked", [3]string{"origin", urls["source"], ""})
			if err := os.Symlink(tc.target, filepath.Join(path, "refs", "heads", "alias")); err != nil {
				t.Fatal(err)
			}

			h.sync()
			commit("source", "# source 2\n")
			test.RunGit(t, source, "branch", "-D", "topic")
			h.sync()

			if got := mirrorReadme(t, path, "refs/remotes/origin/main"); got != "# source 2\n" {
				t.Errorf("refs/remotes/origin/main has README %q, want it refreshed", got)
			}
			if removed := mirrorRef(t, path, "refs/remotes/origin/topic") == ""; removed != tc.pruned {
				t.Errorf("branch deleted at the source removed = %t, want %t", removed, tc.pruned)
			}
			if strings.Contains(logs.String(), "skipping mirror sync") || strings.Contains(logs.String(), "error syncing mirror") {
				t.Errorf("mirror sync logged an error:\n%s", logs.String())
			}
		})
	}
}
