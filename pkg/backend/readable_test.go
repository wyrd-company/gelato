package backend

import (
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/proto"
)

// Readable returns a repository only to a caller who may read it, so a
// private repository and a missing one look the same, while the level still
// says whether a missing name may be created.
func TestReadable(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "secret", proto.RepositoryOptions{Private: true})
	s.createTestRepo(t, "public", proto.RepositoryOptions{})
	stranger := s.createTestUser(t, "stranger")
	collab := s.createTestUser(t, "collab")
	reader := s.createTestUser(t, "reader")
	if err := s.be.AddCollaborator(s.ctx, "secret", "collab", access.NoAccess); err != nil {
		t.Fatal(err)
	}
	if err := s.be.AddCollaborator(s.ctx, "secret", "reader", access.ReadOnlyAccess); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name     string
		user     proto.User
		repo     string
		readable bool
		level    access.AccessLevel
	}{
		{"anonymous, private", nil, "secret", false, access.NoAccess},
		{"anonymous, missing", nil, "ghost", false, access.ReadOnlyAccess},
		{"anonymous, public", nil, "public", true, access.ReadOnlyAccess},
		{"stranger, private", stranger, "secret", false, access.NoAccess},
		{"stranger, missing", stranger, "ghost", false, access.ReadWriteAccess},
		{"stranger, public", stranger, "public", true, access.ReadOnlyAccess},
		{"no-access collaborator, private", collab, "secret", false, access.NoAccess},
		{"no-access collaborator, missing", collab, "ghost", false, access.ReadWriteAccess},
		{"read-only collaborator, private", reader, "secret", true, access.ReadOnlyAccess},
		{"owner, private", proto.UserFromContext(s.ctx), "secret", true, access.AdminAccess},
		{"certificate without principal, private", certificateIdentity("cert"), "secret", false, access.NoAccess},
		{"certificate without principal, missing", certificateIdentity("cert"), "ghost", false, access.NoAccess},
		{"certificate with read principal, private", certificateIdentity("cert", "repo:secret:read"), "secret", true, access.ReadOnlyAccess},
		{"certificate with write principal, missing", certificateIdentity("cert", "repo:ghost:write"), "ghost", false, access.ReadWriteAccess},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, level := s.be.Readable(s.ctx, tt.repo, tt.user)
			if got := r != nil; got != tt.readable {
				t.Errorf("repository returned = %t, want %t", got, tt.readable)
			}
			if r != nil && r.Name() != tt.repo {
				t.Errorf("repository = %q, want %q", r.Name(), tt.repo)
			}
			if level != tt.level {
				t.Errorf("level = %s, want %s", level, tt.level)
			}
			if got := s.be.AccessLevelForUser(s.ctx, tt.repo, tt.user); got != level {
				t.Errorf("AccessLevelForUser = %s, Readable level = %s", got, level)
			}
		})
	}
}

// Readable decides about the repository it looked up, not about one a request
// already carries for another name.
func TestReadableIgnoresRepositoryOfAnotherName(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "secret", proto.RepositoryOptions{Private: true})
	public := s.createTestRepo(t, "public", proto.RepositoryOptions{})
	stranger := s.createTestUser(t, "stranger")

	ctx := proto.WithRepositoryContext(s.ctx, public)
	for _, name := range []string{"secret", "ghost"} {
		if r, _ := s.be.Readable(ctx, name, stranger); r != nil {
			t.Errorf("Readable(%s) = %s, want none", name, r.Name())
		}
		if r, _ := s.be.Readable(ctx, name, nil); r != nil {
			t.Errorf("anonymous Readable(%s) = %s, want none", name, r.Name())
		}
	}
}

// A repository that cannot be read is not returned and grants no access, so
// a writer cannot create over it either.
func TestReadableRefusesUnreadableRepository(t *testing.T) {
	s := newUnreadableServer(t)
	s.repos.Store(true)
	for _, user := range []proto.User{nil, s.stranger, proto.UserFromContext(s.ctx)} {
		r, level := s.be.Readable(s.ctx, "open", user)
		if r != nil || level != access.NoAccess {
			t.Errorf("Readable(open) = %v, %s, want none, no-access", r, level)
		}
	}
}

// ReadableByPublicKey decides the level as AccessLevelByPublicKey does: a
// certificate identity in the context by its principals, otherwise by the
// key's account, or anonymously.
func TestReadableByPublicKey(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "secret", proto.RepositoryOptions{Private: true})
	s.createTestRepo(t, "public", proto.RepositoryOptions{})

	for _, tt := range []struct {
		name     string
		user     proto.User
		repo     string
		readable bool
	}{
		{"unknown key, private", nil, "secret", false},
		{"unknown key, missing", nil, "ghost", false},
		{"unknown key, public", nil, "public", true},
		{"certificate without principal, private", certificateIdentity("cert"), "secret", false},
		{"certificate without principal, public", certificateIdentity("cert"), "public", false},
		{"certificate with read principal, private", certificateIdentity("cert", "repo:secret:read"), "secret", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := proto.WithUserContext(s.ctx, tt.user)
			r, level := s.be.ReadableByPublicKey(ctx, tt.repo, nil)
			if got := r != nil; got != tt.readable {
				t.Errorf("repository returned = %t, want %t", got, tt.readable)
			}
			if got := s.be.AccessLevelByPublicKey(ctx, tt.repo, nil); got != level {
				t.Errorf("AccessLevelByPublicKey = %s, ReadableByPublicKey level = %s", got, level)
			}
		})
	}
}
