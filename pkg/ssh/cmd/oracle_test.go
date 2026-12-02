package cmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/proto"
	gossh "golang.org/x/crypto/ssh"
)

// repoScopedCommands is every `repo` subcommand that names an existing
// repository, with REPO in place of its name.
var repoScopedCommands = [][]string{
	{"info", "REPO"},
	{"tree", "REPO"},
	{"tree", "REPO", "HEAD", "."},
	{"blob", "REPO", "README.md"},
	{"commit", "REPO", "HEAD"},
	{"branch", "list", "REPO"},
	{"branch", "default", "REPO"},
	{"branch", "default", "REPO", "main"},
	{"branch", "delete", "REPO", "main"},
	{"tag", "list", "REPO"},
	{"tag", "delete", "REPO", "v1"},
	{"delete", "REPO"},
	{"rename", "REPO", "other"},
	{"collab", "list", "REPO"},
	{"collab", "add", "REPO", "someone"},
	{"collab", "add", "REPO", "someone", "admin-access"},
	{"collab", "remove", "REPO", "someone"},
	{"description", "REPO"},
	{"description", "REPO", "new"},
	{"project-name", "REPO"},
	{"project-name", "REPO", "new"},
	{"private", "REPO"},
	{"private", "REPO", "false"},
	{"private", "REPO", "notabool"},
	{"hidden", "REPO"},
	{"hidden", "REPO", "true"},
	{"mirror", "REPO"},
	{"mirror", "REPO", "true"},
	{"webhook", "list", "REPO"},
	{"webhook", "create", "REPO", "https://example.com", "-e", "push"},
	{"webhook", "delete", "REPO", "1"},
	{"webhook", "update", "REPO", "1"},
	{"webhook", "deliveries", "list", "REPO", "1"},
	{"webhook", "deliveries", "redeliver", "REPO", "1", "00000000-0000-0000-0000-000000000000"},
	{"webhook", "deliveries", "get", "REPO", "1", "00000000-0000-0000-0000-000000000000"},
}

func withRepoName(args []string, name string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if a == "REPO" {
			a = name
		}
		out[i] = a
	}
	return out
}

// runRepoOutput runs a `repo` subcommand in ctx and returns what it printed. A
// panic is returned as an error, so that a failing case reports its result
// instead of stopping the test binary.
func runRepoOutput(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	var outBuf, errBuf bytes.Buffer
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
		stdout, stderr = outBuf.String(), errBuf.String()
	}()
	c := RepoCommand()
	// The SSH root command silences usage, so errors are the only output.
	c.SilenceUsage = true
	c.SilenceErrors = true
	c.SetOut(&outBuf)
	c.SetErr(&errBuf)
	c.SetArgs(args)
	err = c.ExecuteContext(ctx)
	return
}

// newOracleHarness is a collabHarness with, besides the test repository,
// private repositories "secret" and "broken" owned by "owner", and a user
// "someone". breakRepository makes "broken" unreadable.
func newOracleHarness(t *testing.T) *collabHarness {
	t.Helper()
	h := newCollabHarness(t, true)
	for _, name := range []string{"secret", "broken"} {
		if _, err := h.be.CreateRepository(h.ownerCtx, name, proto.UserFromContext(h.ownerCtx), proto.RepositoryOptions{Private: true}); err != nil {
			t.Fatal(err)
		}
	}
	h.userCtx(t, "someone", false)
	return h
}

// breakRepository removes the directory of the repository "broken", whose
// database entry stays, so that it cannot be read.
func breakRepository(t *testing.T, h *collabHarness) {
	t.Helper()
	cfg := config.FromContext(h.ctx)
	if err := os.RemoveAll(filepath.Join(cfg.DataPath, "repos", "broken.git")); err != nil {
		t.Fatal(err)
	}
}

// certificateCtx returns h's context signed in with a certificate for
// principals.
func certificateCtx(t *testing.T, h *collabHarness, principals ...string) context.Context {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := gossh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return proto.WithUserContext(h.ctx, certauth.NewIdentity(&gossh.Certificate{
		Key:             signer.PublicKey(),
		CertType:        gossh.UserCert,
		KeyId:           "cert",
		ValidPrincipals: append([]string{"user:cert"}, principals...),
	}))
}

// A caller who cannot read a repository gets the same answer from every
// repository command for a private repository, one that cannot be read, and
// one that does not exist: "unauthorized" when anonymous and "repository not
// found" when signed in. Nothing they run changes either repository.
func TestRepositoryCommandsAnswerPrivateAsMissing(t *testing.T) {
	for _, caller := range []struct {
		name  string
		anon  access.AccessLevel
		setup func(*testing.T, *collabHarness) context.Context
		want  error
	}{
		{"anonymous, anonymous access read-only", access.ReadOnlyAccess, func(_ *testing.T, h *collabHarness) context.Context { return h.ctx }, proto.ErrUnauthorized},
		{"anonymous, anonymous access read-write", access.ReadWriteAccess, func(_ *testing.T, h *collabHarness) context.Context { return h.ctx }, proto.ErrUnauthorized},
		{"anonymous, anonymous access admin", access.AdminAccess, func(_ *testing.T, h *collabHarness) context.Context { return h.ctx }, proto.ErrUnauthorized},
		{"signed-in user", access.ReadOnlyAccess, func(t *testing.T, h *collabHarness) context.Context { return h.userCtx(t, "stranger", false) }, proto.ErrRepoNotFound},
		{"signed-in user, anonymous access admin", access.AdminAccess, func(t *testing.T, h *collabHarness) context.Context { return h.userCtx(t, "stranger", false) }, proto.ErrRepoNotFound},
		{"no-access collaborator", access.ReadWriteAccess, func(t *testing.T, h *collabHarness) context.Context {
			ctx := h.userCtx(t, "blocked", false)
			for _, repo := range []string{"secret", "broken"} {
				if err := h.be.AddCollaborator(h.ownerCtx, repo, "blocked", access.NoAccess); err != nil {
					t.Fatal(err)
				}
			}
			return ctx
		}, proto.ErrRepoNotFound},
		{"certificate without principals", access.ReadOnlyAccess, func(t *testing.T, h *collabHarness) context.Context { return certificateCtx(t, h) }, proto.ErrRepoNotFound},
		{"certificate for another repository", access.ReadOnlyAccess, func(t *testing.T, h *collabHarness) context.Context {
			return certificateCtx(t, h, "repo:"+collabTestRepo+":admin")
		}, proto.ErrRepoNotFound},
	} {
		t.Run(caller.name, func(t *testing.T) {
			h := newOracleHarness(t)
			if err := h.be.SetAnonAccess(h.ctx, caller.anon); err != nil {
				t.Fatal(err)
			}
			ctx := caller.setup(t, h)
			breakRepository(t, h)
			for _, args := range repoScopedCommands {
				name := strings.Join(args, " ")
				privOut, privErrOut, privErr := runRepoOutput(ctx, withRepoName(args, "secret")...)
				brokenOut, brokenErrOut, brokenErr := runRepoOutput(ctx, withRepoName(args, "broken")...)
				missOut, missErrOut, missErr := runRepoOutput(ctx, withRepoName(args, "ghost")...)
				for _, got := range []struct {
					repo        string
					err         error
					out, errOut string
				}{
					{"private", privErr, privOut, privErrOut},
					{"cannot be read", brokenErr, brokenOut, brokenErrOut},
					{"missing", missErr, missOut, missErrOut},
				} {
					if !errors.Is(got.err, caller.want) || got.err.Error() != caller.want.Error() {
						t.Errorf("%s, %s: error %v, want %v", name, got.repo, got.err, caller.want)
					}
					if got.out != "" || got.errOut != "" {
						t.Errorf("%s, %s: printed %q and %q, want nothing", name, got.repo, got.out, got.errOut)
					}
				}
			}

			// Nothing was changed, created or removed.
			for _, name := range []string{"secret", "broken"} {
				r, err := h.be.Repository(h.ownerCtx, name)
				if name == "secret" && err != nil {
					t.Fatalf("secret: %v", err)
				}
				if name == "broken" && (err == nil || errors.Is(err, proto.ErrRepoNotFound)) {
					t.Errorf("broken: %v, want it still to exist and not be readable", err)
				}
				if r != nil && (r.IsHidden() || !r.IsPrivate() || r.Description() != "" || r.ProjectName() != "") {
					t.Errorf("%s changed: hidden %t, private %t, description %q, project name %q", name, r.IsHidden(), r.IsPrivate(), r.Description(), r.ProjectName())
				}
				if collabs, err := h.be.Collaborators(h.ownerCtx, "secret"); err != nil || strings.Contains(strings.Join(collabs, " "), "someone") {
					t.Errorf("secret's collaborators: %v, %v", collabs, err)
				}
			}
			for _, name := range []string{"ghost", "other"} {
				if _, err := h.be.Repository(h.ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
					t.Errorf("%s: %v, want it not to exist", name, err)
				}
			}
		})
	}
}

// A caller who may read a repository but not change it is told
// "unauthorized" for changes, since the repository's existence is no secret
// from them, and can still read it.
func TestRepositoryReadersAreToldTheyCannotWrite(t *testing.T) {
	for _, caller := range []struct {
		name  string
		setup func(*testing.T, *collabHarness) context.Context
	}{
		{"read-only collaborator", func(t *testing.T, h *collabHarness) context.Context {
			ctx := h.userCtx(t, "reader", false)
			h.addCollab(t, "reader", access.ReadOnlyAccess)
			return ctx
		}},
		{"certificate with read principal", func(t *testing.T, h *collabHarness) context.Context {
			return certificateCtx(t, h, "repo:"+collabTestRepo+":read")
		}},
	} {
		t.Run(caller.name, func(t *testing.T) {
			h := newOracleHarness(t)
			ctx := caller.setup(t, h)
			for _, args := range [][]string{
				{"delete", collabTestRepo},
				{"rename", collabTestRepo, "other"},
				{"collab", "list", collabTestRepo},
				{"description", collabTestRepo, "new"},
				{"project-name", collabTestRepo, "new"},
				{"private", collabTestRepo, "false"},
				{"hidden", collabTestRepo, "true"},
				{"mirror", collabTestRepo, "true"},
				{"branch", "default", collabTestRepo, "main"},
				{"webhook", "list", collabTestRepo},
			} {
				if _, _, err := runRepoOutput(ctx, args...); !errors.Is(err, proto.ErrUnauthorized) {
					t.Errorf("%s: %v, want %v", strings.Join(args, " "), err, proto.ErrUnauthorized)
				}
			}
			for _, args := range [][]string{
				{"description", collabTestRepo},
				{"private", collabTestRepo},
				{"hidden", collabTestRepo},
			} {
				if _, _, err := runRepoOutput(ctx, args...); err != nil {
					t.Errorf("%s: %v", strings.Join(args, " "), err)
				}
			}
		})
	}
}

// Anonymous callers never pass the gate of a command that needs admin access
// to the repository, even when anonymous access is admin.
func TestAnonymousCallersCannotAdministerRepositories(t *testing.T) {
	h := newCollabHarness(t, false)
	if err := h.be.SetAnonAccess(h.ctx, access.AdminAccess); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"webhook", "list", collabTestRepo},
		{"webhook", "create", collabTestRepo, "https://example.com", "-e", "push"},
	} {
		if _, _, err := runRepoOutput(h.ctx, args...); !errors.Is(err, proto.ErrUnauthorized) {
			t.Errorf("%s: %v, want %v", strings.Join(args, " "), err, proto.ErrUnauthorized)
		}
	}
}

// A server admin is told a repository that cannot be read is not found.
func TestAdminIsToldUnreadableRepositoryIsNotFound(t *testing.T) {
	h := newOracleHarness(t)
	breakRepository(t, h)
	adminCtx := h.userCtx(t, "root", true)
	for _, args := range [][]string{
		{"info", "broken"},
		{"description", "broken", "new"},
		{"delete", "broken"},
	} {
		if _, _, err := runRepoOutput(adminCtx, args...); !errors.Is(err, proto.ErrRepoNotFound) {
			t.Errorf("%s: %v, want %v", strings.Join(args, " "), err, proto.ErrRepoNotFound)
		}
	}
}

// A repository can only be renamed to a name the caller could create.
func TestRenameTargetNeedsWriteAccess(t *testing.T) {
	h := newOracleHarness(t)
	writerCtx := h.userCtx(t, "writer", false)
	h.addCollab(t, "writer", access.ReadWriteAccess)
	if _, err := h.be.CreateRepository(h.ownerCtx, "public", proto.UserFromContext(h.ownerCtx), proto.RepositoryOptions{}); err != nil {
		t.Fatal(err)
	}
	certCtx := certificateCtx(t, h, "repo:"+collabTestRepo+":write", "repo:allowed:write")

	for _, tt := range []struct {
		name string
		ctx  context.Context
		to   string
	}{
		{"user onto a private repository", writerCtx, "secret"},
		{"user onto a public repository", writerCtx, "public"},
		{"certificate onto a missing name its principals do not name", certCtx, "ghost"},
		{"certificate onto a private repository", certCtx, "secret"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, renameErr := runRepoOutput(tt.ctx, "rename", collabTestRepo, tt.to)
			_, _, createErr := runRepoOutput(tt.ctx, "create", tt.to)
			if !errors.Is(renameErr, proto.ErrUnauthorized) || !errors.Is(createErr, proto.ErrUnauthorized) {
				t.Errorf("rename: %v, create: %v; want both %v", renameErr, createErr, proto.ErrUnauthorized)
			}
		})
	}
	if _, err := h.be.Repository(h.ctx, collabTestRepo); err != nil {
		t.Fatalf("%s: %v", collabTestRepo, err)
	}

	if _, _, err := runRepoOutput(certCtx, "rename", collabTestRepo, "allowed"); err != nil {
		t.Fatalf("certificate onto a name its principals name: %v", err)
	}
	if _, _, err := runRepoOutput(certificateCtx(t, h, "repo:allowed:write"), "rename", "allowed", "renamed"); !errors.Is(err, proto.ErrUnauthorized) {
		t.Errorf("certificate onto another name: %v, want %v", err, proto.ErrUnauthorized)
	}
	if _, _, err := runRepoOutput(writerCtx, "rename", "allowed", "renamed"); err != nil {
		t.Fatalf("user onto a missing name: %v", err)
	}
	if _, err := h.be.Repository(h.ctx, "renamed"); err != nil {
		t.Errorf("renamed: %v", err)
	}
}
