package backend

import (
	"fmt"
	"testing"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
	"github.com/wyrd-company/gelato/pkg/webhook"
)

// Every kind of webhook event can be made for a caller with no stored user,
// such as the holder of a configured admin key that belongs to no user, and
// its sender is then empty: ID 0 and no username. A stored user, or a user
// authenticated with a certificate, is the sender of the events they cause.
func TestWebhookEventSender(t *testing.T) {
	s := newTestServer(t)
	repo := s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	commit := test.Commit(t, s.be.repoPath("repo"), "refs/heads/main", "first", map[string]string{"README.md": "# repo\n"})
	s.createTestUser(t, "collab")
	if err := s.be.AddCollaborator(s.ctx, "repo", "collab", access.ReadWriteAccess); err != nil {
		t.Fatal(err)
	}

	events := []struct {
		name string
		make func(proto.User) (webhook.Common, error)
	}{
		{"repository", func(u proto.User) (webhook.Common, error) {
			e, err := webhook.NewRepositoryEvent(s.ctx, u, repo, webhook.RepositoryEventActionRename)
			return e.Common, err
		}},
		{"collaborator", func(u proto.User) (webhook.Common, error) {
			e, err := webhook.NewCollaboratorEvent(s.ctx, u, repo, "collab", webhook.CollaboratorEventAdded)
			return e.Common, err
		}},
		{"push", func(u proto.User) (webhook.Common, error) {
			e, err := webhook.NewPushEvent(s.ctx, u, repo, "refs/heads/main", git.ZeroID, commit)
			return e.Common, err
		}},
		{"branch_tag", func(u proto.User) (webhook.Common, error) {
			e, err := webhook.NewBranchTagEvent(s.ctx, u, repo, "refs/heads/main", commit, git.ZeroID)
			return e.Common, err
		}},
	}

	admin := proto.UserFromContext(s.ctx)
	cert := certificateIdentity("cert", "access-level:write")
	for _, caller := range []struct {
		name string
		user proto.User
		want webhook.User
	}{
		{"no stored user", nil, webhook.User{}},
		{"stored user", admin, webhook.User{ID: admin.ID(), Username: "admin"}},
		{"certificate", cert, webhook.User{ID: cert.ID(), Username: "cert"}},
	} {
		for _, event := range events {
			t.Run(caller.name+"/"+event.name, func(t *testing.T) {
				var (
					got webhook.Common
					err error
				)
				func() {
					defer func() {
						if r := recover(); r != nil {
							err = fmt.Errorf("panic: %v", r)
						}
					}()
					got, err = event.make(caller.user)
				}()
				if err != nil {
					t.Fatalf("making the event: %v", err)
				}
				if got.Sender != caller.want {
					t.Errorf("sender = %+v, want %+v", got.Sender, caller.want)
				}
			})
		}
	}
}
