package natsadmin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/log/v2"
	nats "github.com/nats-io/nats.go"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test"
	"github.com/wyrd-company/gelato/pkg/test/testdb"
	gossh "golang.org/x/crypto/ssh"
)

// adminHarness runs the NATS admin server's request handling against a real
// backend and SQLite database, with an SSH CA standing in for OpenBao. It
// skips the NATS connection: requests go straight to Server.execute.
type adminHarness struct {
	ctx      context.Context
	server   *Server
	be       *backend.Backend
	dbx      *db.DB
	ca       gossh.Signer
	requests atomic.Int64
	// published records the repository events the server publishes.
	published *eventRecorder
}

func newAdminHarness(t *testing.T) *adminHarness {
	t.Helper()

	_, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := gossh.NewSignerFromKey(caKey)
	if err != nil {
		t.Fatal(err)
	}
	openbao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(gossh.MarshalAuthorizedKey(ca.PublicKey()))
	}))
	t.Cleanup(openbao.Close)

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	// The environment selects the database, as it does for the testscripts;
	// the settings below are the harness's own.
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	cfg.OpenBao.Enabled = true
	cfg.OpenBao.PublicKeyURL = openbao.URL
	cfg.OpenBao.AllowInsecureHTTP = true
	cfg.NATS.RequestMaxSkew = time.Minute
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}

	ctx := config.WithContext(context.Background(), cfg)
	ctx = log.WithContext(ctx, log.New(io.Discard))
	published := &eventRecorder{}
	ctx = events.WithPublisher(ctx, published)

	dbx := testdb.Open(ctx, t, cfg)
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}

	st := database.New(ctx, dbx)
	ctx = db.WithContext(ctx, dbx)
	ctx = store.WithContext(ctx, st)
	be := backend.New(ctx, cfg, dbx, st)
	ctx = backend.WithContext(ctx, be)

	cache, err := certauth.NewAuthorityCache(cfg.OpenBao)
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	ctx = certauth.WithAuthorityCache(ctx, cache)

	return &adminHarness{
		ctx: ctx,
		server: &Server{
			cfg:    cfg,
			be:     be,
			cache:  cache,
			logger: log.New(io.Discard),
			ctx:    ctx,
			seen:   make(map[string]time.Time),
		},
		be:        be,
		dbx:       dbx,
		ca:        ca,
		published: published,
	}
}

// eventRecorder records the repository events published to it.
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

// Events returns the events published so far.
func (r *eventRecorder) Events() []messages.RepositoryEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]messages.RepositoryEvent(nil), r.events...)
}

// wantAdded checks that the server published one repository.added event for
// each of the names, in order, and no others, and returns them.
func (h *adminHarness) wantAdded(t *testing.T, names ...string) []messages.RepositoryEvent {
	t.Helper()
	var added []messages.RepositoryEvent
	var got []string
	for _, e := range h.published.Events() {
		if e.Type == messages.EventRepositoryAdded {
			added = append(added, e)
			got = append(got, e.Repository)
		}
	}
	if !slices.Equal(got, names) {
		t.Fatalf("repository.added events for %q, want %q", got, names)
	}
	return added
}

// certificate returns a key signed by the harness CA for the principals.
func (h *adminHarness) certificate(t *testing.T, principals ...string) (gossh.Signer, *gossh.Certificate) {
	t.Helper()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := gossh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &gossh.Certificate{
		Key:             signer.PublicKey(),
		CertType:        gossh.UserCert,
		KeyId:           principals[0],
		ValidPrincipals: principals,
		ValidAfter:      uint64(now.Add(-time.Hour).Unix()),     //nolint:gosec
		ValidBefore:     uint64(now.Add(24 * time.Hour).Unix()), //nolint:gosec
	}
	if err := cert.SignCert(rand.Reader, h.ca); err != nil {
		t.Fatal(err)
	}
	return signer, cert
}

// request signs the payload as a client would and runs it through the server
// on the action's subject.
func (h *adminHarness) request(t *testing.T, signer gossh.Signer, cert *gossh.Certificate, action string, payload map[string]interface{}) messages.AdminResponse {
	t.Helper()
	return h.requestOn(t, messages.AdminSubject(h.server.cfg.NATS.SubjectPrefix, action), signer, cert, action, payload)
}

// requestOn signs the payload as a client would and runs it through the
// server as though it arrived on subject.
func (h *adminHarness) requestOn(t *testing.T, subject string, signer gossh.Signer, cert *gossh.Certificate, action string, payload map[string]interface{}) messages.AdminResponse {
	t.Helper()

	payload["action"] = action
	payload["requestId"] = fmt.Sprintf("request-%d", h.requests.Add(1))
	payload["timestamp"] = time.Now().UTC()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := signer.Sign(rand.Reader, body)
	if err != nil {
		t.Fatal(err)
	}
	data, err := messages.Marshal(messages.AdminEnvelope{
		Payload: body,
		Signature: messages.SSHSignature{
			Format: signature.Format,
			Blob:   signature.Blob,
			Rest:   signature.Rest,
		},
		Certificate: string(gossh.MarshalAuthorizedKey(cert)),
	})
	if err != nil {
		t.Fatal(err)
	}

	msg := &nats.Msg{
		Subject: subject,
		Data:    data,
		Header:  nats.Header{},
	}
	msg.Header.Set(messages.HeaderContentType, messages.MediaTypeMessagePack)

	// Fail rather than hang if the request never returns.
	done := make(chan messages.AdminResponse, 1)
	go func() { done <- h.server.execute(msg) }()
	select {
	case resp := <-done:
		return resp
	case <-time.After(time.Minute):
		t.Fatalf("%s request did not return within a minute", action)
		return messages.AdminResponse{}
	}
}

func TestRepoCreateWithAdminCertificate(t *testing.T) {
	h := newAdminHarness(t)
	admin, adminCert := h.certificate(t, "user:certadmin", "role:admin")

	resp := h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{
		"repository":  "repo1",
		"description": "created over NATS",
	})
	if !resp.OK {
		t.Fatalf("repo.create returned error %q, want success", resp.Error)
	}

	repo, err := h.be.Repository(h.ctx, "repo1")
	if err != nil {
		t.Fatalf("repository after repo.create: %v", err)
	}
	if got := repo.Description(); got != "created over NATS" {
		t.Errorf("description = %q, want %q", got, "created over NATS")
	}
	if got := repo.UserID(); got != 0 {
		t.Errorf("owner user ID = %d, want 0 (no owning user)", got)
	}
	if repo.IsPrivate() || repo.IsHidden() {
		t.Errorf("private = %t, hidden = %t; want a public, visible repository by default", repo.IsPrivate(), repo.IsHidden())
	}
	if e := h.wantAdded(t, "repo1")[0]; e.Remote != "" || e.Actor != "certadmin" {
		t.Errorf("event remote = %q, actor = %q; want none, certadmin", e.Remote, e.Actor)
	}

	resp = h.request(t, admin, adminCert, messages.ActionRepoRename, map[string]interface{}{
		"repository": "repo1",
		"newName":    "repo1-renamed",
	})
	if !resp.OK {
		t.Fatalf("repo.rename returned error %q, want success", resp.Error)
	}
	if _, err := h.be.Repository(h.ctx, "repo1-renamed"); err != nil {
		t.Fatalf("repository after repo.rename: %v", err)
	}
}

func TestRepoCreateRequiresAdminCertificate(t *testing.T) {
	h := newAdminHarness(t)
	writer, writerCert := h.certificate(t, "user:certwriter", "repo:repo1:write")

	resp := h.request(t, writer, writerCert, messages.ActionRepoCreate, map[string]interface{}{
		"repository": "repo1",
	})
	if resp.OK {
		t.Fatal("repo.create with a non-admin certificate succeeded, want refusal")
	}
	if want := "admin principal is required"; resp.Error != want {
		t.Errorf("error = %q, want %q", resp.Error, want)
	}
	if _, err := h.be.Repository(h.ctx, "repo1"); err == nil {
		t.Error("refused repo.create left a repository behind")
	}
}

func TestRepoImportWithAdminCertificate(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newAdminHarness(t)
	admin, adminCert := h.certificate(t, "user:certadmin", "role:admin")

	// A server admin may import from any ssh host when no allowed hosts are
	// configured; the server presents its own client key.
	clientKey := test.WriteClientKey(t, h.server.cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)
	remote := "ssh://git@" + srv.Addr + "/source.git"

	resp := h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{
		"repository": "imported",
		"remote":     remote,
	})
	if !resp.OK {
		t.Fatalf("repo.create with a remote returned error %q, want success", resp.Error)
	}

	repo, err := h.be.Repository(h.ctx, "imported")
	if err != nil {
		t.Fatalf("repository after import: %v", err)
	}
	if e := h.wantAdded(t, "imported")[0]; e.Remote != remote || e.Actor != "certadmin" {
		t.Errorf("event remote = %q, actor = %q; want %q, certadmin", e.Remote, e.Actor, remote)
	}
	if got := repo.UserID(); got != 0 {
		t.Errorf("owner user ID = %d, want 0 (no owning user)", got)
	}
	r, err := repo.Open()
	if err != nil {
		t.Fatal(err)
	}
	head, err := r.HEAD()
	if err != nil {
		t.Fatalf("HEAD of imported repository: %v", err)
	}
	tree, err := r.TreePath(head, "")
	if err != nil {
		t.Fatalf("tree of imported HEAD: %v", err)
	}
	entries, err := tree.Entries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "README.md" {
		t.Errorf("imported tree = %v, want README.md", entries)
	}
}

// TestRepoImportFailureReturnsError checks that an import over NATS whose
// clone fails returns an error response, so the admin subscriber goes on to
// the next request.
func TestRepoImportFailureReturnsError(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newAdminHarness(t)
	admin, adminCert := h.certificate(t, "user:certadmin", "role:admin")

	// Nothing listens on port 1 of the loopback address, so the clone fails
	// at once.
	resp := h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{
		"repository": "broken",
		"remote":     "ssh://127.0.0.1:1/x.git",
	})
	if resp.OK {
		t.Fatal("repo.create with an unreachable remote succeeded, want an error")
	}
	if want := "import failed"; resp.Error != want {
		t.Errorf("error = %q, want %q", resp.Error, want)
	}
	if _, err := h.be.Repository(h.ctx, "broken"); err == nil {
		t.Error("failed import left a repository behind")
	}
	h.wantAdded(t)

	// The subscriber still serves the next request.
	resp = h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{
		"repository": "after",
	})
	if !resp.OK {
		t.Fatalf("repo.create after a failed import returned error %q, want success", resp.Error)
	}
}

// TestRepoImportStopsAtTheTimeLimit checks that an import over NATS from a
// remote that accepts the connection and then stalls stops at
// remote_fetch.timeout with an error response saying so, leaves nothing
// behind, and lets the admin subscriber go on to the next request.
func TestRepoImportStopsAtTheTimeLimit(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "2s")
	h := newAdminHarness(t)
	admin, adminCert := h.certificate(t, "user:certadmin", "role:admin")
	clientKey := test.WriteClientKey(t, h.server.cfg.SSH.ClientKeyPath)
	srv := test.ServeStallingGitOverSSH(t, clientKey)

	start := time.Now()
	resp := h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{
		"repository": "stalled",
		"remote":     "ssh://git@" + srv.Addr + "/x.git",
		"mirror":     true,
	})
	if resp.OK {
		t.Fatal("repo.create from a stalled remote succeeded, want an error")
	}
	if want := "import timed out after 2s"; resp.Error != want {
		t.Errorf("error = %q, want %q", resp.Error, want)
	}
	if elapsed := time.Since(start); elapsed < 2*time.Second {
		t.Errorf("import stopped after %s, before the 2s limit", elapsed)
	}
	if srv.Connections() == 0 {
		t.Fatal("the import did not reach the remote, so the test proves nothing")
	}
	if _, err := h.be.Repository(h.ctx, "stalled"); err == nil {
		t.Error("stopped import left a repository behind")
	}
	if _, err := os.Stat(filepath.Join(h.server.cfg.DataPath, "repos", "stalled.git")); !os.IsNotExist(err) {
		t.Errorf("repository directory after a stopped import: %v, want it absent", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for srv.Open() != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if n := srv.Open(); n != 0 {
		t.Errorf("%d connections to the stalled remote still open, want none", n)
	}

	// The subscriber still serves the next request.
	resp = h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{
		"repository": "after",
	})
	if !resp.OK {
		t.Fatalf("repo.create after a stopped import returned error %q, want success", resp.Error)
	}
}

// TestRepoImportRefusesInternalAddress checks that an import over NATS from
// a remote on a loopback address is refused before anything connects to it,
// although the request comes from a server admin.
func TestRepoImportRefusesInternalAddress(t *testing.T) {
	h := newAdminHarness(t)
	admin, adminCert := h.certificate(t, "user:certadmin", "role:admin")
	remote, requests := serveSourceRepository(t)

	resp := h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{
		"repository": "imported",
		"remote":     remote,
	})
	if resp.OK {
		t.Fatal("repo.create with a loopback remote succeeded, want it refused")
	}
	if want := "remote must be a network URL"; !strings.HasPrefix(resp.Error, want) {
		t.Errorf("error = %q, want it to start with %q", resp.Error, want)
	}
	if n := requests(); n != 0 {
		t.Errorf("refused import made %d requests to the remote, want 0", n)
	}
	if _, err := h.be.Repository(h.ctx, "imported"); err == nil {
		t.Error("refused import left a repository behind")
	}
}

// serveSourceRepository serves a one-commit repository over Git's smart HTTP
// protocol on the loopback address and returns its URL and a function that
// counts the requests made to it.
func serveSourceRepository(t *testing.T) (string, func() int64) {
	t.Helper()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	root := t.TempDir()
	work := filepath.Join(t.TempDir(), "source")
	env := append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Source", "GIT_AUTHOR_EMAIL=source@example.com",
		"GIT_COMMITTER_NAME=Source", "GIT_COMMITTER_EMAIL=source@example.com",
	)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gitPath, args...) //nolint:noctx
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}

	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	run(work, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("# Source\n"), 0o644); err != nil { //nolint:gosec
		t.Fatal(err)
	}
	run(work, "add", "README.md")
	run(work, "commit", "-m", "first")
	run(root, "clone", "--bare", work, "source.git")

	var requests atomic.Int64
	backend := &cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/source.git", requests.Load
}

// Over NATS, an admin's create, import and rename refuse a name that would
// place a repository inside another repository's directory, or whose cleanup
// does not settle, and store nothing.
func TestRepoNamesThatNestOrDoNotSettleAreRefused(t *testing.T) {
	h := newAdminHarness(t)
	admin, adminCert := h.certificate(t, "user:certadmin", "role:admin")
	for _, name := range []string{"shared", "mine"} {
		if resp := h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{"repository": name}); !resp.OK {
			t.Fatalf("repo.create %s returned error %q, want success", name, resp.Error)
		}
	}
	sharedDir := filepath.Join(h.server.cfg.DataPath, "repos", "shared.git")
	tree := func() string {
		var paths []string
		if err := filepath.WalkDir(sharedDir, func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(sharedDir, p)
			paths = append(paths, rel)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return strings.Join(paths, "\n")
	}
	before := tree()

	for _, name := range []string{"shared.git/refs/heads/x", "shared.git/hooks", "x.git.git", "x.git.git.git"} {
		for _, req := range []struct {
			action  string
			payload map[string]interface{}
		}{
			{messages.ActionRepoCreate, map[string]interface{}{"repository": name}},
			{messages.ActionRepoCreate, map[string]interface{}{"repository": name, "remote": "https://example.invalid/x.git"}},
			{messages.ActionRepoRename, map[string]interface{}{"repository": "mine", "newName": name}},
		} {
			if resp := h.request(t, admin, adminCert, req.action, req.payload); resp.OK {
				t.Errorf("%s %v succeeded, want the name refused", req.action, req.payload)
			}
		}
	}

	if after := tree(); after != before {
		t.Errorf("shared's directory changed:\n%s\nwant:\n%s", after, before)
	}
	var names []string
	if err := h.dbx.SelectContext(h.ctx, &names, "SELECT name FROM repos ORDER BY name;"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names, " "); got != "mine shared" {
		t.Errorf("stored repositories = %q, want %q", got, "mine shared")
	}
}

// Over NATS, branch, tag and rename requests clean the repository name up
// once: the transport form names the repository, and a name whose cleanup
// does not settle names none.
func TestRepoRequestsCleanTheNameUpOnce(t *testing.T) {
	h := newAdminHarness(t)
	admin, adminCert := h.certificate(t, "user:certadmin", "role:admin")
	if resp := h.request(t, admin, adminCert, messages.ActionRepoCreate, map[string]interface{}{"repository": "notes"}); !resp.OK {
		t.Fatalf("repo.create notes returned error %q", resp.Error)
	}
	test.CommitToBareRepository(t, filepath.Join(h.server.cfg.DataPath, "repos", "notes.git"), "README.md", "Notes")

	for _, action := range []string{messages.ActionRepoBranch, messages.ActionRepoTag} {
		for _, name := range []string{"notes", "notes.git", "/notes.git"} {
			if resp := h.request(t, admin, adminCert, action, map[string]interface{}{"repository": name, "operation": "list"}); !resp.OK {
				t.Errorf("%s list %s: error %q, want the list", action, name, resp.Error)
			}
		}
		for _, name := range []string{"notes.git.git", "notes.git.git.git", "notes/.git/.git"} {
			if resp := h.request(t, admin, adminCert, action, map[string]interface{}{"repository": name, "operation": "list"}); resp.OK {
				t.Errorf("%s list %s succeeded, want no repository found", action, name)
			}
		}
	}
	for _, name := range []string{"notes.git.git", "notes.git.git.git"} {
		if resp := h.request(t, admin, adminCert, messages.ActionRepoRename, map[string]interface{}{"repository": name, "newName": "elsewhere"}); resp.OK {
			t.Errorf("repo.rename %s succeeded, want no repository found", name)
		}
	}
	if _, err := h.be.Repository(h.ctx, "notes"); err != nil {
		t.Errorf("notes after the refused renames: %v", err)
	}
	if _, err := h.be.Repository(h.ctx, "elsewhere"); err == nil {
		t.Error("a repository named elsewhere exists")
	}
}
