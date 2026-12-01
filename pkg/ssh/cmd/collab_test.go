package cmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"testing"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	gossh "golang.org/x/crypto/ssh"
)

const collabTestRepo = "shared"

// collabLevels are the collaborator levels the tests grant and remove, lowest
// first, with the short names used in fixture usernames.
var collabLevels = []struct {
	short string
	level access.AccessLevel
}{
	{"none", access.NoAccess},
	{"ro", access.ReadOnlyAccess},
	{"rw", access.ReadWriteAccess},
	{"admin", access.AdminAccess},
}

// collabCaller is someone who runs the collaborator commands on the test
// repository.
type collabCaller struct {
	name string
	// setup makes the caller in h and returns a context signed in as them.
	setup func(t *testing.T, h *collabHarness) context.Context
	// admin is set for server admins, who may change every entry.
	admin bool
	// level is the caller's access level on the repository.
	level access.AccessLevel
	// refused, when it returns an error, is the error every change gets
	// before levels are compared.
	refused func(private bool) error
}

func collabCallers() []collabCaller {
	unauthorized := func(bool) error { return proto.ErrUnauthorized }
	return []collabCaller{
		{
			name:    "read-only collaborator",
			setup:   collaboratorCaller(access.ReadOnlyAccess),
			level:   access.ReadOnlyAccess,
			refused: unauthorized,
		},
		{
			name:  "read-write collaborator",
			setup: collaboratorCaller(access.ReadWriteAccess),
			level: access.ReadWriteAccess,
		},
		{
			name:  "admin collaborator",
			setup: collaboratorCaller(access.AdminAccess),
			level: access.AdminAccess,
		},
		{
			name: "repository owner",
			setup: func(_ *testing.T, h *collabHarness) context.Context {
				return h.ownerCtx
			},
			level: access.AdminAccess,
		},
		{
			name: "server admin",
			setup: func(t *testing.T, h *collabHarness) context.Context {
				return h.userCtx(t, "caller", true)
			},
			admin: true,
			level: access.AdminAccess,
		},
		{
			name:    "certificate with repository read principal",
			setup:   certificateCaller("repo:" + collabTestRepo + ":read"),
			level:   access.ReadOnlyAccess,
			refused: unauthorized,
		},
		{
			name:  "certificate with repository write principal",
			setup: certificateCaller("repo:" + collabTestRepo + ":write"),
			level: access.ReadWriteAccess,
		},
		{
			name:  "certificate with global write principal",
			setup: certificateCaller("access-level:write"),
			level: access.ReadWriteAccess,
		},
		{
			name:  "certificate with repository admin principal",
			setup: certificateCaller("repo:" + collabTestRepo + ":admin"),
			level: access.AdminAccess,
		},
		{
			name:  "certificate with admin role",
			setup: certificateCaller("role:admin"),
			admin: true,
			level: access.AdminAccess,
		},
		{
			// Anonymous read-write access lets a caller with no account
			// reach the collaborator commands on a public repository, but
			// changing collaborators needs a signed-in caller.
			name: "anonymous caller with read-write anonymous access",
			setup: func(t *testing.T, h *collabHarness) context.Context {
				if err := h.be.SetAnonAccess(h.ctx, access.ReadWriteAccess); err != nil {
					t.Fatal(err)
				}
				return h.ctx
			},
			level: access.ReadWriteAccess,
			refused: func(private bool) error {
				if private {
					return proto.ErrRepoNotFound
				}
				return proto.ErrUnauthorized
			},
		},
	}
}

func collaboratorCaller(level access.AccessLevel) func(*testing.T, *collabHarness) context.Context {
	return func(t *testing.T, h *collabHarness) context.Context {
		ctx := h.userCtx(t, "caller", false)
		h.addCollab(t, "caller", level)
		return ctx
	}
}

func certificateCaller(principals ...string) func(*testing.T, *collabHarness) context.Context {
	return func(t *testing.T, h *collabHarness) context.Context {
		t.Helper()
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := gossh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		cert := &gossh.Certificate{
			Key:             signer.PublicKey(),
			CertType:        gossh.UserCert,
			KeyId:           "caller",
			ValidPrincipals: append([]string{"user:caller"}, principals...),
		}
		return proto.WithUserContext(h.ctx, certauth.NewIdentity(cert))
	}
}

// collabHarness is a backend on a fresh SQLite database with the test
// repository, owned by "owner".
type collabHarness struct {
	ctx      context.Context
	be       *backend.Backend
	ownerCtx context.Context
}

func newCollabHarness(t *testing.T, private bool) *collabHarness {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}

	ctx := config.WithContext(context.Background(), cfg)
	ctx = log.WithContext(ctx, log.New(io.Discard))
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	ctx = db.WithContext(ctx, dbx)
	ds := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, ds)
	be := backend.New(ctx, cfg, dbx, ds)
	ctx = backend.WithContext(ctx, be)

	h := &collabHarness{ctx: ctx, be: be}
	h.ownerCtx = h.userCtx(t, "owner", false)
	if _, err := be.CreateRepository(h.ownerCtx, collabTestRepo, proto.UserFromContext(h.ownerCtx), proto.RepositoryOptions{Private: private}); err != nil {
		t.Fatal(err)
	}
	return h
}

// userCtx creates a database user and returns a context signed in as them.
func (h *collabHarness) userCtx(t *testing.T, username string, admin bool) context.Context {
	t.Helper()
	user, err := h.be.CreateUser(h.ctx, username, proto.UserOptions{Admin: admin})
	if err != nil {
		t.Fatal(err)
	}
	return proto.WithUserContext(h.ctx, user)
}

// addCollab makes username a collaborator at level, as the owner.
func (h *collabHarness) addCollab(t *testing.T, username string, level access.AccessLevel) {
	t.Helper()
	if err := h.be.AddCollaborator(h.ownerCtx, collabTestRepo, username, level); err != nil {
		t.Fatal(err)
	}
}

// collabEntry returns username's collaborator level on the test repository,
// or -1 when they are not a collaborator.
func (h *collabHarness) collabEntry(t *testing.T, username string) access.AccessLevel {
	t.Helper()
	level, ok, err := h.be.IsCollaborator(h.ctx, collabTestRepo, username)
	if errors.Is(err, db.ErrRecordNotFound) || (err == nil && !ok) {
		return -1
	}
	if err != nil {
		t.Fatal(err)
	}
	return level
}

// showEntry describes a collaborator level returned by collabEntry.
func showEntry(level access.AccessLevel) string {
	if level < 0 {
		return "no entry"
	}
	return level.String()
}

// runCollab runs a `repo collab` subcommand in ctx. A panic is returned as an
// error, so that a failing case reports its result instead of stopping the
// test binary.
func runCollab(ctx context.Context, args ...string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	c := RepoCommand()
	c.SetOut(&bytes.Buffer{})
	c.SetErr(&bytes.Buffer{})
	c.SetArgs(append([]string{"collab"}, args...))
	return c.ExecuteContext(ctx)
}

// TestCollaboratorChangesAreLimitedToCallerAccess checks, for each kind of
// caller on public and private repositories, which collaborator entries the
// caller may add, change and remove. Server admins may change every entry.
// Other signed-in callers who may manage collaborators may give levels up to
// their own and change or remove entries up to their own level.
func TestCollaboratorChangesAreLimitedToCallerAccess(t *testing.T) {
	for _, private := range []bool{false, true} {
		visibility := "public"
		if private {
			visibility = "private"
		}
		for _, caller := range collabCallers() {
			t.Run(visibility+"/"+caller.name, func(t *testing.T) {
				h := newCollabHarness(t, private)
				ctx := caller.setup(t, h)

				var refused error
				if caller.refused != nil {
					refused = caller.refused(private)
				}
				// outcome is the error a change at level gets: nil when
				// allowed.
				outcome := func(level access.AccessLevel) error {
					switch {
					case refused != nil:
						return refused
					case caller.admin || level <= caller.level:
						return nil
					default:
						return proto.ErrExceedsAccessLevel
					}
				}

				// Fixtures for every case, made by the owner before the
				// caller runs any command.
				for _, from := range collabLevels {
					h.userCtx(t, "new-"+from.short, false)
					h.userCtx(t, "rm-"+from.short, false)
					h.addCollab(t, "rm-"+from.short, from.level)
					h.userCtx(t, "ow-"+from.short, false)
					h.addCollab(t, "ow-"+from.short, from.level)
					for _, to := range collabLevels {
						name := "chg-" + from.short + "-" + to.short
						h.userCtx(t, name, false)
						h.addCollab(t, name, from.level)
					}
				}

				for _, lv := range collabLevels {
					t.Run("add at "+lv.level.String(), func(t *testing.T) {
						name := "new-" + lv.short
						want := outcome(lv.level)
						err := runCollab(ctx, "add", collabTestRepo, name, lv.level.String())
						if !errors.Is(err, want) {
							t.Errorf("add %s at %s: got error %v, want %v", name, lv.level, err, want)
						}
						wantEntry := access.AccessLevel(-1)
						if want == nil {
							wantEntry = lv.level
						}
						if got := h.collabEntry(t, name); got != wantEntry {
							t.Errorf("%s entry after add: got %s, want %s", name, showEntry(got), showEntry(wantEntry))
						}
					})

					t.Run("remove from "+lv.level.String(), func(t *testing.T) {
						name := "rm-" + lv.short
						want := outcome(lv.level)
						err := runCollab(ctx, "remove", collabTestRepo, name)
						if !errors.Is(err, want) {
							t.Errorf("remove %s: got error %v, want %v", name, err, want)
						}
						wantEntry := lv.level
						if want == nil {
							wantEntry = -1
						}
						if got := h.collabEntry(t, name); got != wantEntry {
							t.Errorf("%s entry after remove: got %s, want %s", name, showEntry(got), showEntry(wantEntry))
						}
					})

					// Adding a collaborator who already has an entry never
					// replaces it. An entry above the caller's level is
					// refused before the duplicate is found.
					t.Run("add over "+lv.level.String(), func(t *testing.T) {
						name := "ow-" + lv.short
						want := outcome(lv.level)
						if want == nil {
							want = proto.ErrCollaboratorExist
						}
						err := runCollab(ctx, "add", collabTestRepo, name, access.NoAccess.String())
						if !errors.Is(err, want) {
							t.Errorf("add over %s: got error %v, want %v", name, err, want)
						}
						if got := h.collabEntry(t, name); got != lv.level {
							t.Errorf("%s entry after add over it: got %s, want %s", name, showEntry(got), showEntry(lv.level))
						}
					})

					// Changing a level is a removal followed by an add.
					for _, to := range collabLevels {
						t.Run("change from "+lv.level.String()+" to "+to.level.String(), func(t *testing.T) {
							name := "chg-" + lv.short + "-" + to.short
							wantRemove := outcome(lv.level)
							err := runCollab(ctx, "remove", collabTestRepo, name)
							if !errors.Is(err, wantRemove) {
								t.Errorf("remove %s: got error %v, want %v", name, err, wantRemove)
							}
							if wantRemove != nil {
								if got := h.collabEntry(t, name); got != lv.level {
									t.Errorf("%s entry after refused removal: got %s, want %s", name, showEntry(got), showEntry(lv.level))
								}
								return
							}

							wantAdd := outcome(to.level)
							err = runCollab(ctx, "add", collabTestRepo, name, to.level.String())
							if !errors.Is(err, wantAdd) {
								t.Errorf("add %s at %s: got error %v, want %v", name, to.level, err, wantAdd)
							}
							wantEntry := access.AccessLevel(-1)
							if wantAdd == nil {
								wantEntry = to.level
							}
							if got := h.collabEntry(t, name); got != wantEntry {
								t.Errorf("%s entry after change: got %s, want %s", name, showEntry(got), showEntry(wantEntry))
							}
						})
					}
				}

				// The caller's own access is unchanged by any of it.
				if user := proto.UserFromContext(ctx); user != nil {
					if got := h.be.AccessLevelForUser(h.ctx, collabTestRepo, user); got != caller.level {
						t.Errorf("caller's access level afterwards: got %v, want %v", got, caller.level)
					}
				}
			})
		}
	}
}

// TestCollaboratorChangesOnMissingRepository checks that a collaborator
// change on a repository that does not exist gets "repository not found",
// whatever level it asks for, as a private repository the caller cannot see
// does.
func TestCollaboratorChangesOnMissingRepository(t *testing.T) {
	h := newCollabHarness(t, true)
	ctx := h.userCtx(t, "caller", false)
	h.userCtx(t, "target", false)

	for _, args := range [][]string{
		{"add", "missing", "target", access.AdminAccess.String()},
		{"add", "missing", "target", access.ReadOnlyAccess.String()},
		{"remove", "missing", "target"},
		{"add", collabTestRepo, "target", access.AdminAccess.String()},
		{"remove", collabTestRepo, "target"},
	} {
		if err := runCollab(ctx, args...); !errors.Is(err, proto.ErrRepoNotFound) {
			t.Errorf("collab %v: got error %v, want %v", args, err, proto.ErrRepoNotFound)
		}
	}
}
