package backend

import (
	"context"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
)

// repositoryChange is one of the repository settings a server can change:
// how to change it, how to read it, and its value before and after.
type repositoryChange struct {
	name     string
	opts     proto.RepositoryOptions // how the repository is created
	change   func(ctx context.Context, be *Backend, repo string) error
	value    func(r proto.Repository) any
	from, to any
}

var repositoryChanges = []repositoryChange{
	{
		name:   "private",
		change: func(ctx context.Context, be *Backend, repo string) error { return be.SetPrivate(ctx, repo, true) },
		value:  func(r proto.Repository) any { return r.IsPrivate() },
		from:   false,
		to:     true,
	},
	{
		name:   "hidden",
		change: func(ctx context.Context, be *Backend, repo string) error { return be.SetHidden(ctx, repo, true) },
		value:  func(r proto.Repository) any { return r.IsHidden() },
		from:   false,
		to:     true,
	},
	{
		// Turning mirror mode on needs a remote, so the change turns it off.
		name:   "mirror",
		opts:   proto.RepositoryOptions{Mirror: true},
		change: func(ctx context.Context, be *Backend, repo string) error { return be.SetMirror(ctx, repo, false) },
		value:  func(r proto.Repository) any { return r.IsMirror() },
		from:   true,
		to:     false,
	},
	{
		name: "description",
		opts: proto.RepositoryOptions{Description: "first description"},
		change: func(ctx context.Context, be *Backend, repo string) error {
			return be.SetDescription(ctx, repo, "changed description")
		},
		value: func(r proto.Repository) any { return r.Description() },
		from:  "first description",
		to:    "changed description",
	},
	{
		name: "project name",
		opts: proto.RepositoryOptions{ProjectName: "first project"},
		change: func(ctx context.Context, be *Backend, repo string) error {
			return be.SetProjectName(ctx, repo, "changed project")
		},
		value: func(r proto.Repository) any { return r.ProjectName() },
		from:  "first project",
		to:    "changed project",
	},
}

// checkRepository reads the repository from the backend and checks that the
// setting has the value want.
func (s *testServer) checkRepository(t *testing.T, repo string, tt repositoryChange, want any) {
	t.Helper()

	r, err := s.be.Repository(s.ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if got := tt.value(r); got != want {
		t.Errorf("%s = %v, want %v", tt.name, got, want)
	}
}

// checkNoReadAccess checks that anonymous users and a signed-in user who is
// not a collaborator have no access to the repository.
func (s *testServer) checkNoReadAccess(t *testing.T, repo string, stranger proto.User) {
	t.Helper()

	if got := s.be.AccessLevelForUser(s.ctx, repo, nil); got != access.NoAccess {
		t.Errorf("anonymous access = %s, want no-access", got)
	}
	if got := s.be.AccessLevelForUser(s.ctx, repo, stranger); got != access.NoAccess {
		t.Errorf("non-collaborator access = %s, want no-access", got)
	}
}

// A change to a repository's settings applies to the next lookup on the
// server that made it, also when the repository was read while the change
// was being saved.
func TestRepositoryChangeAppliesAtOnce(t *testing.T) {
	for _, tt := range repositoryChanges {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			stranger := s.createTestUser(t, "stranger")
			s.createTestRepo(t, "repo", tt.opts)

			// Look the repository up while each change is being saved, as
			// another request on the server might.
			var reads int
			s.be.store = readWhileSaving{Store: s.be.store, read: func(ctx context.Context, name string) {
				reads++
				if _, err := s.be.Repository(ctx, name); err != nil {
					t.Errorf("reading %s while it changes: %v", name, err)
				}
			}}

			// Earlier requests have read the repository.
			s.checkRepository(t, "repo", tt, tt.from)
			if got := s.be.AccessLevelForUser(s.ctx, "repo", nil); got != access.ReadOnlyAccess {
				t.Fatalf("anonymous access before the change = %s, want read-only", got)
			}

			if err := tt.change(s.ctx, s.be, "repo"); err != nil {
				t.Fatal(err)
			}
			if reads == 0 {
				t.Fatal("the repository was not read while the change was being saved")
			}

			s.checkRepository(t, "repo", tt, tt.to)
			if tt.name == "private" {
				s.checkNoReadAccess(t, "repo", stranger)
			}
		})
	}
}

// A change one server makes to a repository applies to the next lookup on
// another server that shares the database.
func TestRepositoryChangeAppliesOnAnotherServer(t *testing.T) {
	for _, tt := range repositoryChanges {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			stranger := s.createTestUser(t, "stranger")
			s.createTestRepo(t, "repo", tt.opts)
			other := s.another(t)

			// Both servers have served the repository.
			for _, srv := range []*testServer{s, other} {
				srv.checkRepository(t, "repo", tt, tt.from)
				if got := srv.be.AccessLevelForUser(srv.ctx, "repo", nil); got != access.ReadOnlyAccess {
					t.Fatalf("anonymous access before the change = %s, want read-only", got)
				}
			}

			if err := tt.change(other.ctx, other.be, "repo"); err != nil {
				t.Fatal(err)
			}

			s.checkRepository(t, "repo", tt, tt.to)
			if tt.name == "private" {
				s.checkNoReadAccess(t, "repo", stranger)

				// Making it public again applies too.
				if err := other.be.SetPrivate(other.ctx, "repo", false); err != nil {
					t.Fatal(err)
				}
				if got := s.be.AccessLevelForUser(s.ctx, "repo", nil); got != access.ReadOnlyAccess {
					t.Errorf("anonymous access after making it public = %s, want read-only", got)
				}
			}
		})
	}
}

// readWhileSaving is a store that calls read with the repository's name just
// before it saves a change to that repository's settings.
type readWhileSaving struct {
	store.Store
	read func(ctx context.Context, name string)
}

func (s readWhileSaving) SetRepoIsPrivateByName(ctx context.Context, h db.Handler, name string, private bool) (bool, error) {
	s.read(ctx, name)
	return s.Store.SetRepoIsPrivateByName(ctx, h, name, private)
}

func (s readWhileSaving) SetRepoIsHiddenByName(ctx context.Context, h db.Handler, name string, hidden bool) error {
	s.read(ctx, name)
	return s.Store.SetRepoIsHiddenByName(ctx, h, name, hidden)
}

func (s readWhileSaving) SetRepoIsMirrorByName(ctx context.Context, h db.Handler, name string, mirror bool) error {
	s.read(ctx, name)
	return s.Store.SetRepoIsMirrorByName(ctx, h, name, mirror)
}

func (s readWhileSaving) SetRepoDescriptionByName(ctx context.Context, h db.Handler, name string, description string) error {
	s.read(ctx, name)
	return s.Store.SetRepoDescriptionByName(ctx, h, name, description)
}

func (s readWhileSaving) SetRepoProjectNameByName(ctx context.Context, h db.Handler, name string, projectName string) error {
	s.read(ctx, name)
	return s.Store.SetRepoProjectNameByName(ctx, h, name, projectName)
}
