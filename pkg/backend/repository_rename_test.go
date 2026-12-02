package backend

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/wyrd-company/gelato/pkg/proto"
)

// strictRename moves a directory only to a destination that does not
// exist, as os.Rename does on Windows, where MoveFileExW refuses an existing
// destination directory.
func strictRename(op, np string) error {
	if _, err := os.Lstat(np); err == nil {
		return &os.LinkError{Op: "rename", Old: op, New: np, Err: fs.ErrExist}
	}
	return os.Rename(op, np)
}

// moveDirectoriesWith makes the backend move directories with rename, which
// needs an absent destination, until the test ends.
func moveDirectoriesWith(t *testing.T, rename func(op, np string) error) {
	t.Helper()
	replaces, dir := renameReplacesEmptyDir, renameDir
	renameReplacesEmptyDir, renameDir = false, rename
	t.Cleanup(func() { renameReplacesEmptyDir, renameDir = replaces, dir })
}

// Where a rename needs the destination to be absent, as on Windows, a
// repository is still renamed to an unused name, and a rename onto a taken
// name still fails without touching either directory.
func TestRenameWhereTheDestinationMustBeAbsent(t *testing.T) {
	s := newTestServer(t)
	moveDirectoriesWith(t, strictRename)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{Description: "kept"})
	s.createTestRepo(t, "other", proto.RepositoryOptions{})

	if err := s.be.RenameRepository(s.ctx, "repo", "team/renamed"); err != nil {
		t.Fatalf("RenameRepository to an unused name = %v", err)
	}
	r, err := s.be.Repository(s.ctx, "team/renamed")
	if err != nil {
		t.Fatal(err)
	}
	if r.Description() != "kept" {
		t.Errorf("renamed repository's description = %q, want kept", r.Description())
	}
	if _, err := os.Stat(filepath.Join(s.be.repoPath("team/renamed"), "HEAD")); err != nil {
		t.Error(err)
	}
	if pathExists(t, s.be.repoPath("repo")) {
		t.Error("the old directory is still there")
	}

	if err := s.be.RenameRepository(s.ctx, "team/renamed", "other"); !errors.Is(err, proto.ErrRepoExist) {
		t.Errorf("RenameRepository onto other = %v, want %v", err, proto.ErrRepoExist)
	}
	for _, name := range []string{"team/renamed", "other"} {
		if _, err := os.Stat(filepath.Join(s.be.repoPath(name), "HEAD")); err != nil {
			t.Errorf("%s after the refused rename: %v", name, err)
		}
	}
}

// Where a rename needs the destination to be absent, the claim on the new
// name is given up just before the move. If a create claims the name in
// that moment, the move fails: the repository keeps its name and directory,
// and the other claim is left alone.
func TestRenameLosesTheNameToAClaimMadeBeforeTheMove(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	marker := "claimed by another create"
	moveDirectoriesWith(t, func(op, np string) error {
		if err := claimRepoPath(np); err != nil {
			t.Fatalf("the other claim: %v", err)
		}
		if err := os.WriteFile(filepath.Join(np, "marker"), []byte(marker), 0o600); err != nil {
			t.Fatal(err)
		}
		return strictRename(op, np)
	})

	if err := s.be.RenameRepository(s.ctx, "repo", "taken"); err == nil {
		t.Fatal("RenameRepository = nil, want the move to fail")
	}
	if _, err := s.be.Repository(s.ctx, "repo"); err != nil {
		t.Errorf("repo after the failed rename: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.be.repoPath("repo"), "HEAD")); err != nil {
		t.Errorf("repo's directory: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(s.be.repoPath("taken"), "marker")); err != nil || string(got) != marker {
		t.Errorf("the other claim: %q, %v; want it left alone", got, err)
	}
	if _, err := s.be.Repository(s.ctx, "taken"); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("taken: %v, want %v", err, proto.ErrRepoNotFound)
	}
}
