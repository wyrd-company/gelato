package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/proto"
)

// changesRepository reports whether a repository command changes the
// repository or its settings, or creates one.
func changesRepository(args []string) bool {
	switch args[0] {
	case "create", "import", "delete", "rename":
		return true
	case "branch":
		return args[1] == "delete" || args[1] == "default" && len(args) == 4
	case "tag":
		return args[1] == "delete"
	case "collab":
		return args[1] != "list"
	case "description", "project-name", "private", "hidden", "mirror":
		return len(args) > 2 && !(args[0] == "private" && args[2] == "notabool")
	}
	return false
}

// Whatever anonymous access allows, an anonymous caller, with no key or with
// a key that belongs to no account, cannot change a public repository or its
// settings, create a repository or administer one by command, and the server
// is left as it was. Commands that only read work as the anonymous access
// level sets. Signed-in callers, with a plain key or a certificate, are
// decided by their own access, as before.
func TestRepositoryChangesNeedAnIdentifiedCaller(t *testing.T) {
	t.Parallel()
	type caller struct {
		name      string
		anonymous bool
		// level is the caller's level on the test repository, given
		// the anonymous access level.
		level func(anon access.AccessLevel) access.AccessLevel
		// canCreate is whether the caller may create a repository
		// named "fresh" or "other".
		canCreate bool
		setup     func(*testing.T, *collabHarness) context.Context
	}
	anonLevel := func(anon access.AccessLevel) access.AccessLevel { return anon }
	fixed := func(level access.AccessLevel) func(access.AccessLevel) access.AccessLevel {
		return func(access.AccessLevel) access.AccessLevel { return level }
	}
	callers := []caller{
		{
			name:      "anonymous without a key",
			anonymous: true,
			level:     anonLevel,
			setup:     func(_ *testing.T, h *collabHarness) context.Context { return h.ctx },
		},
		{
			name:      "anonymous with a key that belongs to no account",
			anonymous: true,
			level:     anonLevel,
			setup: func(t *testing.T, h *collabHarness) context.Context {
				ctx, _ := withKey(t, h.ctx)
				return ctx
			},
		},
		{
			name:      "read-write collaborator with a plain key",
			level:     fixed(access.ReadWriteAccess),
			canCreate: true,
			setup: func(t *testing.T, h *collabHarness) context.Context {
				ctx, _ := withKey(t, collaboratorCaller(access.ReadWriteAccess)(t, h))
				return ctx
			},
		},
		{
			name:      "account with a plain key and no collaborator entry",
			level:     fixed(access.ReadOnlyAccess),
			canCreate: true,
			setup: func(t *testing.T, h *collabHarness) context.Context {
				ctx, _ := withKey(t, h.userCtx(t, "caller", false))
				return ctx
			},
		},
		{
			name:      "certificate with write principals",
			level:     fixed(access.ReadWriteAccess),
			canCreate: true,
			setup:     certificateCaller("repo:"+collabTestRepo+":write", "repo:fresh:write", "repo:other:write"),
		},
		{
			name:  "certificate with a read principal",
			level: fixed(access.ReadOnlyAccess),
			setup: certificateCaller("repo:" + collabTestRepo + ":read"),
		},
	}

	for _, anon := range []access.AccessLevel{access.ReadOnlyAccess, access.ReadWriteAccess, access.AdminAccess} {
		for _, c := range callers {
			// A signed-in caller's level does not depend on anonymous
			// access: check them where it is highest.
			if !c.anonymous && anon != access.AdminAccess {
				continue
			}
			for _, args := range adminCommands {
				t.Run(anon.String()+"/"+c.name+"/"+strings.Join(args, " "), func(t *testing.T) {
					t.Parallel()
					h := newAdminHarness(t, false)
					if err := h.be.SetAnonAccess(h.ctx, anon); err != nil {
						t.Fatal(err)
					}
					ctx := c.setup(t, h)
					before := serverState(t, h, ctx)

					need := commandRule(args)
					level := c.level(anon)
					wantRefused := level < need
					switch {
					case c.anonymous && (changesRepository(args) || need == access.AdminAccess):
						wantRefused = true
					case args[0] == "create" || args[0] == "rename":
						wantRefused = wantRefused || !c.canCreate
					}

					cmd := withRepoName(args, collabTestRepo)
					_, _, err := runRepoOutput(ctx, cmd...)
					refused := errors.Is(err, proto.ErrUnauthorized)
					if refused != wantRefused {
						t.Fatalf("%s at %s for a command that needs %s: error %v, want refused %t",
							strings.Join(cmd, " "), level, need, err, wantRefused)
					}
					if refused {
						if after := serverState(t, h, ctx); after != before {
							t.Errorf("%s was refused but changed the server:\n%s\nwant:\n%s", strings.Join(cmd, " "), after, before)
						}
					}
				})
			}
		}
	}
}
