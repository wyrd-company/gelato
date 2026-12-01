package backend

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
)

var errUnavailable = errors.New("test: database unavailable")

// unreadable is a store whose repository and collaborator reads fail while
// the flag for them is set.
type unreadable struct {
	store.Store
	repos, collabs *atomic.Bool
}

func (s unreadable) GetRepoByName(ctx context.Context, h db.Handler, name string) (models.Repo, error) {
	if s.repos.Load() {
		return models.Repo{}, errUnavailable
	}
	return s.Store.GetRepoByName(ctx, h, name)
}

func (s unreadable) GetCollabByUsernameAndRepo(ctx context.Context, h db.Handler, username string, repo string) (models.Collab, error) {
	if s.collabs.Load() {
		return models.Collab{}, errUnavailable
	}
	return s.Store.GetCollabByUsernameAndRepo(ctx, h, username, repo)
}

// unreadableServer is a test server with a private repository "secret", a
// public repository "open", a no-access collaborator on both and a signed-in
// user who is not a collaborator, whose reads can be made to fail.
type unreadableServer struct {
	*testServer
	collab, stranger proto.User
	repos, collabs   atomic.Bool
}

func newUnreadableServer(t *testing.T) *unreadableServer {
	t.Helper()

	s := &unreadableServer{testServer: newTestServer(t)}
	s.createTestRepo(t, "secret", proto.RepositoryOptions{Private: true})
	s.createTestRepo(t, "open", proto.RepositoryOptions{})
	s.collab = s.createTestUser(t, "collab")
	s.stranger = s.createTestUser(t, "stranger")
	for _, repo := range []string{"secret", "open"} {
		if err := s.be.AddCollaborator(s.ctx, repo, "collab", access.NoAccess); err != nil {
			t.Fatal(err)
		}
	}
	s.be.store = unreadable{Store: s.be.store, repos: &s.repos, collabs: &s.collabs}
	return s
}

// checkNoAccess checks that each user, and anonymous users, have no access
// to the repository, under each anonymous access setting.
func (s *unreadableServer) checkNoAccess(t *testing.T, repo string) {
	t.Helper()

	for _, anon := range []access.AccessLevel{access.NoAccess, access.ReadOnlyAccess, access.ReadWriteAccess} {
		if err := s.be.SetAnonAccess(s.ctx, anon); err != nil {
			t.Fatal(err)
		}
		for _, u := range []struct {
			name string
			user proto.User
		}{{"anonymous", nil}, {"non-collaborator", s.stranger}, {"no-access collaborator", s.collab}} {
			if got := s.be.AccessLevelForUser(s.ctx, repo, u.user); got != access.NoAccess {
				t.Errorf("anon-access %s, %s: AccessLevelForUser = %s, want no-access", anon, u.name, got)
			}
			username := ""
			if u.user != nil {
				username = u.user.Username()
			}
			if got := s.be.AccessLevel(s.ctx, repo, username); got != access.NoAccess {
				t.Errorf("anon-access %s, %s: AccessLevel = %s, want no-access", anon, u.name, got)
			}
		}
	}
}

// A repository that cannot be read from the database grants no access, on a
// server that has served it before.
func TestUnreadableRepositoryGrantsNoAccess(t *testing.T) {
	for _, repo := range []string{"secret", "open"} {
		t.Run(repo, func(t *testing.T) {
			s := newUnreadableServer(t)
			if _, err := s.be.Repository(s.ctx, repo); err != nil {
				t.Fatal(err)
			}

			s.repos.Store(true)
			if _, err := s.be.Repository(s.ctx, repo); err == nil || errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("Repository = %v, want an error other than not found", err)
			}
			s.checkNoAccess(t, repo)
		})
	}
}

// A repository whose directory cannot be examined grants no access.
func TestUnreadableRepositoryDirectoryGrantsNoAccess(t *testing.T) {
	s := newUnreadableServer(t)
	dir := s.be.repoPath("secret")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	// A link to itself cannot be followed.
	if err := os.Symlink(dir, dir); err != nil {
		t.Fatal(err)
	}

	if _, err := s.be.Repository(s.ctx, "secret"); err == nil || errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("Repository = %v, want an error other than not found", err)
	}
	s.checkNoAccess(t, "secret")
}

// When a user's collaborator entry cannot be read, the user has no access.
func TestUnreadableCollaboratorGrantsNoAccess(t *testing.T) {
	for _, repo := range []string{"secret", "open"} {
		t.Run(repo, func(t *testing.T) {
			s := newUnreadableServer(t)
			if err := s.be.SetAnonAccess(s.ctx, access.NoAccess); err != nil {
				t.Fatal(err)
			}
			s.collabs.Store(true)
			if got := s.be.AccessLevelForUser(s.ctx, repo, s.collab); got != access.NoAccess {
				t.Errorf("no-access collaborator: access = %s, want no-access", got)
			}
		})
	}
}

// A repository that does not exist keeps its levels: a signed-in user may
// create it and anonymous users get the anonymous access setting.
func TestMissingRepositoryLevels(t *testing.T) {
	s := newUnreadableServer(t)
	if err := s.be.SetAnonAccess(s.ctx, access.ReadOnlyAccess); err != nil {
		t.Fatal(err)
	}
	if got := s.be.AccessLevelForUser(s.ctx, "missing", s.stranger); got != access.ReadWriteAccess {
		t.Errorf("signed-in user: access = %s, want read-write", got)
	}
	if got := s.be.AccessLevelForUser(s.ctx, "missing", nil); got != access.ReadOnlyAccess {
		t.Errorf("anonymous: access = %s, want read-only", got)
	}
}

// A name that runs through a file in a repository, or has a part longer than
// the filesystem allows, cannot be a repository: it is not found, the same as
// a name under a repository that does not exist.
func TestNamesThatCannotBeRepositoriesAreNotFound(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "secret", proto.RepositoryOptions{Private: true})
	long := strings.Repeat("a", 256)
	for _, name := range []string{
		"secret.git/HEAD/x", "missing.git/HEAD/x",
		"secret.git/" + long, "missing.git/" + long,
	} {
		if _, err := s.be.Repository(s.ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
			t.Errorf("Repository(%.30s...) = %v, want %v", name, err, proto.ErrRepoNotFound)
		}
	}
}

// A repository whose database entry is there while its directory is missing
// grants no access, and a name the database cannot hold is not found.
func TestRepositoryWithoutDirectoryGrantsNoAccess(t *testing.T) {
	s := newUnreadableServer(t)
	if err := os.RemoveAll(s.be.repoPath("secret")); err != nil {
		t.Fatal(err)
	}

	if _, err := s.be.Repository(s.ctx, "secret"); err == nil || errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("Repository = %v, want an error other than not found", err)
	}
	s.checkNoAccess(t, "secret")

	for _, name := range []string{"missing", "bad\x00name", "bad\xffname"} {
		if _, err := s.be.Repository(s.ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
			t.Errorf("Repository(%q) = %v, want %v", name, err, proto.ErrRepoNotFound)
		}
	}
}
