package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matryer/is"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
)

// unreadableRepos is a store whose repository reads fail while fail is set.
type unreadableRepos struct {
	store.Store
	fail *atomic.Bool
}

func (s unreadableRepos) GetRepoByName(ctx context.Context, h db.Handler, name string) (models.Repo, error) {
	if s.fail.Load() {
		return models.Repo{}, errors.New("test: database unavailable")
	}
	return s.Store.GetRepoByName(ctx, h, name)
}

// A Git request for a repository that cannot be read is refused with a
// server error, whoever makes it.
func TestGitRequestForUnreadableRepositoryIsRefused(t *testing.T) {
	is := is.New(t)
	ctx := context.Background()

	dp := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataPath = dp
	cfg.DB.Driver = "sqlite"
	cfg.DB.DataSource = dp + "/test.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	ctx = config.WithContext(ctx, cfg)
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	is.NoErr(err)
	t.Cleanup(func() { _ = dbx.Close() })
	is.NoErr(migrate.Migrate(ctx, dbx))
	ctx = db.WithContext(ctx, dbx)
	var fail atomic.Bool
	datastore := unreadableRepos{Store: database.New(ctx, dbx), fail: &fail}
	ctx = store.WithContext(ctx, datastore)
	be := backend.New(ctx, cfg, dbx, datastore)
	ctx = backend.WithContext(ctx, be)
	is.NoErr(be.SetAllowKeyless(ctx, true))

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	_, err = be.CreateRepository(ctx, "secret", owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	stranger, err := be.CreateUser(ctx, "stranger", proto.UserOptions{})
	is.NoErr(err)
	ownerToken, err := be.CreateAccessToken(ctx, owner, "test", time.Time{})
	is.NoErr(err)
	strangerToken, err := be.CreateAccessToken(ctx, stranger, "test", time.Time{})
	is.NoErr(err)

	router := lfsTestRouter(ctx)
	request := func(service, authorization string) int {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/secret.git/info/refs?service="+service, nil)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}

	// While the repository can be read, its owner reaches it.
	if got := request("git-upload-pack", "token "+ownerToken); got != http.StatusOK {
		t.Fatalf("owner, readable repository: status %d, want %d", got, http.StatusOK)
	}

	fail.Store(true)
	for _, anon := range []access.AccessLevel{access.ReadOnlyAccess, access.ReadWriteAccess} {
		is.NoErr(be.SetAnonAccess(ctx, anon))
		for _, caller := range []struct{ name, authorization string }{
			{"anonymous", ""},
			{"non-collaborator", "token " + strangerToken},
		} {
			for _, service := range []string{"git-upload-pack", "git-receive-pack"} {
				if got := request(service, caller.authorization); got != http.StatusInternalServerError {
					t.Errorf("anon-access %s, %s, %s: status %d, want %d", anon, caller.name, service, got, http.StatusInternalServerError)
				}
			}
		}
	}
}

// A Git request for a name that runs through a file in a repository, or has a
// part longer than the filesystem allows, gets the same answer as the same
// name under a repository that does not exist.
func TestGitRequestForNameUnderRepositoryMatchesMissing(t *testing.T) {
	is := is.New(t)
	ctx, be, _ := newLFSTestContext(t)
	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	_, err = be.CreateRepository(ctx, "secret", owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	is.NoErr(be.SetAllowKeyless(ctx, true))

	router := lfsTestRouter(ctx)
	status := func(name string) int {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/"+name+"/info/refs?service=git-upload-pack", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}

	long := strings.Repeat("a", 256)
	for _, suffix := range []string{".git/HEAD/x", ".git/" + long} {
		under, missing := status("secret"+suffix), status("missing"+suffix)
		if under != missing {
			t.Errorf("name %.20s...: status %d under the repository, %d under a missing one; want the same", suffix, under, missing)
		}
		if under == http.StatusOK || under == http.StatusInternalServerError {
			t.Errorf("name %.20s...: status %d, want a not-found or refusal answer", suffix, under)
		}
	}
}

// A Git request for a name no repository can have is not found.
func TestGitRequestForImpossibleNameIsNotFound(t *testing.T) {
	ctx, _, _ := newLFSTestContext(t)
	router := lfsTestRouter(ctx)
	for _, name := range []string{"bad%00name", "bad%FFname"} {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/"+name+"/info/refs?service=git-upload-pack", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want %d", name, w.Code, http.StatusNotFound)
		}
	}
}
