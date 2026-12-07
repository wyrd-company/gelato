package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/keygen"
	"github.com/gorilla/mux"
	"github.com/matryer/is"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/git"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test/testdb"
	"golang.org/x/crypto/ssh"
	_ "modernc.org/sqlite"
)

// newLFSTestContext returns a context wired with a config and a migrated
// backend, plus the backend and datastore so tests can create users,
// repositories and locks. The database is SQLite unless the environment
// selects PostgreSQL; see testdb.Open.
func newLFSTestContext(t *testing.T) (context.Context, *backend.Backend, store.Store) {
	t.Helper()
	is := is.New(t)
	ctx := context.Background()

	dp := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataPath = dp
	is.NoErr(cfg.ParseEnv())
	cfg.LFS.Enabled = true

	ctx = config.WithContext(ctx, cfg)
	dbx := testdb.Open(ctx, t, cfg)

	is.NoErr(migrate.Migrate(ctx, dbx))
	ctx = db.WithContext(ctx, dbx)
	datastore := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, datastore)
	be := backend.New(ctx, cfg, dbx, datastore)
	ctx = backend.WithContext(ctx, be)

	return ctx, be, datastore
}

// lockFixture is two users who each own one private repository, with a lock
// held by the first user in the first repository.
type lockFixture struct {
	owner, other         proto.User
	ownerRepo, otherRepo proto.Repository
	lockID               int64
}

func newLockFixture(ctx context.Context, t *testing.T, be *backend.Backend, datastore store.Store) lockFixture {
	t.Helper()
	is := is.New(t)
	dbx := db.FromContext(ctx)

	var f lockFixture
	var err error
	f.owner, err = be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	f.ownerRepo, err = be.CreateRepository(ctx, "owner-repo", f.owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	is.NoErr(datastore.CreateLFSLockForUser(ctx, dbx, f.ownerRepo.ID(), f.owner.ID(), "assets/owner-only.bin", "refs/heads/main"))
	lock, err := datastore.GetLFSLockForPath(ctx, dbx, f.ownerRepo.ID(), "assets/owner-only.bin")
	is.NoErr(err)
	f.lockID = lock.ID

	f.other, err = be.CreateUser(ctx, "other", proto.UserOptions{})
	is.NoErr(err)
	f.otherRepo, err = be.CreateRepository(ctx, "other-repo", f.other, proto.RepositoryOptions{Private: true})
	is.NoErr(err)

	return f
}

// lockRequest builds a request for an LFS lock handler as withAccess leaves
// it: the user and repository are in the context.
func lockRequest(ctx context.Context, user proto.User, repo proto.Repository, method, target, body string) *http.Request {
	ctx = proto.WithUserContext(ctx, user)
	ctx = proto.WithRepositoryContext(ctx, repo)
	req := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	req.Header.Set("Accept", lfs.MediaType)
	req.Header.Set("Content-Type", lfs.MediaType)
	return req
}

// TestLFSLockByIDIsScopedToRepository checks that the store finds a lock by
// ID only within the repository it is asked about.
func TestLFSLockByIDIsScopedToRepository(t *testing.T) {
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)
	dbx := db.FromContext(ctx)
	f := newLockFixture(ctx, t, be, datastore)

	_, err := datastore.GetLFSLockByID(ctx, dbx, f.otherRepo.ID(), f.lockID)
	if err == nil {
		t.Fatal("found a lock by ID through a repository it does not belong to")
	}
	is.True(errors.Is(err, db.ErrRecordNotFound))

	got, err := datastore.GetLFSLockByID(ctx, dbx, f.ownerRepo.ID(), f.lockID)
	is.NoErr(err)
	is.Equal(got.Path, "assets/owner-only.bin")
}

// TestLFSLocksGetByIDIsScopedToRepository checks the lock list endpoint's id
// query: a lock ID from another repository reads as not found, and the
// repository's own lock is still returned.
func TestLFSLocksGetByIDIsScopedToRepository(t *testing.T) {
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)
	f := newLockFixture(ctx, t, be, datastore)
	id := strconv.FormatInt(f.lockID, 10)

	w := httptest.NewRecorder()
	serviceLfsLocks(w, lockRequest(ctx, f.other, f.otherRepo, http.MethodGet, "/other-repo.git/info/lfs/locks?id="+id, ""))
	is.Equal(w.Code, http.StatusNotFound)
	for _, s := range []string{"owner-only.bin", `"owner"`} {
		if strings.Contains(w.Body.String(), s) {
			t.Errorf("response through other-repo contains %s: %s", s, w.Body.String())
		}
	}

	w = httptest.NewRecorder()
	serviceLfsLocks(w, lockRequest(ctx, f.owner, f.ownerRepo, http.MethodGet, "/owner-repo.git/info/lfs/locks?id="+id, ""))
	is.Equal(w.Code, http.StatusOK)
	var resp lfs.LockListResponse
	is.NoErr(json.NewDecoder(w.Body).Decode(&resp))
	is.Equal(len(resp.Locks), 1)
	is.Equal(resp.Locks[0].Path, "assets/owner-only.bin")
}

// TestLFSUnlockIsScopedToRepository checks the unlock endpoint: a lock ID
// from another repository reads as not found, with or without force, and
// the lock stays in place.
func TestLFSUnlockIsScopedToRepository(t *testing.T) {
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)
	dbx := db.FromContext(ctx)
	f := newLockFixture(ctx, t, be, datastore)
	id := strconv.FormatInt(f.lockID, 10)

	admin, err := be.CreateUser(ctx, "server-admin", proto.UserOptions{Admin: true})
	is.NoErr(err)

	for _, tc := range []struct {
		name string
		user proto.User
		body string
	}{
		{"other user", f.other, `{"force":false}`},
		{"server admin with force", admin, `{"force":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := lockRequest(ctx, tc.user, f.otherRepo, http.MethodPost, "/other-repo.git/info/lfs/locks/"+id+"/unlock", tc.body)
			req = mux.SetURLVars(req, map[string]string{"lock_id": id})
			w := httptest.NewRecorder()
			serviceLfsLocksDelete(w, req)

			// A missing lock_id would also give an error status, so pin the
			// status the lookup gives.
			if w.Code != http.StatusNotFound {
				t.Errorf("got status %d, want 404: %s", w.Code, w.Body.String())
			}
			for _, s := range []string{"owner-only.bin", `"owner"`} {
				if strings.Contains(w.Body.String(), s) {
					t.Errorf("response through other-repo contains %s: %s", s, w.Body.String())
				}
			}
		})
	}

	still, err := datastore.GetLFSLockByID(ctx, dbx, f.ownerRepo.ID(), f.lockID)
	is.NoErr(err)
	is.Equal(still.Path, "assets/owner-only.bin")
}

// serviceNames are the values of the service query parameter that select a
// Git service in withAccess. None of them changes how an LFS route is
// authorized.
var serviceNames = []string{"git-upload-pack", "git-receive-pack", "git-upload-archive"}

// lfsTestRouter builds the real Git router, so requests pass through
// withParams and withAccess before they reach a handler.
func lfsTestRouter(ctx context.Context) *mux.Router {
	router := mux.NewRouter()
	GitController(ctx, router)
	return router
}

// withServiceNames returns target alone and with each service name added as
// a query parameter.
func withServiceNames(target string) []string {
	targets := []string{target}
	for _, service := range serviceNames {
		targets = append(targets, target+"?service="+service)
	}
	return targets
}

// basicUpload sends a basic-transfer upload of body for oid to repo, with
// the given Authorization header when it is not empty.
func basicUpload(ctx context.Context, router http.Handler, target, authorization, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPut, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// lockCreate asks to lock path in the repository at target.
func lockCreate(ctx context.Context, router http.Handler, target, authorization, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, target,
		strings.NewReader(`{"path":"`+path+`","ref":{"name":"refs/heads/main"}}`))
	req.Header.Set("Content-Type", lfs.MediaType)
	req.Header.Set("Accept", lfs.MediaType)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// assertNoObject checks that oid is neither in the repository's LFS storage
// nor in the database.
func assertNoObject(ctx context.Context, t *testing.T, repo proto.Repository, oid string) {
	t.Helper()
	cfg := config.FromContext(ctx)
	objPath := filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID(), 10),
		"objects", oid[0:2], oid[2:4], oid)
	if _, err := os.Stat(objPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("object stored at %s: %v", objPath, err)
	}
	datastore := store.FromContext(ctx)
	if _, err := datastore.GetLFSObjectByOid(ctx, db.FromContext(ctx), repo.ID(), oid); err == nil {
		t.Error("object recorded in the database")
	}
}

// TestLFSUploadIsAuthorizedByRoute checks that an anonymous caller, who can
// only read the public repository, cannot upload to it, whatever service
// query parameter the request carries.
func TestLFSUploadIsAuthorizedByRoute(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)

	router := lfsTestRouter(ctx)
	oid := strings.Repeat("a", 64)
	for _, target := range withServiceNames("/shared-name.git/info/lfs/objects/basic/" + oid) {
		w := basicUpload(ctx, router, target, "", "payload")
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: got status %d, want 403: %s", target, w.Code, w.Body.String())
		}
	}

	// The handler writes the body before it checks the size, so an error
	// status alone does not show that nothing was stored.
	assertNoObject(ctx, t, repo, oid)
}

// TestLFSLockCreateIsAuthorizedByRoute checks that a user who can only read
// the repository cannot take a lock in it, whatever service query parameter
// the request carries.
func TestLFSLockCreateIsAuthorizedByRoute(t *testing.T) {
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)
	dbx := db.FromContext(ctx)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	reader, err := be.CreateUser(ctx, "reader", proto.UserOptions{})
	is.NoErr(err)
	token, err := be.CreateAccessToken(ctx, reader, "test", time.Time{})
	is.NoErr(err)

	router := lfsTestRouter(ctx)
	for _, target := range withServiceNames("/shared-name.git/info/lfs/locks") {
		w := lockCreate(ctx, router, target, "token "+token, "assets/reader.bin")
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: got status %d, want 403: %s", target, w.Code, w.Body.String())
		}
	}

	if _, err := datastore.GetLFSLockForPath(ctx, dbx, repo.ID(), "assets/reader.bin"); err == nil {
		t.Error("lock created for a user with read access")
	}
}

// lfsRequest sends a request to the router with the given Authorization
// header when it is not empty.
func lfsRequest(ctx context.Context, router http.Handler, method, target, authorization, contentType, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	req.Header.Set("Accept", lfs.MediaType)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if method == http.MethodPut {
		req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// TestLFSDisabledAnswersNotFoundOnEveryRoute checks that with LFS turned off
// every LFS route answers not found and changes nothing, whatever service
// query parameter the request carries: batch (download and upload), basic
// download, upload and verify, and the lock list, create, verify and unlock
// routes. With LFS on, the same requests succeed.
func TestLFSDisabledAnswersNotFoundOnEveryRoute(t *testing.T) {
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)
	dbx := db.FromContext(ctx)
	cfg := config.FromContext(ctx)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	token, err := be.CreateAccessToken(ctx, owner, "test", time.Time{})
	is.NoErr(err)

	// A stored object and a held lock for the routes that read or remove one.
	stored := strings.Repeat("e", 64)
	putAtObjectPath(ctx, t, repo, stored)
	is.NoErr(datastore.CreateLFSObject(ctx, dbx, repo.ID(), stored, int64(len("payload"))))
	is.NoErr(datastore.CreateLFSLockForUser(ctx, dbx, repo.ID(), owner.ID(), "assets/held.bin", "refs/heads/main"))
	held, err := datastore.GetLFSLockForPath(ctx, dbx, repo.ID(), "assets/held.bin")
	is.NoErr(err)
	uploaded := oidOf("payload")

	batch := func(op string) string {
		body, err := json.Marshal(lfs.BatchRequest{
			Operation: op,
			Objects:   []lfs.Pointer{{Oid: stored, Size: int64(len("payload"))}},
		})
		is.NoErr(err)
		return string(body)
	}
	base := "/shared-name.git/info/lfs/"
	routes := []struct {
		name, method, path, contentType, body string
		// status is the answer with LFS on.
		status int
	}{
		{"batch download", http.MethodPost, base + "objects/batch", lfs.MediaType, batch(lfs.OperationDownload), http.StatusOK},
		{"batch upload", http.MethodPost, base + "objects/batch", lfs.MediaType, batch(lfs.OperationUpload), http.StatusOK},
		{"basic download", http.MethodGet, base + "objects/basic/" + stored, "", "", http.StatusOK},
		{"basic upload", http.MethodPut, base + "objects/basic/" + uploaded, "application/octet-stream", "payload", http.StatusOK},
		{"basic verify", http.MethodPost, base + "objects/basic/verify", lfs.MediaType, `{"oid":"` + stored + `","size":7}`, http.StatusOK},
		{"lock list", http.MethodGet, base + "locks", "", "", http.StatusOK},
		{"lock create", http.MethodPost, base + "locks", lfs.MediaType, `{"path":"assets/new.bin","ref":{"name":"refs/heads/main"}}`, http.StatusCreated},
		{"lock verify", http.MethodPost, base + "locks/verify", lfs.MediaType, `{"ref":{"name":"refs/heads/main"}}`, http.StatusOK},
		{"unlock", http.MethodPost, base + "locks/" + strconv.FormatInt(held.ID, 10) + "/unlock", lfs.MediaType, `{}`, http.StatusOK},
	}

	router := lfsTestRouter(ctx)
	cfg.LFS.Enabled = false
	for _, route := range routes {
		for _, target := range withServiceNames(route.path) {
			w := lfsRequest(ctx, router, route.method, target, "token "+token, route.contentType, route.body)
			if w.Code != http.StatusNotFound {
				t.Errorf("%s %s: got status %d, want 404 with LFS disabled: %s", route.name, target, w.Code, w.Body.String())
			}
		}
	}
	assertNoObject(ctx, t, repo, uploaded)
	if _, err := datastore.GetLFSLockForPath(ctx, dbx, repo.ID(), "assets/new.bin"); err == nil {
		t.Error("lock created with LFS disabled")
	}
	if _, err := datastore.GetLFSLockForPath(ctx, dbx, repo.ID(), "assets/held.bin"); err != nil {
		t.Errorf("lock removed with LFS disabled: %v", err)
	}

	// The not found answers come from LFS being off: with it on, each
	// request succeeds.
	cfg.LFS.Enabled = true
	for _, route := range routes {
		w := lfsRequest(ctx, router, route.method, route.path, "token "+token, route.contentType, route.body)
		if w.Code != route.status {
			t.Errorf("%s with LFS enabled: got status %d, want %d: %s", route.name, w.Code, route.status, w.Body.String())
		}
	}
}

// TestLFSCertificateTokenIsAuthorizedByRoute checks the LFS token that SSH
// git-lfs-authenticate issues to a certificate identity. HTTP finds no
// database user for it, so the request is anonymous, and an anonymous
// caller cannot upload to a public repository whatever service query
// parameter the request carries.
func TestLFSCertificateTokenIsAuthorizedByRoute(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)
	cfg := config.FromContext(ctx)
	// The server signs and checks LFS tokens with its SSH host key, which
	// must exist on disk for both to use the same key.
	cfg.SSH.KeyPath = filepath.Join(t.TempDir(), "host_ed25519")
	_, err := keygen.New(cfg.SSH.KeyPath, keygen.WithKeyType(keygen.Ed25519), keygen.WithWrite())
	is.NoErr(err)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)

	identity := certauth.NewIdentity(&ssh.Certificate{
		KeyId:           "certwriter",
		ValidPrincipals: []string{"user:certwriter", "repo:shared-name:write"},
	})
	var out bytes.Buffer
	authCtx := proto.WithRepositoryContext(proto.WithUserContext(ctx, identity), repo)
	is.NoErr(git.LFSAuthenticate(authCtx, git.ServiceCommand{
		Args:   []string{"shared-name", "upload"},
		Stdout: &out,
	}))
	var auth lfs.AuthenticateResponse
	is.NoErr(json.NewDecoder(&out).Decode(&auth))
	authorization := auth.Header["Authorization"]
	is.True(strings.HasPrefix(authorization, "Bearer "))

	// The token is valid, and names no database user.
	probe := httptest.NewRequestWithContext(proto.WithRepositoryContext(ctx, repo), http.MethodGet, "/", nil)
	probe.Header.Set("Authorization", authorization)
	user, err := authenticate(probe, repo.Name())
	is.True(user == nil)
	is.True(errors.Is(err, proto.ErrUserNotFound))

	// Line breaks in the signature make the bearer token malformed.
	signatureStart := strings.LastIndexByte(authorization, '.') + 1
	for _, lineBreak := range []struct{ name, value string }{
		{"carriage return", "\r"},
		{"line feed", "\n"},
	} {
		t.Run(lineBreak.name+" in bearer token", func(t *testing.T) {
			req := probe.Clone(probe.Context())
			req.Header.Set("Authorization", authorization[:signatureStart]+lineBreak.value+authorization[signatureStart:])
			if _, err := authenticate(req, repo.Name()); !errors.Is(err, ErrInvalidToken) {
				t.Errorf("authenticate returned %v, want %v", err, ErrInvalidToken)
			}
		})
	}

	router := lfsTestRouter(ctx)
	oid := strings.Repeat("c", 64)
	for _, target := range withServiceNames("/shared-name.git/info/lfs/objects/basic/" + oid) {
		w := basicUpload(ctx, router, target, authorization, "payload")
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: got status %d, want 403: %s", target, w.Code, w.Body.String())
		}
	}
	assertNoObject(ctx, t, repo, oid)
}

// TestLFSWritersCanUploadAndLock checks that a user with write access can
// still upload an object and take a lock, with or without a service query
// parameter.
func TestLFSWritersCanUploadAndLock(t *testing.T) {
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)
	dbx := db.FromContext(ctx)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	token, err := be.CreateAccessToken(ctx, owner, "test", time.Time{})
	is.NoErr(err)

	router := lfsTestRouter(ctx)
	for i, target := range withServiceNames("/shared-name.git/info/lfs/objects/basic/") {
		content := "payload " + strconv.Itoa(i)
		oid := oidOf(content)
		target = strings.Replace(target, "/basic/", "/basic/"+oid, 1)
		w := basicUpload(ctx, router, target, "token "+token, content)
		if w.Code != http.StatusOK {
			t.Errorf("upload %s: got status %d, want 200: %s", target, w.Code, w.Body.String())
			continue
		}
		obj, err := datastore.GetLFSObjectByOid(ctx, dbx, repo.ID(), oid)
		is.NoErr(err)
		is.Equal(obj.Oid, oid)
	}

	for i, target := range withServiceNames("/shared-name.git/info/lfs/locks") {
		path := "assets/" + strconv.Itoa(i) + ".bin"
		w := lockCreate(ctx, router, target, "token "+token, path)
		if w.Code != http.StatusCreated {
			t.Errorf("lock %s: got status %d, want 201: %s", target, w.Code, w.Body.String())
			continue
		}
		got, err := datastore.GetLFSLockForPath(ctx, dbx, repo.ID(), path)
		is.NoErr(err)
		is.Equal(got.Path, path)
	}
}

// malformedOidPairs pairs object IDs that are not a SHA-256 hex digest: the
// first names a path where the test puts a file, the second names a path
// with no file.
var malformedOidPairs = []struct{ present, absent string }{
	{strings.Repeat("A", 64), strings.Repeat("B", 64)},
	{"../../present", "../../absent"},
}

// putAtObjectPath writes a file where the repository's LFS storage would
// keep oid, resolving the name the way storage did before it checked names.
func putAtObjectPath(ctx context.Context, t *testing.T, repo proto.Repository, oid string) {
	t.Helper()
	cfg := config.FromContext(ctx)
	root := filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID(), 10))
	p := filepath.Join(root, "objects", lfs.Pointer{Oid: oid}.RelativePath())
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLFSBatchDownloadRefusesMalformedOids checks that a batch download
// answers a malformed object ID with 422 "invalid object", whether or not a
// file exists at the path the ID would name.
func TestLFSBatchDownloadRefusesMalformedOids(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	token, err := be.CreateAccessToken(ctx, owner, "test", time.Time{})
	is.NoErr(err)
	router := lfsTestRouter(ctx)

	batch := func(oid string) *lfs.ObjectError {
		t.Helper()
		body, err := json.Marshal(lfs.BatchRequest{
			Operation: lfs.OperationDownload,
			Objects:   []lfs.Pointer{{Oid: oid, Size: int64(len("payload"))}},
		})
		is.NoErr(err)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/shared-name.git/info/lfs/objects/batch", bytes.NewReader(body))
		req.Header.Set("Accept", lfs.MediaType)
		req.Header.Set("Content-Type", lfs.MediaType)
		req.Header.Set("Authorization", "token "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		is.Equal(w.Code, http.StatusOK)
		var resp lfs.BatchResponse
		is.NoErr(json.NewDecoder(w.Body).Decode(&resp))
		is.Equal(len(resp.Objects), 1)
		return resp.Objects[0].Error
	}

	for _, pair := range malformedOidPairs {
		putAtObjectPath(ctx, t, repo, pair.present)
		for _, oid := range []string{pair.present, pair.absent} {
			got := batch(oid)
			if got == nil || got.Code != http.StatusUnprocessableEntity || got.Message != "invalid object" {
				t.Errorf("oid %q: got object error %+v, want 422 invalid object", oid, got)
			}
		}
	}
}

// TestLFSBasicVerifyRefusesMalformedOids checks that basic verify answers a
// malformed object ID with 422 "invalid object", whether or not a file
// exists at the path the ID would name.
func TestLFSBasicVerifyRefusesMalformedOids(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	token, err := be.CreateAccessToken(ctx, owner, "test", time.Time{})
	is.NoErr(err)
	router := lfsTestRouter(ctx)

	for _, pair := range malformedOidPairs {
		putAtObjectPath(ctx, t, repo, pair.present)
		for _, oid := range []string{pair.present, pair.absent} {
			body, err := json.Marshal(lfs.Pointer{Oid: oid, Size: int64(len("payload"))})
			is.NoErr(err)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/shared-name.git/info/lfs/objects/basic/verify", bytes.NewReader(body))
			req.Header.Set("Accept", lfs.MediaType)
			req.Header.Set("Content-Type", lfs.MediaType)
			req.Header.Set("Authorization", "token "+token)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "invalid object") {
				t.Errorf("oid %q: got %d %s, want 422 invalid object", oid, w.Code, w.Body.String())
			}
		}
	}
}

// TestLFSWriteHandlersCheckAccessThemselves calls the basic upload and lock
// create handlers directly, without withAccess, for a user with read access:
// each refuses with 403 and stores nothing.
func TestLFSWriteHandlersCheckAccessThemselves(t *testing.T) {
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)
	dbx := db.FromContext(ctx)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	reader, err := be.CreateUser(ctx, "reader", proto.UserOptions{})
	is.NoErr(err)

	readerCtx := access.WithContext(ctx, access.ReadOnlyAccess)
	oid := strings.Repeat("d", 64)

	req := lockRequest(readerCtx, reader, repo, http.MethodPut, "/shared-name.git/info/lfs/objects/basic/"+oid, "payload")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Length", strconv.Itoa(len("payload")))
	req = mux.SetURLVars(req, map[string]string{"repo": "shared-name", "oid": oid})
	w := httptest.NewRecorder()
	serviceLfsBasicUpload(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("basic upload: got status %d, want 403: %s", w.Code, w.Body.String())
	}
	assertNoObject(ctx, t, repo, oid)

	req = lockRequest(readerCtx, reader, repo, http.MethodPost, "/shared-name.git/info/lfs/locks",
		`{"path":"assets/reader.bin","ref":{"name":"refs/heads/main"}}`)
	w = httptest.NewRecorder()
	serviceLfsLocksCreate(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("lock create: got status %d, want 403: %s", w.Code, w.Body.String())
	}
	if _, err := datastore.GetLFSLockForPath(ctx, dbx, repo.ID(), "assets/reader.bin"); err == nil {
		t.Error("lock created for a user with read access")
	}
}

// TestLFSBatchDownloadServesOnlyRecordedObjects checks a file stored with no
// record, as an upload that did not finish can leave: a batch download by a
// user with read access answers not found for it whatever size the user
// names, records nothing, and basic download does not serve it.
func TestLFSBatchDownloadServesOnlyRecordedObjects(t *testing.T) {
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)
	dbx := db.FromContext(ctx)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	reader, err := be.CreateUser(ctx, "reader", proto.UserOptions{})
	is.NoErr(err)
	token, err := be.CreateAccessToken(ctx, reader, "test", time.Time{})
	is.NoErr(err)

	oid := strings.Repeat("f", 64)
	putAtObjectPath(ctx, t, repo, oid)
	router := lfsTestRouter(ctx)

	for _, size := range []int64{0, int64(len("payload")), 999} {
		body, err := json.Marshal(lfs.BatchRequest{
			Operation: lfs.OperationDownload,
			Objects:   []lfs.Pointer{{Oid: oid, Size: size}},
		})
		is.NoErr(err)
		w := lfsRequest(ctx, router, http.MethodPost, "/shared-name.git/info/lfs/objects/batch", "token "+token, lfs.MediaType, string(body))
		is.Equal(w.Code, http.StatusOK)
		var resp lfs.BatchResponse
		is.NoErr(json.NewDecoder(w.Body).Decode(&resp))
		is.Equal(len(resp.Objects), 1)
		if got := resp.Objects[0]; got.Error == nil || got.Error.Code != http.StatusNotFound || len(got.Actions) != 0 {
			t.Errorf("size %d: got actions %v and error %+v, want 404 object not found", size, got.Actions, got.Error)
		}
	}
	if obj, err := datastore.GetLFSObjectByOid(ctx, dbx, repo.ID(), oid); err == nil {
		t.Errorf("a reader's batch recorded the object with size %d", obj.Size)
	}

	w := lfsRequest(ctx, router, http.MethodGet, "/shared-name.git/info/lfs/objects/basic/"+oid, "token "+token, "", "")
	if w.Code != http.StatusNotFound {
		t.Errorf("basic download: got status %d, want 404: %s", w.Code, w.Body.String())
	}
}

// trackingBody records whether anything read a request body.
type trackingBody struct {
	r    io.Reader
	read bool
}

func (b *trackingBody) Read(p []byte) (int, error) {
	b.read = true
	return b.r.Read(p)
}

// TestRequestBodyIsNotReadBeforeAccessCheck checks that a request the access
// check refuses never has its body read, whatever its content type: the Git
// service name comes from the query string only.
func TestRequestBodyIsNotReadBeforeAccessCheck(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	_, err = be.CreateRepository(ctx, "private", owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	router := lfsTestRouter(ctx)

	targets := []struct{ method, path string }{
		{http.MethodPost, "/private.git/info/lfs/objects/batch"},
		{http.MethodPut, "/private.git/info/lfs/objects/basic/" + strings.Repeat("a", 64)},
		{http.MethodPost, "/private.git/info/lfs/objects/basic/verify"},
		{http.MethodPost, "/private.git/info/lfs/locks"},
		{http.MethodPost, "/private.git/info/lfs/locks/verify"},
		{http.MethodPost, "/private.git/info/lfs/locks/1/unlock"},
	}
	bodies := []struct{ contentType, body string }{
		{"application/x-www-form-urlencoded", "service=git-upload-pack"},
		{"multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data; name=\"service\"\r\n\r\ngit-upload-pack\r\n--b--\r\n"},
	}
	for _, target := range targets {
		for _, b := range bodies {
			body := &trackingBody{r: strings.NewReader(b.body)}
			req := httptest.NewRequestWithContext(ctx, target.method, target.path, body)
			req.Header.Set("Content-Type", b.contentType)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
				t.Errorf("%s %s (%s): got status %d, want a refusal (401 or 403)", target.method, target.path, b.contentType, w.Code)
			}
			if body.read {
				t.Errorf("%s %s (%s): body read before the access check", target.method, target.path, b.contentType)
			}
		}
	}
}

// oidOf returns the object ID of content: its SHA-256 digest in hex.
func oidOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// failingReader returns its content, then an error instead of EOF, as a body
// does when the connection drops partway through an upload.
type failingReader struct{ r io.Reader }

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if errors.Is(err, io.EOF) {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

// TestLFSBasicUploadStoresOnlyMatchingContent checks that a basic upload is
// stored only when the bytes received hash to the object ID and, when the
// request gives a Content-Length, there are that many. Anything else answers
// 422 and leaves nothing stored, recorded or staged. The recorded size is
// the number of bytes received.
func TestLFSBasicUploadStoresOnlyMatchingContent(t *testing.T) {
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)
	dbx := db.FromContext(ctx)
	cfg := config.FromContext(ctx)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	token, err := be.CreateAccessToken(ctx, owner, "test", time.Time{})
	is.NoErr(err)
	router := lfsTestRouter(ctx)
	incomplete := filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID(), 10), "incomplete")

	// upload sends body for oid with the given Content-Length (-1: none).
	upload := func(oid string, body io.Reader, contentLength int64) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPut, "/shared-name.git/info/lfs/objects/basic/"+oid, body)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Authorization", "token "+token)
		req.ContentLength = contentLength
		if contentLength >= 0 {
			req.Header.Set("Content-Length", strconv.FormatInt(contentLength, 10))
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	assertNothingStaged := func(what string) {
		t.Helper()
		entries, err := os.ReadDir(incomplete)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		for _, e := range entries {
			t.Errorf("%s: incomplete upload left behind: %s", what, e.Name())
		}
	}

	content := "lfs object content"
	oid := oidOf(content)
	refused := []struct {
		name          string
		body          io.Reader
		contentLength int64
	}{
		{"other content", strings.NewReader("other content"), int64(len("other content"))},
		{"other content without a length", strings.NewReader("other content"), -1},
		{"content cut short", strings.NewReader(content[:5]), int64(len(content))},
		{"length larger than the content", strings.NewReader(content), int64(len(content) + 1)},
		{"length smaller than the content", strings.NewReader(content), int64(len(content) - 1)},
		{"body that fails partway", &failingReader{strings.NewReader(content)}, int64(len(content))},
	}
	for _, c := range refused {
		w := upload(oid, c.body, c.contentLength)
		if w.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: got status %d, want 422: %s", c.name, w.Code, w.Body.String())
		}
		assertNoObject(ctx, t, repo, oid)
		assertNothingStaged(c.name)
	}

	// Matching content is stored and recorded with the size received, with or
	// without a Content-Length.
	for i, contentLength := range []int64{int64(len(content)), -1} {
		body := content + strconv.Itoa(i)
		oid := oidOf(body)
		if contentLength >= 0 {
			contentLength = int64(len(body))
		}
		w := upload(oid, strings.NewReader(body), contentLength)
		if w.Code != http.StatusOK {
			t.Errorf("Content-Length %d: got status %d, want 200: %s", contentLength, w.Code, w.Body.String())
			continue
		}
		obj, err := datastore.GetLFSObjectByOid(ctx, dbx, repo.ID(), oid)
		is.NoErr(err)
		is.Equal(obj.Size, int64(len(body)))
		stored, err := os.ReadFile(filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID(), 10),
			"objects", lfs.Pointer{Oid: oid}.RelativePath()))
		is.NoErr(err)
		is.Equal(string(stored), body)
		assertNothingStaged("matching content")
	}
}
