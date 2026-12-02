package cmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/git"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
)

func TestRepositoryInfoUsesRepositoryAccessLevel(t *testing.T) {
	h := newCollabHarness(t, false)
	plainKey := collaboratorCaller(access.NoAccess)(t, h)
	certificate := certificateCaller("access-level:read", "repo:shared:none")(t, h)
	for _, name := range []string{"shared", "shared.git", "//shared//", "shared/.git", "shared/..git"} {
		t.Run(name, func(t *testing.T) {
			if _, err := runRepo(plainKey, "info", name); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("plain key: got %v, want repository not found", err)
			}
			if _, err := runRepo(certificate, "info", name); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("certificate: got %v, want repository not found", err)
			}
		})
	}
}

func TestRepositoryDescriptionUsesStoredNameForAccess(t *testing.T) {
	h := newCollabHarness(t, false)
	const description = "Sample repository"
	if err := h.be.SetDescription(h.ownerCtx, collabTestRepo, description); err != nil {
		t.Fatal(err)
	}
	plainKey := collaboratorCaller(access.NoAccess)(t, h)
	certificate := certificateCaller("access-level:read", "repo:shared:none")(t, h)
	for _, tt := range []struct {
		name     string
		ownerErr error
	}{
		{"shared", nil},
		{"shared.git", nil},
		{"shared/.git/.git", proto.ErrRepoNotFound},
		{"shared.git.git.git", proto.ErrRepoNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runRepo(h.ownerCtx, "description", tt.name)
			if !errors.Is(err, tt.ownerErr) || (tt.ownerErr == nil && out != description+"\n") {
				t.Errorf("owner: got %q, %v, want expected description or %v", out, err, tt.ownerErr)
			}
			if _, err := runRepo(plainKey, "description", tt.name); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("plain key: got %v, want repository not found", err)
			}
			if _, err := runRepo(certificate, "description", tt.name); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("certificate: got %v, want repository not found", err)
			}
		})
	}
}

func TestRepositoryCommandsKeepCertificateAccessWithinRepository(t *testing.T) {
	h := newCollabHarness(t, true)
	// This fixture includes a second stored name with a Git suffix.
	if _, err := h.be.CreateRepository(h.ownerCtx, "second", proto.UserFromContext(h.ownerCtx),
		proto.RepositoryOptions{Private: true, Description: "second repository"}); err != nil {
		t.Fatal(err)
	}
	test.StoreRepositoryUnder(t, h.ctx, db.FromContext(h.ctx), config.FromContext(h.ctx).DataPath, "second", "shared.git", "shared.git.git")
	cert, _ := withKey(t, certificateCaller("repo:shared:read")(t, h))
	if _, err := runRepo(cert, "description", "shared"); err != nil {
		t.Fatalf("description of permitted repository: %v", err)
	}
	for _, command := range []string{"description", "private"} {
		if _, err := runRepo(cert, command, "shared.git.git.git/"); !errors.Is(err, proto.ErrRepoNotFound) {
			t.Errorf("repo %s: got %v, want repository not found", command, err)
		}
	}

	var advertised bytes.Buffer
	runUploadPack := func(name string) error {
		command := GitUploadPackCommand()
		command.SilenceUsage = true
		command.SilenceErrors = true
		command.SetIn(strings.NewReader("0000"))
		command.SetOut(&advertised)
		command.SetErr(&bytes.Buffer{})
		command.SetArgs([]string{name})
		advertised.Reset()
		return command.ExecuteContext(cert)
	}
	if err := runUploadPack("shared.git"); err != nil || advertised.Len() == 0 {
		t.Fatalf("upload-pack for permitted repository: got %d bytes, %v", advertised.Len(), err)
	}
	// A signed-in caller who may not read a repository is told it is not
	// a valid repository, as for one that does not exist.
	if err := runUploadPack("shared.git.git"); !errors.Is(err, git.ErrInvalidRepo) || advertised.Len() != 0 {
		t.Errorf("upload-pack: got %d bytes, %v, want refusal", advertised.Len(), err)
	}
}

func TestRepositoryCreateUsesSameNameForAccess(t *testing.T) {
	h := newCollabHarness(t, true)
	cert := certificateCaller("repo:shared:write", "repo:new:write", "repo:permitted:write")(t, h)
	for _, name := range []string{"shared.git.git.git", "new.git.git.git"} {
		t.Run(name, func(t *testing.T) {
			if _, err := runRepo(cert, "create", name); !errors.Is(err, proto.ErrUnauthorized) {
				t.Errorf("create error = %v, want unauthorized", err)
			}
			if _, err := h.be.Repository(h.ctx, name); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("lookup after create: got %v, want repository not found", err)
			}
		})
	}
	if _, err := runRepo(cert, "create", "permitted.git"); err != nil {
		t.Fatalf("create permitted repository: %v", err)
	}
	if _, err := h.be.Repository(h.ctx, "permitted"); err != nil {
		t.Errorf("lookup permitted repository: %v", err)
	}
}
