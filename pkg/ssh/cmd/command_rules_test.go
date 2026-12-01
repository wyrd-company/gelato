package cmd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"

	"charm.land/ssh"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/proto"
	gossh "golang.org/x/crypto/ssh"
)

// commandRule is the access a repository command needs.
func commandRule(args []string) access.AccessLevel {
	switch args[0] {
	case "webhook":
		return access.AdminAccess
	case "delete", "rename", "collab":
		return access.ReadWriteAccess
	case "branch", "tag":
		if args[1] == "list" || args[1] == "default" && len(args) == 3 {
			return access.ReadOnlyAccess
		}
		return access.ReadWriteAccess
	case "description", "project-name", "private", "hidden", "mirror":
		if len(args) == 2 || args[0] == "private" && args[2] == "notabool" {
			return access.ReadOnlyAccess
		}
		return access.ReadWriteAccess
	}
	return access.ReadOnlyAccess
}

// configuredKeyCtx returns h's context for a session with a new key that is
// a configured admin key. With account set, the key belongs to that account,
// which is not an admin; without it, the key belongs to no account.
func configuredKeyCtx(t *testing.T, h *collabHarness, account string) context.Context {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := gossh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.FromContext(h.ctx)
	cfg.InitialAdminKeys = append(cfg.InitialAdminKeys, strings.TrimSpace(string(gossh.MarshalAuthorizedKey(pk))))
	ctx := context.WithValue(h.ctx, ssh.ContextKeyPublicKey, pk) //nolint:staticcheck
	if account != "" {
		user, err := h.be.CreateUser(h.ctx, account, proto.UserOptions{PublicKeys: []gossh.PublicKey{pk}})
		if err != nil {
			t.Fatal(err)
		}
		ctx = proto.WithUserContext(ctx, user)
	}
	return ctx
}

// A server admin has admin access for every repository command, on private
// and public repositories: the holder of a configured admin key, whether the
// key belongs to no account or to an account that is not an admin, and a
// database admin account.
func TestRepositoryCommandAccessRules(t *testing.T) {
	for _, caller := range []struct {
		name  string
		setup func(*testing.T, *collabHarness) context.Context
	}{
		{
			name:  "configured admin key without an account",
			setup: func(t *testing.T, h *collabHarness) context.Context { return configuredKeyCtx(t, h, "") },
		},
		{
			name:  "configured admin key of an account that is not an admin",
			setup: func(t *testing.T, h *collabHarness) context.Context { return configuredKeyCtx(t, h, "keyholder") },
		},
		{
			name: "database admin account",
			setup: func(t *testing.T, h *collabHarness) context.Context {
				ctx, _ := withKey(t, h.userCtx(t, "root", true))
				return ctx
			},
		},
	} {
		for _, private := range []bool{true, false} {
			visibility := "public"
			if private {
				visibility = "private"
			}
			t.Run(caller.name+"/"+visibility, func(t *testing.T) {
				for _, args := range repoScopedCommands {
					// Each command runs on a fresh repository, so that
					// one that changes or removes it leaves the others
					// their own.
					h := newCollabHarness(t, private)
					ctx := caller.setup(t, h)
					if err := h.be.SetAnonAccess(h.ctx, access.ReadOnlyAccess); err != nil {
						t.Fatal(err)
					}

					cmd := withRepoName(args, collabTestRepo)
					_, _, err := runRepoOutput(ctx, cmd...)
					if errors.Is(err, proto.ErrUnauthorized) || errors.Is(err, proto.ErrRepoNotFound) {
						t.Errorf("%s with admin access for a command that needs %s: error %v, want not refused",
							strings.Join(cmd, " "), commandRule(args), err)
					}
				}
			})
		}
	}
}

// Renaming a repository follows the rule for creating one at the new name:
// for every caller who may change the repository, the rename is refused
// exactly when creating a repository under the new name is.
func TestRenameDestinationFollowsTheCreateRule(t *testing.T) {
	for _, caller := range []struct {
		name  string
		setup func(*testing.T, *collabHarness) context.Context
	}{
		{"configured admin key of an account that is not an admin", func(t *testing.T, h *collabHarness) context.Context {
			ctx := configuredKeyCtx(t, h, "keyholder")
			h.addCollab(t, "keyholder", access.ReadWriteAccess)
			return ctx
		}},
		{"read-write collaborator", collaboratorCaller(access.ReadWriteAccess)},
		{"database admin account", func(t *testing.T, h *collabHarness) context.Context {
			ctx, _ := withKey(t, h.userCtx(t, "root", true))
			return ctx
		}},
		{"certificate with a write principal", certificateCaller("repo:"+collabTestRepo+":write", "repo:fresh:write")},
	} {
		for _, dest := range []string{"fresh", "public", "secret", "fresh.git.git", "fresh.git.git.git"} {
			t.Run(caller.name+"/"+dest, func(t *testing.T) {
				// Each command runs on its own server, so that neither
				// sees what the other did.
				decide := func(args ...string) error {
					h := newCollabHarness(t, true)
					for name, private := range map[string]bool{"public": false, "secret": true} {
						if _, err := h.be.CreateRepository(h.ownerCtx, name, proto.UserFromContext(h.ownerCtx), proto.RepositoryOptions{Private: private}); err != nil {
							t.Fatal(err)
						}
					}
					ctx := caller.setup(t, h)
					_, _, err := runRepoOutput(ctx, args...)
					return err
				}
				createErr := decide("create", dest)
				renameErr := decide("rename", collabTestRepo, dest)
				if errors.Is(createErr, proto.ErrUnauthorized) != errors.Is(renameErr, proto.ErrUnauthorized) {
					t.Errorf("create %s: %v; rename to it: %v; want both refused or both not", dest, createErr, renameErr)
				}
			})
		}
	}
}
