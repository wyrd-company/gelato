package backend

import (
	"context"
	"errors"
	"testing"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/hooks"
	"github.com/wyrd-company/gelato/pkg/proto"
)

// TestImportsDisabledWithOldGit checks that when the installed git is too old
// to apply the checks on remotes, or its version cannot be read, imports and
// remote pushes are refused before any remote is touched, and that a new
// enough git leaves them on.
func TestImportsDisabledWithOldGit(t *testing.T) {
	tests := []struct {
		name     string
		version  git.Version
		err      error
		disabled bool
	}{
		{"too old", git.Version{Major: 2, Minor: 30, Patch: 2}, nil, true},
		{"just below", git.Version{Major: 2, Minor: 32, Patch: 9}, nil, true},
		{"minimum", git.Version{Major: 2, Minor: 33}, nil, false},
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
			admin, err := be.CreateUser(ctx, "gate-admin", proto.UserOptions{Admin: true})
			if err != nil {
				t.Fatal(err)
			}

			if got := be.ImportsDisabledReason() != ""; got != tt.disabled {
				t.Fatalf("imports disabled = %t, want %t", got, tt.disabled)
			}
			if !tt.disabled {
				return
			}

			_, err = be.ImportRepository(ctx, "gated", admin, "https://1.1.1.1/x.git", proto.RepositoryOptions{})
			if !errors.Is(err, proto.ErrImportsDisabled) {
				t.Errorf("import error = %v, want %v", err, proto.ErrImportsDisabled)
			}
			// The reason is for the operator, not the user.
			if err != nil && err.Error() != proto.ErrImportsDisabled.Error() {
				t.Errorf("import error = %q, want %q", err, proto.ErrImportsDisabled)
			}
			if _, err := be.Repository(ctx, "gated"); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("repository after a refused import: %v, want %v", err, proto.ErrRepoNotFound)
			}

			if _, err := be.CreateRepository(ctx, "pushed", admin, proto.RepositoryOptions{}); err != nil {
				t.Fatal(err)
			}
			err = be.PushUpdatedRef(ctx, "pushed", hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: zeroHash})
			if !errors.Is(err, proto.ErrImportsDisabled) {
				t.Errorf("remote push error = %v, want %v", err, proto.ErrImportsDisabled)
			}
		})
	}
}
