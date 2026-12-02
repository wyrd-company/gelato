package cmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/ssh"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/proto"
	gossh "golang.org/x/crypto/ssh"
)

// runRepo runs a `repo` subcommand in ctx and returns its output.
func runRepo(ctx context.Context, args ...string) (out string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	var buf bytes.Buffer
	c := RepoCommand()
	c.SetOut(&buf)
	c.SetErr(&bytes.Buffer{})
	c.SetArgs(args)
	err = c.ExecuteContext(ctx)
	return buf.String(), err
}

// withKey returns ctx with a new public key as the SSH session's key.
func withKey(t *testing.T, ctx context.Context) (context.Context, gossh.PublicKey) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := gossh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return context.WithValue(ctx, ssh.ContextKeyPublicKey, pk), pk //nolint:staticcheck
}

// A private repository whose directory is missing, while its database entry
// is there, stays closed: it is not listed and its settings can be neither
// read nor changed by callers without access.
func TestRepositoryWithoutDirectoryStaysClosed(t *testing.T) {
	h := newCollabHarness(t, true)
	if err := h.be.SetProjectName(h.ownerCtx, collabTestRepo, "kept"); err != nil {
		t.Fatal(err)
	}
	cfg := config.FromContext(h.ctx)
	if err := os.RemoveAll(filepath.Join(cfg.DataPath, "repos", collabTestRepo+".git")); err != nil {
		t.Fatal(err)
	}

	anonCtx, _ := withKey(t, h.ctx)
	strangerCtx, strangerKey := withKey(t, h.ctx)
	stranger, err := h.be.CreateUser(h.ctx, "stranger", proto.UserOptions{PublicKeys: []gossh.PublicKey{strangerKey}})
	if err != nil {
		t.Fatal(err)
	}
	strangerCtx = proto.WithUserContext(strangerCtx, stranger)

	for _, caller := range []struct {
		name string
		ctx  context.Context
	}{{"anonymous", anonCtx}, {"non-collaborator", strangerCtx}} {
		t.Run(caller.name, func(t *testing.T) {
			if out, err := runRepo(caller.ctx, "list", "--all"); err != nil {
				t.Errorf("repo list: %v", err)
			} else if strings.Contains(out, collabTestRepo) {
				t.Errorf("repo list shows the repository: %q", out)
			}
			if out, err := runRepo(caller.ctx, "description", collabTestRepo); err == nil {
				t.Errorf("repo description: %q, want refused", out)
			}
			if _, err := runRepo(caller.ctx, "project-name", collabTestRepo, "changed"); err == nil {
				t.Error("repo project-name NAME: succeeded, want refused")
			}
			if _, err := runRepo(caller.ctx, "hidden", collabTestRepo, "true"); err == nil {
				t.Error("repo hidden true: succeeded, want refused")
			}
		})
	}

	if name, err := h.be.ProjectName(h.ctx, collabTestRepo); err != nil || name != "kept" {
		t.Errorf("project name = %q, %v; want %q", name, err, "kept")
	}
}
