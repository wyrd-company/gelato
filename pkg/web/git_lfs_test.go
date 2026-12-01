package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/matryer/is"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	_ "modernc.org/sqlite"
)

// newLFSTestContext returns a context wired with a config and a migrated
// SQLite-backed backend, plus the backend and datastore so tests can create
// users, repositories and locks.
func newLFSTestContext(t *testing.T) (context.Context, *backend.Backend, store.Store) {
	t.Helper()
	is := is.New(t)
	ctx := context.Background()

	dp := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataPath = dp
	cfg.DB.Driver = "sqlite"
	cfg.DB.DataSource = dp + "/test.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	cfg.LFS.Enabled = true

	ctx = config.WithContext(ctx, cfg)
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	is.NoErr(err)
	t.Cleanup(func() { _ = dbx.Close() })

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
