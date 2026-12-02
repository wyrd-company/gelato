package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/keygen"
	"github.com/gorilla/mux"
	"github.com/matryer/is"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
)

// lfsRepoFixture is a public repository with a writer and a reader, each
// with an access token, and the real Git router.
type lfsRepoFixture struct {
	ctx                 context.Context
	store               store.Store
	repo                proto.Repository
	writer, reader      string
	router              http.Handler
	objects, incomplete string
}

func newLFSRepoFixture(t *testing.T) *lfsRepoFixture {
	t.Helper()
	is := is.New(t)
	ctx, be, datastore := newLFSTestContext(t)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "shared-name", owner, proto.RepositoryOptions{})
	is.NoErr(err)
	writer, err := be.CreateAccessToken(ctx, owner, "writer", time.Time{})
	is.NoErr(err)
	readerUser, err := be.CreateUser(ctx, "reader", proto.UserOptions{})
	is.NoErr(err)
	reader, err := be.CreateAccessToken(ctx, readerUser, "reader", time.Time{})
	is.NoErr(err)

	root := filepath.Join(config.FromContext(ctx).DataPath, "lfs", strconv.FormatInt(repo.ID(), 10))
	return &lfsRepoFixture{
		ctx:        ctx,
		store:      datastore,
		repo:       repo,
		writer:     "token " + writer,
		reader:     "token " + reader,
		router:     lfsTestRouter(ctx),
		objects:    filepath.Join(root, "objects"),
		incomplete: filepath.Join(root, "incomplete"),
	}
}

func (f *lfsRepoFixture) objectPath(oid string) string {
	return filepath.Join(f.objects, filepath.FromSlash(lfs.Pointer{Oid: oid}.RelativePath()))
}

// storeFile writes content at the object's name, with no record.
func (f *lfsRepoFixture) storeFile(t *testing.T, oid, content string) {
	t.Helper()
	p := f.objectPath(oid)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *lfsRepoFixture) record(t *testing.T, oid string, size int) {
	t.Helper()
	if err := f.store.CreateLFSObject(f.ctx, db.FromContext(f.ctx), f.repo.ID(), oid, int64(size)); err != nil {
		t.Fatal(err)
	}
}

// assertStored checks that the object is stored with content and recorded
// with its size, and that nothing is left staged.
func (f *lfsRepoFixture) assertStored(t *testing.T, content string) {
	t.Helper()
	oid := oidOf(content)
	if got, err := os.ReadFile(f.objectPath(oid)); err != nil || string(got) != content {
		t.Errorf("stored object = %q, %v; want %q", got, err, content)
	}
	obj, err := f.store.GetLFSObjectByOid(f.ctx, db.FromContext(f.ctx), f.repo.ID(), oid)
	if err != nil || obj.Size != int64(len(content)) {
		t.Errorf("record = %+v, %v; want size %d", obj, err, len(content))
	}
	f.assertNothingStaged(t)
}

func (f *lfsRepoFixture) assertNothingStaged(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(f.incomplete)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("incomplete upload left behind: %s", e.Name())
	}
}

// batch sends a batch request for one object and returns its answer.
func (f *lfsRepoFixture) batch(t *testing.T, authorization, operation, oid string, size int) *lfs.ObjectResponse {
	t.Helper()
	body, err := json.Marshal(lfs.BatchRequest{
		Operation: operation,
		Objects:   []lfs.Pointer{{Oid: oid, Size: int64(size)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := lfsRequest(f.ctx, f.router, http.MethodPost, "/shared-name.git/info/lfs/objects/batch", authorization, lfs.MediaType, string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("batch %s: got status %d: %s", operation, w.Code, w.Body.String())
	}
	var resp lfs.BatchResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil || len(resp.Objects) != 1 {
		t.Fatalf("batch %s: %v, %d objects", operation, err, len(resp.Objects))
	}
	return resp.Objects[0]
}

func (f *lfsRepoFixture) download(authorization, oid string) *httptest.ResponseRecorder {
	return lfsRequest(f.ctx, f.router, http.MethodGet, "/shared-name.git/info/lfs/objects/basic/"+oid, authorization, "", "")
}

func (f *lfsRepoFixture) verify(authorization, oid string, size int) *httptest.ResponseRecorder {
	return lfsRequest(f.ctx, f.router, http.MethodPost, "/shared-name.git/info/lfs/objects/basic/verify", authorization, lfs.MediaType,
		`{"oid":"`+oid+`","size":`+strconv.Itoa(size)+`}`)
}

func (f *lfsRepoFixture) upload(authorization, content string) *httptest.ResponseRecorder {
	return basicUpload(f.ctx, f.router, "/shared-name.git/info/lfs/objects/basic/"+oidOf(content), authorization, content)
}

type failingAuthLookup struct{ store.Store }

func (failingAuthLookup) GetAccessTokenByToken(context.Context, db.Handler, string) (models.AccessToken, error) {
	return models.AccessToken{}, errors.New("database unavailable")
}

func (failingAuthLookup) FindUserByUsername(context.Context, db.Handler, string) (models.User, error) {
	return models.User{}, errors.New("database unavailable")
}

func TestLFSBasicUploadReportsAuthLookupFailure(t *testing.T) {
	f := newLFSRepoFixture(t)
	cfg := config.FromContext(f.ctx)
	cfg.SSH.KeyPath = filepath.Join(t.TempDir(), "host_ed25519")
	if _, err := keygen.New(cfg.SSH.KeyPath, keygen.WithKeyType(keygen.Ed25519), keygen.WithWrite()); err != nil {
		t.Fatal(err)
	}
	owner, err := backend.FromContext(f.ctx).User(f.ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	bearer := mintJWT(f.ctx, t, owner, f.repo.Name())
	token := strings.TrimPrefix(f.writer, "token ")

	be := backend.New(f.ctx, cfg, db.FromContext(f.ctx), failingAuthLookup{f.store})
	f.ctx = backend.WithContext(f.ctx, be)
	f.router = lfsTestRouter(f.ctx)

	const content = "object with an unavailable credential lookup\n"
	for _, tc := range []struct {
		name, header string
	}{
		{"token", f.writer},
		{"Basic with token as username", basicAuth(token, "")},
		{"Basic with token as password", basicAuth("_", token)},
		{"Basic with account username", basicAuth(owner.Username(), token)},
		{"bearer", bearer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.upload(tc.header, content)
			var response lfs.ErrorResponse
			if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
				t.Fatalf("decode LFS error response: %v", err)
			}
			if w.Code != http.StatusInternalServerError || response.Message != "internal server error" {
				t.Errorf("upload: got status %d, message %q; want 500 and a generic error", w.Code, response.Message)
			}
			if w.Header().Get("WWW-Authenticate") != "" || w.Header().Get("LFS-Authenticate") != "" {
				t.Error("upload asked for credentials despite an authentication service failure")
			}
		})
	}
	assertNoObject(f.ctx, t, f.repo, oidOf(content))
	f.assertNothingStaged(t)
}

func TestLFSBasicUploadAccessTokenCredentials(t *testing.T) {
	f := newLFSRepoFixture(t)
	be := backend.FromContext(f.ctx)
	owner, err := be.User(f.ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	expired, err := be.CreateAccessToken(f.ctx, owner, "expired", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	valid := strings.TrimPrefix(f.writer, "token ")

	if w := f.upload(basicAuth("_", valid), "valid access token"); w.Code != http.StatusOK {
		t.Fatalf("valid token as Basic password: got status %d, want 200: %s", w.Code, w.Body.String())
	}
	f.assertStored(t, "valid access token")

	// A rejected credential must not fall back to anonymous write access.
	if err := be.SetAnonAccess(f.ctx, access.ReadWriteAccess); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, header string
	}{
		{"bad Basic token", basicAuth("_", "bad-token")},
		{"expired token header", "token " + expired},
		{"expired Basic username", basicAuth(expired, "")},
		{"expired Basic password", basicAuth("_", expired)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := "denied upload with " + tc.name
			if w := f.upload(tc.header, content); w.Code != http.StatusForbidden {
				t.Errorf("upload: got status %d, want 403: %s", w.Code, w.Body.String())
			}
			assertNoObject(f.ctx, t, f.repo, oidOf(content))
		})
	}

	if err := be.SetAllowKeyless(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	const anonymous = "upload without credentials"
	w := f.upload("", anonymous)
	if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("anonymous upload: got status %d, want 401 with a credential challenge", w.Code)
	}
	assertNoObject(f.ctx, t, f.repo, oidOf(anonymous))
	f.assertNothingStaged(t)
}

// TestLFSBasicUploadRepairsObjects checks objects whose record and stored
// file disagree: a record with no file, a record of another size than the
// stored object (as an older version could make), and a stored file of
// another size than its record. Such an object is not offered, served or
// verified, and a basic upload stores it and corrects its record.
func TestLFSBasicUploadRepairsObjects(t *testing.T) {
	f := newLFSRepoFixture(t)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, data string)
	}{
		{"record with no file", func(t *testing.T, data string) {
			f.record(t, oidOf(data), len(data))
		}},
		{"record of another size", func(t *testing.T, data string) {
			f.record(t, oidOf(data), 999)
			f.storeFile(t, oidOf(data), data)
		}},
		{"file of another size", func(t *testing.T, data string) {
			f.record(t, oidOf(data), len(data))
			f.storeFile(t, oidOf(data), data[:3])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := "object for " + tc.name + "\n"
			oid, size := oidOf(data), len(data)
			tc.setup(t, data)

			if got := f.batch(t, f.reader, lfs.OperationDownload, oid, size); got.Error == nil || got.Error.Code != http.StatusNotFound {
				t.Errorf("download batch: got actions %v and error %+v, want 404", got.Actions, got.Error)
			}
			if w := f.download(f.reader, oid); w.Code != http.StatusNotFound {
				t.Errorf("basic download: got status %d, want 404: %q", w.Code, w.Body.String())
			}
			if w := f.verify(f.writer, oid, size); w.Code != http.StatusNotFound {
				t.Errorf("verify: got status %d, want 404: %q", w.Code, w.Body.String())
			}

			if w := f.upload(f.writer, data); w.Code != http.StatusOK {
				t.Fatalf("upload: got status %d, want 200: %s", w.Code, w.Body.String())
			}
			f.assertStored(t, data)
			if w := f.verify(f.writer, oid, size); w.Code != http.StatusOK {
				t.Errorf("verify after the upload: got status %d, want 200: %q", w.Code, w.Body.String())
			}

			// Positive control: once repaired, the object is present, and a
			// repeat upload succeeds and leaves it as it is.
			if w := f.upload(f.writer, data); w.Code != http.StatusOK {
				t.Errorf("repeat upload: got status %d, want 200: %s", w.Code, w.Body.String())
			}
			f.assertStored(t, data)
			if w := f.download(f.reader, oid); w.Code != http.StatusOK || w.Body.String() != data {
				t.Errorf("basic download after the upload: got status %d, %q; want 200 %q", w.Code, w.Body.String(), data)
			}
		})
	}
}

// TestLFSBasicUploadSkipsOnlyMatchingPresentObjects checks that a basic
// upload skips an object already present only when the request's
// Content-Length is the recorded size: a repeat upload of the same content
// succeeds, and an upload of other content under the object's ID, with
// another length, is checked and refused, leaving the object as it was.
func TestLFSBasicUploadSkipsOnlyMatchingPresentObjects(t *testing.T) {
	f := newLFSRepoFixture(t)
	data := "present object\n"
	for i := range 2 {
		if w := f.upload(f.writer, data); w.Code != http.StatusOK {
			t.Fatalf("upload %d: got status %d, want 200: %s", i+1, w.Code, w.Body.String())
		}
		f.assertStored(t, data)
	}

	other := data + "with more\n"
	w := basicUpload(f.ctx, f.router, "/shared-name.git/info/lfs/objects/basic/"+oidOf(data), f.writer, other)
	if w.Code != http.StatusUnprocessableEntity {
		t.Errorf("upload of other content: got status %d, want 422: %s", w.Code, w.Body.String())
	}
	f.assertStored(t, data)
}

// TestLFSBasicVerifyAnswersEveryCase checks that basic verify answers with an
// error, and not an empty success, when the stored file's size differs from
// the record, whether or not the size asked about is the recorded one.
func TestLFSBasicVerifyAnswersEveryCase(t *testing.T) {
	f := newLFSRepoFixture(t)
	data := "verified object\n"
	oid := oidOf(data)
	f.record(t, oid, len(data))
	f.storeFile(t, oid, data[:3])

	for _, size := range []int{len(data), 3} {
		w := f.verify(f.writer, oid, size)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "object not found") {
			t.Errorf("verify size %d: got status %d, %q; want 404 object not found", size, w.Code, w.Body.String())
		}
	}
}

// failingDelete is a store whose deletes of LFS object records fail.
type failingDelete struct{ store.Store }

func (failingDelete) DeleteLFSObjectByOid(context.Context, db.Handler, int64, string) error {
	return errors.New("database unavailable")
}

// TestLFSBasicUploadRecordsOnlyStoredObjects checks that a basic upload
// whose file cannot be put in place leaves no record, even when removing a
// record fails too.
func TestLFSBasicUploadRecordsOnlyStoredObjects(t *testing.T) {
	f := newLFSRepoFixture(t)
	data := "object with nowhere to go\n"
	oid := oidOf(data)

	// A file where the object's first directory belongs makes the rename fail.
	if err := os.MkdirAll(f.objects, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.objects, oid[:2]), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := store.WithContext(f.ctx, failingDelete{f.store})
	w := basicUpload(ctx, lfsTestRouter(ctx), "/shared-name.git/info/lfs/objects/basic/"+oid, f.writer, data)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("upload: got status %d, want 500: %s", w.Code, w.Body.String())
	}
	if obj, err := f.store.GetLFSObjectByOid(f.ctx, db.FromContext(f.ctx), f.repo.ID(), oid); err == nil {
		t.Errorf("object recorded with size %d, but not stored", obj.Size)
	}
	f.assertNothingStaged(t)
}

// countingBody counts the bytes read from a request body.
type countingBody struct {
	r io.Reader
	n int
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += n
	return n, err
}

// TestLFSUploadSizeLimit checks lfs.max_object_bytes over HTTP: an upload
// batch answers 413 for a larger object and offers an upload for one at the
// limit, and a basic upload of a larger object answers 413 and stores
// nothing, reading no more than one byte past the limit when the request
// gives no Content-Length and nothing when it gives a larger one.
func TestLFSUploadSizeLimit(t *testing.T) {
	f := newLFSRepoFixture(t)
	const limit = 16
	config.FromContext(f.ctx).LFS.MaxObjectBytes = limit
	atLimit := strings.Repeat("a", limit)
	tooLarge := strings.Repeat("b", 4*limit)

	if got := f.batch(t, f.writer, lfs.OperationUpload, oidOf(tooLarge), len(tooLarge)); got.Error == nil ||
		got.Error.Code != http.StatusRequestEntityTooLarge || len(got.Actions) != 0 {
		t.Errorf("upload batch over the limit: got actions %v and error %+v, want 413", got.Actions, got.Error)
	}
	if got := f.batch(t, f.writer, lfs.OperationUpload, oidOf(atLimit), len(atLimit)); got.Error != nil || got.Actions[lfs.ActionUpload] == nil {
		t.Errorf("upload batch at the limit: got actions %v and error %+v, want an upload", got.Actions, got.Error)
	}

	for _, contentLength := range []int64{int64(len(tooLarge)), -1} {
		body := &countingBody{r: strings.NewReader(tooLarge)}
		req := httptest.NewRequestWithContext(f.ctx, http.MethodPut, "/shared-name.git/info/lfs/objects/basic/"+oidOf(tooLarge), body)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Authorization", f.writer)
		req.ContentLength = contentLength
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), "larger than this server accepts") {
			t.Errorf("Content-Length %d: got status %d, %q; want 413", contentLength, w.Code, w.Body.String())
		}
		want := 0
		if contentLength < 0 {
			want = limit + 1
		}
		if body.n > want {
			t.Errorf("Content-Length %d: read %d bytes of the body, want at most %d", contentLength, body.n, want)
		}
		assertNoObject(f.ctx, t, f.repo, oidOf(tooLarge))
		f.assertNothingStaged(t)
	}

	if w := f.upload(f.writer, atLimit); w.Code != http.StatusOK {
		t.Errorf("upload at the limit: got status %d, want 200: %s", w.Code, w.Body.String())
	}
	f.assertStored(t, atLimit)
}

// TestLFSBasicUploadsRunConcurrently checks that basic uploads running at
// the same time all succeed and are all stored and recorded: uploads of
// different objects, and uploads of one object repeated.
func TestLFSBasicUploadsRunConcurrently(t *testing.T) {
	const n = 32
	for _, tc := range []struct {
		name    string
		content func(i int) string
	}{
		{"different objects", func(i int) string { return "concurrent object " + strconv.Itoa(i) + "\n" }},
		{"one object", func(int) string { return "one concurrent object\n" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLFSRepoFixture(t)
			start := make(chan struct{})
			codes := make([]int, n)
			bodies := make([]string, n)
			var wg sync.WaitGroup
			for i := range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					w := f.upload(f.writer, tc.content(i))
					codes[i], bodies[i] = w.Code, w.Body.String()
				}()
			}
			close(start)
			wg.Wait()
			for i := range n {
				if codes[i] != http.StatusOK {
					t.Errorf("upload %d: got status %d, want 200: %s", i, codes[i], bodies[i])
				}
				f.assertStored(t, tc.content(i))
			}
		})
	}
}

func TestLFSUploadWithConcurrentSetHidden(t *testing.T) {
	f := newLFSRepoFixture(t)
	be := backend.FromContext(f.ctx)
	const uploads, settings = 32, 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	responses := make([]*httptest.ResponseRecorder, uploads)
	failures := make([]error, settings)
	content := func(i int) string { return "mixed workload object " + strconv.Itoa(i) + "\n" }
	for i := range uploads {
		wg.Go(func() {
			<-start
			responses[i] = f.upload(f.writer, content(i))
		})
	}
	for i := range settings {
		wg.Go(func() {
			<-start
			failures[i] = be.SetHidden(f.ctx, f.repo.Name(), true)
		})
	}
	close(start)
	wg.Wait()

	for i, response := range responses {
		if response.Code != http.StatusOK {
			t.Errorf("upload %d: got status %d, want 200: %s", i, response.Code, response.Body.String())
		}
		f.assertStored(t, content(i))
	}
	for i, err := range failures {
		if err != nil {
			t.Errorf("SetHidden %d: %v", i, err)
		}
	}
	if hidden, err := be.IsHidden(f.ctx, f.repo.Name()); err != nil || !hidden {
		t.Errorf("repository hidden = %t, %v, want true", hidden, err)
	}
}

func TestLFSUploadsWithConcurrentLockWrites(t *testing.T) {
	f := newLFSRepoFixture(t)
	const workers = 128
	const locksURL = "/shared-name.git/info/lfs/locks"
	content := func(i int) string { return "object uploaded alongside locks " + strconv.Itoa(i) }

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			<-start
			if w := f.upload(f.writer, content(i)); w.Code != http.StatusOK {
				t.Errorf("upload %d: got status %d, want 200: %s", i, w.Code, w.Body.String())
			}
		})
		wg.Go(func() {
			<-start
			path := "assets/" + strconv.Itoa(i) + ".bin"
			w := lockCreate(f.ctx, f.router, locksURL, f.writer, path)
			if w.Code != http.StatusCreated {
				t.Errorf("lock %s: got status %d, want 201: %s", path, w.Code, w.Body.String())
				return
			}
			var created lfs.LockResponse
			if err := json.NewDecoder(w.Body).Decode(&created); err != nil || created.Lock.ID == "" || created.Lock.Path != path {
				t.Errorf("lock %s: got %+v, %v", path, created.Lock, err)
				return
			}
			w = lfsRequest(f.ctx, f.router, http.MethodPost, locksURL+"/"+created.Lock.ID+"/unlock", f.writer, lfs.MediaType, "{}")
			if w.Code != http.StatusOK {
				t.Errorf("unlock %s: got status %d, want 200: %s", path, w.Code, w.Body.String())
			}
		})
	}
	close(start)
	wg.Wait()

	for i := range workers {
		f.assertStored(t, content(i))
	}
	locks, err := f.store.GetLFSLocks(f.ctx, db.FromContext(f.ctx), f.repo.ID(), 1, workers)
	if err != nil || len(locks) != 0 {
		t.Errorf("remaining locks = %v, %v, want none", locks, err)
	}
}

// TestLFSBasicUploadAtLargestLimit checks that with lfs.max_object_bytes at
// the largest value SQLite accepts, a basic upload with no Content-Length
// stores a matching object.
func TestLFSBasicUploadAtLargestLimit(t *testing.T) {
	f := newLFSRepoFixture(t)
	config.FromContext(f.ctx).LFS.MaxObjectBytes = math.MaxInt64
	content := "object uploaded in chunks\n"

	req := httptest.NewRequestWithContext(f.ctx, http.MethodPut, "/shared-name.git/info/lfs/objects/basic/"+oidOf(content), strings.NewReader(content))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", f.writer)
	req.ContentLength = -1
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("upload: got status %d, want 200: %s", w.Code, w.Body.String())
	}
	f.assertStored(t, content)
}

// TestLFSUploadSizeLimitAcknowledgesStoredObjects checks that an object
// already stored is acknowledged after lfs.max_object_bytes is lowered below
// its size: an upload batch asks for no transfer and reports no error, and
// a basic upload of it succeeds. An object that is not stored is still
// refused.
func TestLFSUploadSizeLimitAcknowledgesStoredObjects(t *testing.T) {
	f := newLFSRepoFixture(t)
	stored := strings.Repeat("s", 64)
	if w := f.upload(f.writer, stored); w.Code != http.StatusOK {
		t.Fatalf("upload: got status %d, want 200: %s", w.Code, w.Body.String())
	}
	config.FromContext(f.ctx).LFS.MaxObjectBytes = 16

	if got := f.batch(t, f.writer, lfs.OperationUpload, oidOf(stored), len(stored)); got.Error != nil || len(got.Actions) != 0 {
		t.Errorf("upload batch, stored object: got actions %v and error %+v, want neither", got.Actions, got.Error)
	}
	if w := f.upload(f.writer, stored); w.Code != http.StatusOK {
		t.Errorf("upload of the stored object: got status %d, want 200: %s", w.Code, w.Body.String())
	}
	f.assertStored(t, stored)

	other := strings.Repeat("o", 64)
	if got := f.batch(t, f.writer, lfs.OperationUpload, oidOf(other), len(other)); got.Error == nil || got.Error.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("upload batch, object not stored: got actions %v and error %+v, want 413", got.Actions, got.Error)
	}
}

// An HTTP basic LFS upload stores and records the object for the repository
// its access check matched, whatever its name has come to mean since: here
// the repository was renamed and another one created under its old name.
func TestLFSUploadUsesTheRepositoryAccessWasDecidedFor(t *testing.T) {
	f := newLFSRepoFixture(t)
	be := backend.FromContext(f.ctx)
	owner, err := be.User(f.ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	ctx := proto.WithUserContext(f.ctx, owner)
	ctx = access.WithContext(proto.WithRepositoryContext(ctx, f.repo), access.ReadWriteAccess)
	if err := be.RenameRepository(ctx, f.repo.Name(), "new-name"); err != nil {
		t.Fatal(err)
	}
	other, err := be.CreateRepository(f.ctx, f.repo.Name(), owner, proto.RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}

	const content = "an upload already decided for"
	req := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", strings.NewReader(content))
	req.Header.Set("Content-Type", "application/octet-stream")
	req = mux.SetURLVars(req, map[string]string{"repo": f.repo.Name(), "oid": oidOf(content)})
	res := httptest.NewRecorder()
	serviceLfsBasicUpload(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("upload: status %d, body %s; want 200", res.Code, res.Body)
	}
	f.assertStored(t, content)
	if _, err := f.store.GetLFSObjectByOid(f.ctx, db.FromContext(f.ctx), other.ID(), oidOf(content)); !errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
		t.Errorf("record for the repository now named %s: %v, want none", f.repo.Name(), err)
	}
}
