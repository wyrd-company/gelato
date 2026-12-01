package backend

import (
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/proto"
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
		{"global write and repository read", []string{"access-level:write", "repo:team/repo:read"}, access.ReadWriteAccess, access.ReadWriteAccess},
		{"global write and repository none", []string{"access-level:write", "repo:team/repo:none"}, access.NoAccess, access.ReadWriteAccess},
		{"repository no-access and global write", []string{"repo:team/repo:no-access", "access-level:write"}, access.NoAccess, access.ReadWriteAccess},
		{"repository none and other repository write", []string{"repo:team/repo:none", "repo:team/other:write"}, access.NoAccess, access.ReadWriteAccess},
		{"repository none and repository write", []string{"repo:team/repo:none", "repo:team/repo:write"}, access.ReadWriteAccess, access.NoAccess},
		{"repository write and repository none", []string{"repo:team/repo:write", "repo:team/repo:none"}, access.ReadWriteAccess, access.NoAccess},
		{"global write, repository none and repository read", []string{"access-level:write", "repo:team/repo:none", "repo:team/repo:read"}, access.ReadOnlyAccess, access.ReadWriteAccess},
		{"server admin role and repository none", []string{"role:admin", "repo:team/repo:none"}, access.AdminAccess, access.AdminAccess},
		{"global admin and repository none", []string{"access-level:admin", "repo:team/repo:none"}, access.AdminAccess, access.AdminAccess},
		{"repository none and anonymous read", []string{"repo:team/repo:none"}, access.NoAccess, access.NoAccess},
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
	if got := s.be.AccessLevelForUser(s.ctx, "team/repo", nil); got != access.ReadOnlyAccess {
		t.Errorf("AccessLevelForUser(anonymous) = %s, want %s", got, access.ReadOnlyAccess)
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
