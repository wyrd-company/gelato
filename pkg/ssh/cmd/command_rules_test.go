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

// commandRule is the access a repository command needs, and whether a
// configured admin key makes its holder a server admin for it whatever
// their account: only for the commands that need admin access to the
// repository.
func commandRule(args []string) (need access.AccessLevel, configuredKeyIsAdmin bool) {
	switch args[0] {
	case "webhook":
		return access.AdminAccess, true
	case "delete", "rename", "collab":
		return access.ReadWriteAccess, false
	case "branch", "tag":
		if args[1] == "list" || args[1] == "default" && len(args) == 3 {
			return access.ReadOnlyAccess, false
		}
		return access.ReadWriteAccess, false
	case "description", "project-name", "private", "hidden", "mirror":
		if len(args) == 2 || args[0] == "private" && args[2] == "notabool" {
			return access.ReadOnlyAccess, false
		}
		return access.ReadWriteAccess, false
	}
	return access.ReadOnlyAccess, false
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

// Each repository command keeps the access rule it had before the
// repository gate: a configured admin key counts as a server admin only for
// the commands that need admin access to the repository; for the others the
// key's holder has their account's level, or the anonymous level when the
// key belongs to no account. A database admin account has admin access
// everywhere.
func TestRepositoryCommandsKeepTheirAccessRules(t *testing.T) {
	for _, caller := range []struct {
		name string
		// level is the caller's level for a command a configured key
		// does not make them admin for.
		level func(private bool) access.AccessLevel
		// configuredKey is whether the caller holds a configured admin key.
		configuredKey bool
		setup         func(*testing.T, *collabHarness) context.Context
	}{
		{
			name: "configured admin key without an account",
			level: func(private bool) access.AccessLevel {
				if private {
					return access.NoAccess
				}
				return access.ReadOnlyAccess
			},
			configuredKey: true,
			setup:         func(t *testing.T, h *collabHarness) context.Context { return configuredKeyCtx(t, h, "") },
		},
		{
			name: "configured admin key of an account that is not an admin",
			level: func(private bool) access.AccessLevel {
				if private {
					return access.NoAccess
				}
				return access.ReadOnlyAccess
			},
			configuredKey: true,
			setup:         func(t *testing.T, h *collabHarness) context.Context { return configuredKeyCtx(t, h, "keyholder") },
		},
		{
			name:  "database admin account",
			level: func(bool) access.AccessLevel { return access.AdminAccess },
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

					need, configuredKeyIsAdmin := commandRule(args)
					level := caller.level(private)
					if caller.configuredKey && configuredKeyIsAdmin {
						level = access.AdminAccess
					}

					cmd := withRepoName(args, collabTestRepo)
					_, _, err := runRepoOutput(ctx, cmd...)
					refused := errors.Is(err, proto.ErrUnauthorized) || errors.Is(err, proto.ErrRepoNotFound)
					if want := level < need; refused != want {
						t.Errorf("%s with %s for a command that needs %s: error %v, want refused %t",
							strings.Join(cmd, " "), level, need, err, want)
					}
				}
			})
		}
	}
}
