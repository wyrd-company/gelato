package backend

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"path/filepath"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
	"github.com/wyrd-company/gelato/pkg/utils"
	"golang.org/x/crypto/ssh"
)

// createTestRepo creates a repository owned by the initial admin.
func (s *testServer) createTestRepo(t *testing.T, name string, opts proto.RepositoryOptions) proto.Repository {
	t.Helper()

	r, err := s.be.CreateRepository(s.ctx, name, proto.UserFromContext(s.ctx), opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (s *testServer) createTestUser(t *testing.T, name string) proto.User {
	t.Helper()

	user, err := s.be.CreateUser(s.ctx, name, proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func certificateIdentity(name string, principals ...string) *certauth.Identity {
	return certauth.NewIdentity(&ssh.Certificate{
		CertType:        ssh.UserCert,
		KeyId:           name,
		ValidPrincipals: append([]string{"user:" + name}, principals...),
	})
}

func TestCollaboratorAccessLevel(t *testing.T) {
	for _, tt := range []struct {
		name    string
		private bool
		anon    access.AccessLevel
		collab  access.AccessLevel
		want    access.AccessLevel
	}{
		{"private, no-access collaborator, anonymous read-only", true, access.ReadOnlyAccess, access.NoAccess, access.NoAccess},
		{"private, no-access collaborator, anonymous read-write", true, access.ReadWriteAccess, access.NoAccess, access.NoAccess},
		{"private, read-only collaborator, anonymous read-write", true, access.ReadWriteAccess, access.ReadOnlyAccess, access.ReadOnlyAccess},
		{"private, read-write collaborator, anonymous read-only", true, access.ReadOnlyAccess, access.ReadWriteAccess, access.ReadWriteAccess},
		{"private, no-access collaborator, anonymous no-access", true, access.NoAccess, access.NoAccess, access.NoAccess},
		{"public, no-access collaborator, anonymous read-only", false, access.ReadOnlyAccess, access.NoAccess, access.NoAccess},
		{"public, read-only collaborator, anonymous read-write", false, access.ReadWriteAccess, access.ReadOnlyAccess, access.ReadOnlyAccess},
		{"public, no-access collaborator, anonymous read-write", false, access.ReadWriteAccess, access.NoAccess, access.NoAccess},
		{"public, read-only collaborator, anonymous admin", false, access.AdminAccess, access.ReadOnlyAccess, access.ReadOnlyAccess},
		{"public, no-access collaborator, anonymous admin", false, access.AdminAccess, access.NoAccess, access.NoAccess},
		{"public, read-write collaborator, anonymous read-only", false, access.ReadOnlyAccess, access.ReadWriteAccess, access.ReadWriteAccess},
		{"public, no-access collaborator, anonymous no-access", false, access.NoAccess, access.NoAccess, access.NoAccess},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			s.createTestRepo(t, "repo", proto.RepositoryOptions{Private: tt.private})
			user := s.createTestUser(t, "collab")
			if err := s.be.AddCollaborator(s.ctx, "repo", "collab", tt.collab); err != nil {
				t.Fatal(err)
			}
			if err := s.be.SetAnonAccess(s.ctx, tt.anon); err != nil {
				t.Fatal(err)
			}

			if got := s.be.AccessLevelForUser(s.ctx, "repo", user); got != tt.want {
				t.Errorf("AccessLevelForUser(collab) = %s, want %s", got, tt.want)
			}
			if got := s.be.AccessLevel(s.ctx, "repo", "collab"); got != tt.want {
				t.Errorf("AccessLevel(collab) = %s, want %s", got, tt.want)
			}
			if !tt.private {
				if got := s.be.AccessLevelForUser(s.ctx, "repo", nil); got != tt.anon {
					t.Errorf("AccessLevelForUser(anonymous) = %s, want %s", got, tt.anon)
				}
			}
		})
	}
}

func TestRepositoryAdminAccessWithCollaboratorEntry(t *testing.T) {
	s := newTestServer(t)
	owner := s.createTestUser(t, "owner")
	admin := proto.UserFromContext(s.ctx)
	for _, tt := range []struct {
		name    string
		private bool
	}{
		{"public", false},
		{"private", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.be.CreateRepository(s.ctx, tt.name, owner, proto.RepositoryOptions{Private: tt.private}); err != nil {
				t.Fatal(err)
			}
			for _, user := range []proto.User{owner, admin} {
				if err := s.be.AddCollaborator(s.ctx, tt.name, user.Username(), access.NoAccess); err != nil {
					t.Fatal(err)
				}
				if got := s.be.AccessLevelForUser(s.ctx, tt.name, user); got != access.AdminAccess {
					t.Errorf("%s access = %s, want %s", user.Username(), got, access.AdminAccess)
				}
			}
		})
	}
}

func TestCertificateRepositoryAccessLevel(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "team/repo", proto.RepositoryOptions{})
	s.createTestRepo(t, "team/other", proto.RepositoryOptions{})
	if err := s.be.SetAnonAccess(s.ctx, access.ReadOnlyAccess); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name       string
		principals []string
		want       access.AccessLevel
		wantOther  access.AccessLevel
	}{
		{"global write", []string{"access-level:write"}, access.ReadWriteAccess, access.ReadWriteAccess},
		{"global write before global read", []string{"access-level:write", "access-level:read"}, access.ReadWriteAccess, access.ReadWriteAccess},
		{"global read before global write", []string{"access-level:read", "access-level:write"}, access.ReadWriteAccess, access.ReadWriteAccess},
		{"global write and repository read", []string{"access-level:write", "repo:team/repo:read"}, access.ReadWriteAccess, access.ReadWriteAccess},
		{"repository read before global write", []string{"repo:team/repo:read", "access-level:write"}, access.ReadWriteAccess, access.ReadWriteAccess},
		{"global write and repository none", []string{"access-level:write", "repo:team/repo:none"}, access.NoAccess, access.ReadWriteAccess},
		{"repository no-access and global write", []string{"repo:team/repo:no-access", "access-level:write"}, access.NoAccess, access.ReadWriteAccess},
		{"repository none and other repository write", []string{"repo:team/repo:none", "repo:team/other:write"}, access.NoAccess, access.ReadWriteAccess},
		{"repository none and repository write", []string{"repo:team/repo:none", "repo:team/repo:write"}, access.ReadWriteAccess, access.NoAccess},
		{"repository write and repository none", []string{"repo:team/repo:write", "repo:team/repo:none"}, access.ReadWriteAccess, access.NoAccess},
		{"highest matching grant with repository none", []string{"repo:team/repo:none", "repo:team/repo:write", "repo:team/repo:read"}, access.ReadWriteAccess, access.NoAccess},
		{"global write, repository none and repository read", []string{"access-level:write", "repo:team/repo:none", "repo:team/repo:read"}, access.ReadOnlyAccess, access.ReadWriteAccess},
		{"global write, repository read and repository none", []string{"access-level:write", "repo:team/repo:read", "repo:team/repo:none"}, access.ReadOnlyAccess, access.ReadWriteAccess},
		{"global write and repository suffix principal", []string{"access-level:write", "repo:team/repo.git:none"}, access.NoAccess, access.ReadWriteAccess},
		{"global write and repository final path component", []string{"access-level:write", "repo:team/repo/.git:none"}, access.NoAccess, access.ReadWriteAccess},
		{"global write and repository spaces", []string{"access-level:write", "repo: team/repo :none"}, access.NoAccess, access.ReadWriteAccess},
		{"global write and repository slashes principal", []string{"access-level:write", "repo://team//repo/:none"}, access.NoAccess, access.ReadWriteAccess},
		{"repository write requires the repository name", []string{"repo:team/repo.git:write", "repo://team//repo/:write"}, access.NoAccess, access.NoAccess},
		{"global write and unrecognised repository level", []string{"access-level:write", "repo:team/repo:noaccess"}, access.ReadWriteAccess, access.ReadWriteAccess},
		{"server admin role and repository none", []string{"role:admin", "repo:team/repo:none"}, access.AdminAccess, access.AdminAccess},
		{"global admin and repository none", []string{"access-level:admin", "repo:team/repo:none"}, access.AdminAccess, access.AdminAccess},
		{"repository none without a global grant", []string{"repo:team/repo:none"}, access.NoAccess, access.NoAccess},
		{"no access grants", nil, access.NoAccess, access.NoAccess},
	} {
		t.Run(tt.name, func(t *testing.T) {
			identity := certificateIdentity("cert-user", tt.principals...)
			if got := s.be.AccessLevelForUser(s.ctx, "team/repo", identity); got != tt.want {
				t.Errorf("AccessLevelForUser(team/repo) = %s, want %s", got, tt.want)
			}
			if got := s.be.AccessLevelForUser(s.ctx, "team/other", identity); got != tt.wantOther {
				t.Errorf("AccessLevelForUser(team/other) = %s, want %s", got, tt.wantOther)
			}
		})
	}
}

// A certificate's repository grant applies only to the repository stored
// under exactly its name: repository names that differ only in letter case
// name different repositories. The prefix and the level are matched ignoring
// case. A "none" principal also applies to the names that differ from it only
// in case, since it can only take access away.
func TestCertificateRepositoryGrantsMatchTheExactName(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "Team/Repo", proto.RepositoryOptions{})
	cases := []struct {
		principals           []string
		wantUpper, wantLower access.AccessLevel
	}{
		{[]string{"repo:team/repo:read"}, access.NoAccess, access.ReadOnlyAccess},
		{[]string{"repo:Team/Repo:read"}, access.ReadOnlyAccess, access.NoAccess},
		{[]string{"repo:TEAM/REPO:write"}, access.NoAccess, access.NoAccess},
		{[]string{"REPO:Team/Repo:WRITE"}, access.ReadWriteAccess, access.NoAccess},
		{[]string{"repo:team/repo:admin"}, access.NoAccess, access.AdminAccess},
		{[]string{"access-level:write", "repo:team/repo:none"}, access.NoAccess, access.NoAccess},
		{[]string{"access-level:write", "REPO:Team/RePo:NONE"}, access.NoAccess, access.NoAccess},
		{[]string{"access-level:read", "repo:Team/Repo:write", "repo:team/repo:none"}, access.ReadWriteAccess, access.NoAccess},
	}
	check := func(name string, want func(int) access.AccessLevel) {
		t.Helper()
		for i, tt := range cases {
			identity := certificateIdentity("cert-user", tt.principals...)
			if got := s.be.AccessLevelForUser(s.ctx, name, identity); got != want(i) {
				t.Errorf("access to %s with %v = %s, want %s", name, tt.principals, got, want(i))
			}
		}
	}
	upper := func(i int) access.AccessLevel { return cases[i].wantUpper }

	// Access to the one stored repository holds on every file system.
	check("Team/Repo", upper)

	// On a data path that ignores letter case, team/repo would share the
	// directory of Team/Repo, so it cannot be created, and no grant reaches
	// the name.
	if pathExists(t, s.be.repoPath("team/repo")) {
		t.Log("the data path ignores letter case: team/repo is taken by Team/Repo's directory")
		check("team/repo", func(int) access.AccessLevel { return access.NoAccess })
		return
	}

	s.createTestRepo(t, "team/repo", proto.RepositoryOptions{})
	check("Team/Repo", upper)
	check("team/repo", func(i int) access.AccessLevel { return cases[i].wantLower })
}

func TestRepositoryAccessForResolvedName(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "team/repo", proto.RepositoryOptions{})
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.be.CreateUser(s.ctx, "collab", proto.UserOptions{PublicKeys: []ssh.PublicKey{key}}); err != nil {
		t.Fatal(err)
	}
	if err := s.be.AddCollaborator(s.ctx, "team/repo", "collab", access.NoAccess); err != nil {
		t.Fatal(err)
	}
	if err := s.be.SetAnonAccess(s.ctx, access.ReadOnlyAccess); err != nil {
		t.Fatal(err)
	}
	certPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certKey, err := ssh.NewPublicKey(certPublic)
	if err != nil {
		t.Fatal(err)
	}
	identity := certificateIdentity("cert-user", "access-level:read", "repo:team/repo:none")

	for _, tt := range []struct {
		request string
		clean   bool
		// found is whether the backend's own cleanup of the name it
		// is given settles on team/repo. A name that one more cleanup
		// would change again names no repository.
		found bool
	}{
		{"team/repo", false, true},
		{"team/repo.git", false, true},
		{"/team//repo/", false, true},
		{"team/repo/.git", true, true},
		{"team/repo/..git", true, true},
		{"team/repo/.git/.git", true, false},
		{"team/repo.git.git.git", true, false},
	} {
		t.Run(tt.request, func(t *testing.T) {
			// The SSH commands clean the request before the backend lookup.
			name := tt.request
			if tt.clean {
				name = utils.SanitizeRepo(name)
			}
			r, err := s.be.Repository(s.ctx, name)
			switch {
			case !tt.found:
				if !errors.Is(err, proto.ErrRepoNotFound) {
					t.Fatalf("Repository(%q) = %v, %v; want %v", name, r, err, proto.ErrRepoNotFound)
				}
				r = nil
			case err != nil:
				t.Fatal(err)
			case r.Name() != "team/repo":
				t.Errorf("Repository(%q).Name() = %q, want team/repo", name, r.Name())
			}
			for _, call := range []struct {
				name string
				ctx  context.Context
			}{
				{name, s.ctx},
				{tt.request, proto.WithRepositoryContext(s.ctx, r)},
			} {
				ctx := proto.WithUserContext(call.ctx, identity)
				if got := s.be.AccessLevelForUser(ctx, call.name, identity); got != access.NoAccess {
					t.Errorf("certificate access = %s, want %s", got, access.NoAccess)
				}
				if got := s.be.AccessLevelByPublicKey(ctx, call.name, certKey); got != access.NoAccess {
					t.Errorf("certificate context access = %s, want %s", got, access.NoAccess)
				}
				if got := s.be.AccessLevelByPublicKey(call.ctx, call.name, key); got != access.NoAccess {
					t.Errorf("plain key access = %s, want %s", got, access.NoAccess)
				}
			}
		})
	}
}

func TestCertificateAccessForMissingRepositoryName(t *testing.T) {
	s := newTestServer(t)
	identity := certificateIdentity("cert-user", "access-level:write", "repo:team/repo:none")
	for _, name := range []string{"team/repo", "team/repo/.git/.git", "team/repo.git.git.git"} {
		t.Run(name, func(t *testing.T) {
			// Use the name passed by the SSH Git command before creation.
			request := utils.SanitizeRepo(name)
			if _, err := s.be.Repository(s.ctx, request); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Fatalf("Repository(%q) error = %v, want repository not found", request, err)
			}
			if got := s.be.AccessLevelForUser(s.ctx, request, identity); got != access.NoAccess {
				t.Errorf("access = %s, want %s", got, access.NoAccess)
			}
		})
	}
}

func TestCollaboratorAccessUsesMatchedRepository(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{Private: true})
	// Existing data can contain a stored name with a final .git component.
	const request = "repo.git.git.git"
	s.createTestRepo(t, "second", proto.RepositoryOptions{Private: true})
	test.StoreRepositoryUnder(t, s.ctx, s.db, s.cfg.DataPath, "second", "repo.git", "repo.git.git")
	user := s.createTestUser(t, "reader")
	if err := s.be.AddCollaborator(s.ctx, "repo", user.Username(), access.ReadOnlyAccess); err != nil {
		t.Fatal(err)
	}
	// The repository as a caller that looked it up holds it.
	second := &repo{path: filepath.Join(s.cfg.DataPath, "repos", "repo.git.git"), repo: test.StoredRepository(t, s.ctx, s.db, "repo.git")}
	ctx := proto.WithRepositoryContext(s.ctx, second)
	if got := s.be.AccessLevelForUser(ctx, second.Name(), user); got != access.NoAccess {
		t.Errorf("access to distinct repository = %s, want %s", got, access.NoAccess)
	}
	if _, err := s.db.ExecContext(s.ctx, s.db.Rebind(
		"INSERT INTO collabs (user_id, repo_id, access_level, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP);"),
		user.ID(), second.ID(), access.ReadWriteAccess); err != nil {
		t.Fatal(err)
	}
	if got := s.be.AccessLevelForUser(ctx, second.Name(), user); got != access.ReadWriteAccess {
		t.Errorf("access to matched repository = %s, want %s", got, access.ReadWriteAccess)
	}
	for _, caller := range []proto.User{user, proto.UserFromContext(s.ctx), certificateIdentity("admin", "role:admin")} {
		if got := s.be.AccessLevelForUser(ctx, request, caller); got != access.NoAccess {
			t.Errorf("%s access with a different name = %s, want %s", caller.Username(), got, access.NoAccess)
		}
	}
}

func TestPublicRepositoryReadAccessForNonCollaborator(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	user := s.createTestUser(t, "reader")
	for _, anon := range []access.AccessLevel{access.NoAccess, access.ReadWriteAccess} {
		if err := s.be.SetAnonAccess(s.ctx, anon); err != nil {
			t.Fatal(err)
		}
		if got := s.be.AccessLevelForUser(s.ctx, "repo", user); got != access.ReadOnlyAccess {
			t.Errorf("anon-access %s: access = %s, want %s", anon, got, access.ReadOnlyAccess)
		}
	}
}

// Signed-in users who are not collaborators, and anonymous users, have no
// access to a private repository, whatever the anonymous access setting.
func TestPrivateRepositoryRefusesNonCollaborators(t *testing.T) {
	for _, anon := range []access.AccessLevel{access.NoAccess, access.ReadOnlyAccess, access.ReadWriteAccess} {
		t.Run("anonymous "+anon.String(), func(t *testing.T) {
			s := newTestServer(t)
			s.createTestRepo(t, "repo", proto.RepositoryOptions{Private: true})
			stranger := s.createTestUser(t, "stranger")
			if err := s.be.SetAnonAccess(s.ctx, anon); err != nil {
				t.Fatal(err)
			}

			if got := s.be.AccessLevelForUser(s.ctx, "repo", stranger); got != access.NoAccess {
				t.Errorf("signed-in non-collaborator: access = %s, want no-access", got)
			}
			if got := s.be.AccessLevelForUser(s.ctx, "repo", nil); got != access.NoAccess {
				t.Errorf("anonymous: access = %s, want no-access", got)
			}
		})
	}
}

// A certificate identity's access comes from its principals alone, also when
// a database user with the same name is a collaborator on the repository.
func TestCertificateLevelIgnoresCollaboratorEntry(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{Private: true})
	s.createTestUser(t, "collab")
	if err := s.be.AddCollaborator(s.ctx, "repo", "collab", access.NoAccess); err != nil {
		t.Fatal(err)
	}
	if err := s.be.SetAnonAccess(s.ctx, access.ReadWriteAccess); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name       string
		principals []string
		want       access.AccessLevel
	}{
		{"no principals", nil, access.NoAccess},
		{"repository read principal", []string{"repo:repo:read"}, access.ReadOnlyAccess},
		{"repository write principal", []string{"repo:repo:write"}, access.ReadWriteAccess},
	} {
		t.Run(tt.name, func(t *testing.T) {
			identity := certificateIdentity("collab", tt.principals...)
			if got := s.be.AccessLevelForUser(s.ctx, "repo", identity); got != tt.want {
				t.Errorf("access = %s, want %s", got, tt.want)
			}
		})
	}
}
