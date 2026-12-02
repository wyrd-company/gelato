package backend

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/hooks"
	"github.com/wyrd-company/gelato/pkg/proto"
)

// TestImportsDisabledWithOldGit checks that when the installed git is too old
// to apply the checks on remotes, or its version cannot be read, imports and
// remote pushes are refused before any remote is touched, for a database
// admin and a certificate admin alike, and that a new enough git leaves them
// on.
func TestImportsDisabledWithOldGit(t *testing.T) {
	tests := []struct {
		name     string
		version  git.Version
		err      error
		disabled bool
	}{
		{"too old", git.Version{Major: 2, Minor: 30, Patch: 2}, nil, true},
		{"2.36, without address pinning", git.Version{Major: 2, Minor: 36, Patch: 6}, nil, true},
		{"2.37, the minimum", git.Version{Major: 2, Minor: 37}, nil, false},
		{"current", git.Version{Major: 2, Minor: 47}, nil, false},
		{"unreadable", git.Version{}, errors.New("exec: git: not found"), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orig := binVersion
			binVersion = func() (git.Version, error) { return tt.version, tt.err }
			t.Cleanup(func() { binVersion = orig })

			be, _ := newImportBackend(t)
			ctx := context.Background()

			if got := be.ImportsDisabledReason() != ""; got != tt.disabled {
				t.Fatalf("imports disabled = %t, want %t", got, tt.disabled)
			}
			if !tt.disabled {
				return
			}

			for kind, admin := range importers(t, be, true) {
				slug := strings.ReplaceAll(kind, " ", "-")
				_, err := be.ImportRepository(ctx, "gated-"+slug, admin, "https://1.1.1.1/x.git", proto.RepositoryOptions{})
				if !errors.Is(err, proto.ErrImportsDisabled) {
					t.Errorf("%s import error = %v, want %v", kind, err, proto.ErrImportsDisabled)
				}
				// The reason is for the operator, not the user.
				if err != nil && err.Error() != proto.ErrImportsDisabled.Error() {
					t.Errorf("%s import error = %q, want %q", kind, err, proto.ErrImportsDisabled)
				}
				if _, err := be.Repository(ctx, "gated-"+slug); !errors.Is(err, proto.ErrRepoNotFound) {
					t.Errorf("repository after a refused %s import: %v, want %v", kind, err, proto.ErrRepoNotFound)
				}

				if _, err := be.CreateRepository(ctx, "pushed-"+slug, admin, proto.RepositoryOptions{}); err != nil {
					t.Fatal(err)
				}
				err = be.PushUpdatedRef(ctx, "pushed-"+slug, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: zeroHash})
				if !errors.Is(err, proto.ErrImportsDisabled) {
					t.Errorf("%s remote push error = %v, want %v", kind, err, proto.ErrImportsDisabled)
				}
			}
		})
	}
}
