package backend

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
	"github.com/wyrd-company/gelato/pkg/utils"
)

// refusedRepositoryNames are names no repository is created under, with the
// error each gives. A name is cleaned up once before it is checked, as a
// request's is: "shared.git/refs/heads/x" would place the repository inside
// the directory of the repository "shared", and "x.git.git" cleans up to
// "x.git", which a further cleanup, made wherever the name is looked up
// again, would turn into "x".
var refusedRepositoryNames = []struct {
	name string
	err  string
}{
	{"shared.git/refs/heads/x", "repo path segments cannot end in .git"},
	{"shared.git/hooks", "repo path segments cannot end in .git"},
	{"/shared.git/x.git", "repo path segments cannot end in .git"},
	{"Shared.GIT/x", "repo path segments cannot end in .git"},
	{"x.git.git", "repo cannot have empty, '.' or '..' path segments, a slash at either end, or a .git suffix"},
	{"x.GIT", "repo path segments cannot end in .git"},
	{"..git", "repo cannot have empty, '.' or '..' path segments, a slash at either end, or a .git suffix"},
	{"x/..git", "repo cannot have empty, '.' or '..' path segments, a slash at either end, or a .git suffix"},
}

// checkNothingStoredUnder fails the test if a repository row or directory
// exists for a refused name, or if anything inside the directory of "shared"
// changed.
func checkNothingStoredUnder(t *testing.T, s *testServer, name string, shared []string) {
	t.Helper()
	var n int
	if err := s.db.GetContext(s.ctx, &n, s.db.Rebind("SELECT COUNT(*) FROM repos WHERE name <> ? AND name <> ?;"), "shared", "mine"); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%s: %d repositories stored besides shared and mine, want none", name, n)
	}
	if p := s.be.repoPath(utils.SanitizeRepo(name)); pathExists(t, p) {
		t.Errorf("%s: a directory was made at %s", name, p)
	}
	if got := treeOf(t, filepath.Join(s.cfg.DataPath, "repos", "shared.git")); strings.Join(got, "\n") != strings.Join(shared, "\n") {
		t.Errorf("%s: shared's directory changed: %v, want %v", name, got, shared)
	}
}

// Creating, importing or renaming a repository refuses a name that would
// nest it inside another repository's directory, or whose cleanup does not
// settle, and stores nothing.
func TestRepositoryNamesThatNestOrDoNotSettleAreRefused(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "shared", proto.RepositoryOptions{Private: true})
	s.createTestRepo(t, "mine", proto.RepositoryOptions{})
	user := proto.UserFromContext(s.ctx)
	shared := treeOf(t, filepath.Join(s.cfg.DataPath, "repos", "shared.git"))

	for _, tt := range refusedRepositoryNames {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.be.CreateRepository(s.ctx, tt.name, user, proto.RepositoryOptions{}); err == nil || err.Error() != tt.err {
				t.Errorf("CreateRepository = %v, want %q", err, tt.err)
			}
			checkNothingStoredUnder(t, s, tt.name, shared)

			// The name is checked before the remote is.
			if _, err := s.be.ImportRepository(s.ctx, tt.name, user, "https://example.invalid/x.git", proto.RepositoryOptions{}); err == nil || err.Error() != tt.err {
				t.Errorf("ImportRepository = %v, want %q", err, tt.err)
			}
			checkNothingStoredUnder(t, s, tt.name, shared)

			if err := s.be.RenameRepository(s.ctx, "mine", tt.name); err == nil || err.Error() != tt.err {
				t.Errorf("RenameRepository = %v, want %q", err, tt.err)
			}
			checkNothingStoredUnder(t, s, tt.name, shared)
			if _, err := s.be.Repository(s.ctx, "mine"); err != nil {
				t.Errorf("mine after the refused rename: %v", err)
			}
		})
	}
}

// A repository stored by an earlier version under a name inside another
// repository's directory can be renamed to a name a repository can have.
func TestRepositoryStoredInsideAnotherCanBeRenamedOut(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "shared", proto.RepositoryOptions{})
	s.createTestRepo(t, "inner", proto.RepositoryOptions{Description: "inner repository"})
	test.StoreRepositoryUnder(t, s.ctx, s.db, s.cfg.DataPath, "inner", "shared.git/inner", "shared.git/inner.git")

	if err := s.be.RenameRepository(s.ctx, "shared.git/inner", "inner"); err != nil {
		t.Fatalf("RenameRepository = %v, want it renamed", err)
	}
	r, err := s.be.Repository(s.ctx, "inner")
	if err != nil {
		t.Fatal(err)
	}
	if r.Description() != "inner repository" {
		t.Errorf("renamed repository's description = %q, want %q", r.Description(), "inner repository")
	}
	if _, err := os.Stat(filepath.Join(s.cfg.DataPath, "repos", "shared.git", "inner.git")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old directory inside shared: %v, want it gone", err)
	}
}

// treeOf returns the paths of everything inside dir, relative to it.
func treeOf(t *testing.T, dir string) []string {
	t.Helper()
	var paths []string
	if err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		paths = append(paths, rel)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return paths
}

// pathExists reports whether anything is at p.
func pathExists(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Lstat(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// A repository stored by an earlier version under a name that a cleanup
// changes, such as "shared.git", cannot be reached by any name, and the
// directory its name gives is another repository's: here that of "shared".
// The repository list leaves it out, so nothing that works through the list,
// such as a mirror sync or a hook update, acts on that directory for it. A
// repository stored inside another's directory keeps its own directory, can
// be reached by its name and is listed, so it can be renamed out.
func TestRepositoriesLeaveOutNamesThatDoNotSettle(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "shared", proto.RepositoryOptions{})
	s.createTestRepo(t, "second", proto.RepositoryOptions{Mirror: true})
	test.StoreRepositoryUnder(t, s.ctx, s.db, s.cfg.DataPath, "second", "shared.git", "shared.git.git")
	s.createTestRepo(t, "inner", proto.RepositoryOptions{})
	test.StoreRepositoryUnder(t, s.ctx, s.db, s.cfg.DataPath, "inner", "shared.git/inner", "shared.git/inner.git")

	repos, err := s.be.Repositories(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range repos {
		names = append(names, r.Name())
	}
	sort.Strings(names)
	if got := strings.Join(names, " "); got != "shared shared.git/inner" {
		t.Errorf("repositories = %q, want %q", got, "shared shared.git/inner")
	}
	if got := test.StoredRepository(t, s.ctx, s.db, "shared.git"); !got.Mirror {
		t.Errorf("the repository stored as shared.git changed: %+v", got)
	}
}
