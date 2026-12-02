package cmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/git"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
)

// newTwoRepositoryHarness is a collabHarness whose private repository
// "shared" has a second private repository stored as "shared.git" beside it,
// with its Git directory at "shared.git.git", as data written by an earlier
// version can hold. Names such as "shared.git.git" are cleaned up to
// "shared.git", whose Git directory is the second repository's, while a
// further cleanup reaches "shared".
func newTwoRepositoryHarness(t *testing.T) *collabHarness {
	t.Helper()
	h := newCollabHarness(t, true)
	if _, err := h.be.CreateRepository(h.ownerCtx, "second", proto.UserFromContext(h.ownerCtx),
		proto.RepositoryOptions{Private: true, Description: "second repository", ProjectName: "second"}); err != nil {
		t.Fatal(err)
	}
	test.StoreRepositoryUnder(t, h.ctx, db.FromContext(h.ctx), config.FromContext(h.ctx).DataPath, "second", "shared.git", "shared.git.git")
	return h
}

// checkSecondRepositoryUnchanged checks that the repository stored as
// "shared.git" still exists with the settings it was created with.
func checkSecondRepositoryUnchanged(t *testing.T, h *collabHarness) {
	t.Helper()
	dbx := db.FromContext(h.ctx)
	second := test.StoredRepository(t, h.ctx, dbx, "shared.git")
	if !second.Private || second.Hidden || second.Mirror ||
		second.Description != "second repository" || second.ProjectName != "second" {
		t.Errorf("second repository changed: private %t, hidden %t, mirror %t, description %q, project name %q",
			second.Private, second.Hidden, second.Mirror, second.Description, second.ProjectName)
	}
	if n := test.StoredCollaborators(t, h.ctx, dbx, "shared.git"); n != 0 {
		t.Errorf("second repository's collaborators = %d; want none", n)
	}
	if _, err := os.Stat(filepath.Join(config.FromContext(h.ctx).DataPath, "repos", "shared.git.git", "HEAD")); err != nil {
		t.Errorf("second repository's Git directory: %v", err)
	}
}

// twoRepositoryCallers have full access to "shared" and none to the
// repository stored as "shared.git".
func twoRepositoryCallers() []struct {
	name  string
	setup func(*testing.T, *collabHarness) context.Context
} {
	return []struct {
		name  string
		setup func(*testing.T, *collabHarness) context.Context
	}{
		{"certificate with an admin principal for shared", certificateCaller("repo:" + collabTestRepo + ":admin")},
		{"admin collaborator on shared", collaboratorCaller(access.AdminAccess)},
	}
}

// Every repository command acts on the repository access was decided for. A
// caller who may change "shared" reaches it by its name and by names that
// clean up to it, and is refused, as for a repository that does not exist, a
// name whose cleanup reaches the repository stored as "shared.git"; nothing
// they run changes that repository.
func TestRepositoryCommandsActOnTheRepositoryDecidedFor(t *testing.T) {
	for _, caller := range twoRepositoryCallers() {
		t.Run(caller.name, func(t *testing.T) {
			h := newTwoRepositoryHarness(t)
			ctx := caller.setup(t, h)

			for _, name := range []string{"shared", "shared.git", "/shared", "shared/"} {
				if out, _, err := runRepoOutput(ctx, "description", name); err != nil || out != "\n" {
					t.Errorf("description %s: %q, %v; want the description of shared", name, out, err)
				}
			}

			for _, args := range repoScopedCommands {
				if args[0] == "delete" || args[0] == "rename" {
					// Run last, below, so that the other commands
					// still have both repositories.
					continue
				}
				for _, name := range []string{"shared.git.git", "shared.git.git/", "/shared.git.git", "shared.git.git.git"} {
					cmd := withRepoName(args, name)
					out, errOut, err := runRepoOutput(ctx, cmd...)
					if !errors.Is(err, proto.ErrRepoNotFound) || out != "" || errOut != "" {
						t.Errorf("%s: %q, %q, %v; want %v and no output", strings.Join(cmd, " "), out, errOut, err, proto.ErrRepoNotFound)
					}
				}
			}
			for _, args := range [][]string{
				{"rename", "shared.git.git", "elsewhere"},
				{"delete", "shared.git.git"},
				{"delete", "shared.git.git.git"},
			} {
				if out, errOut, err := runRepoOutput(ctx, args...); !errors.Is(err, proto.ErrRepoNotFound) || out != "" || errOut != "" {
					t.Errorf("%s: %q, %q, %v; want %v and no output", strings.Join(args, " "), out, errOut, err, proto.ErrRepoNotFound)
				}
			}

			checkSecondRepositoryUnchanged(t, h)
			if _, err := h.be.Repository(h.ctx, collabTestRepo); err != nil {
				t.Errorf("shared: %v", err)
			}
		})
	}
}

// runGitCommand runs a Git service command over SSH in ctx and returns what
// it wrote.
func runGitCommand(ctx context.Context, command *cobra.Command, args ...string) (string, error) {
	var out bytes.Buffer
	command.SilenceUsage = true
	command.SilenceErrors = true
	command.SetIn(strings.NewReader("0000"))
	command.SetOut(&out)
	command.SetErr(&bytes.Buffer{})
	command.SetArgs(args)
	err := command.ExecuteContext(ctx)
	return out.String(), err
}

// Git over SSH serves the repository access was decided for: a name whose
// Git directory is the repository stored as "shared.git" is refused to a
// caller who may use only "shared", with no output, as for a repository
// that does not exist.
func TestGitServicesActOnTheRepositoryDecidedFor(t *testing.T) {
	for _, caller := range twoRepositoryCallers() {
		t.Run(caller.name, func(t *testing.T) {
			h := newTwoRepositoryHarness(t)
			ctx, _ := withKey(t, caller.setup(t, h))

			for _, name := range []string{"shared", "shared.git", "/shared.git"} {
				if out, err := runGitCommand(ctx, GitUploadPackCommand(), name); err != nil || out == "" {
					t.Errorf("upload-pack %s: %d bytes, %v; want the advertisement of shared", name, len(out), err)
				}
			}

			for _, name := range []string{"shared.git.git", "/shared.git.git", "shared.git.git/", "shared.git.git.git"} {
				for _, tt := range []struct {
					service string
					command func() *cobra.Command
					args    []string
				}{
					{"upload-pack", GitUploadPackCommand, nil},
					{"upload-archive", GitUploadArchiveCommand, nil},
					{"receive-pack", GitReceivePackCommand, nil},
					{"lfs-authenticate download", GitLFSAuthenticateCommand, []string{"download"}},
					{"lfs-authenticate upload", GitLFSAuthenticateCommand, []string{"upload"}},
				} {
					out, err := runGitCommand(ctx, tt.command(), append([]string{name}, tt.args...)...)
					if !errors.Is(err, git.ErrInvalidRepo) || out != "" {
						t.Errorf("%s %s: %d bytes, %v; want %v and no output", tt.service, name, len(out), err, git.ErrInvalidRepo)
					}
				}
			}

			checkSecondRepositoryUnchanged(t, h)
		})
	}
}
