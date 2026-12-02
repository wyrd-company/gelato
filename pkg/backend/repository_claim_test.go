package backend

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/proto"
)

// takenNameCallers are signed-in callers with the grants that could
// otherwise reach a missing repository: an account, and certificate
// identities with global and repository grants, one of them a server admin.
func takenNameCallers(s *testServer, t *testing.T, name string) map[string]proto.User {
	t.Helper()
	return map[string]proto.User{
		"account":                                      s.createTestUser(t, "alice"),
		"certificate with global write":                certificateIdentity("cert-writer", "access-level:read-write"),
		"certificate with global read":                 certificateIdentity("cert-reader", "access-level:read-only"),
		"certificate with a repository admin grant":    certificateIdentity("cert-repo", "repo:"+name+":admin"),
		"certificate with global and repository write": certificateIdentity("cert-both", "access-level:read-write", "repo:"+name+":write"),
		"certificate with global admin":                certificateIdentity("cert-admin", "access-level:admin"),
	}
}

// A repository directory with no repository row is taken, not free: on a
// file system that ignores letter case it is another repository's
// directory, and while an import runs it is the import's. No account,
// certificate grant or anonymous caller gets access to it, and creating a
// repository there fails and leaves it as it was. A server admin keeps admin
// access, to remove it.
func TestOrphanRepoDirectoryIsNotClaimable(t *testing.T) {
	s := newTestServer(t)
	orphan := s.be.repoPath("orphan")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(orphan, "being-cloned")
	if err := os.WriteFile(marker, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}

	for kind, user := range takenNameCallers(s, t, "orphan") {
		t.Run(kind, func(t *testing.T) {
			want := access.NoAccess
			if user.IsAdmin() {
				want = access.AdminAccess
			}
			if got := s.be.AccessLevelForUser(s.ctx, "orphan", user); got != want {
				t.Errorf("access = %s, want %s", got, want)
			}
			if _, err := s.be.CreateRepository(s.ctx, "orphan", user, proto.RepositoryOptions{}); !errors.Is(err, proto.ErrRepoExist) {
				t.Errorf("CreateRepository = %v, want %v", err, proto.ErrRepoExist)
			}
			if got, err := os.ReadFile(marker); err != nil || string(got) != "kept" {
				t.Errorf("orphan directory after the create: %q, %v", got, err)
			}
			if _, err := os.Stat(filepath.Join(orphan, "HEAD")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("orphan directory was made a repository: %v", err)
			}
		})
	}
	if got := s.be.AccessLevelForUser(s.ctx, "orphan", nil); got != access.NoAccess {
		t.Errorf("anonymous access = %s, want %s", got, access.NoAccess)
	}
	if _, err := s.be.Repository(s.ctx, "orphan"); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("Repository(orphan) = %v, want %v", err, proto.ErrRepoNotFound)
	}

	// A name with nothing at its directory can still be created.
	alice, err := s.be.User(s.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.be.AccessLevelForUser(s.ctx, "fresh", alice); got != access.ReadWriteAccess {
		t.Errorf("access to a free name = %s, want %s", got, access.ReadWriteAccess)
	}
	if _, err := s.be.CreateRepository(s.ctx, "fresh", alice, proto.RepositoryOptions{}); err != nil {
		t.Errorf("CreateRepository(fresh) = %v", err)
	}
}

// A name that differs from an existing private repository's only in letter
// case cannot be used to create or reach it. On a file system that respects
// case the two names are different repositories and the second is simply
// created; on one that ignores case they share a directory and the second is
// refused.
func TestCaseVariantOfExistingRepo(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "secret", proto.RepositoryOptions{Private: true})
	attacker := s.createTestUser(t, "attacker")

	_, statErr := os.Stat(s.be.repoPath("SECRET"))
	caseInsensitive := statErr == nil

	level := s.be.AccessLevelForUser(s.ctx, "SECRET", attacker)
	_, createErr := s.be.CreateRepository(s.ctx, "SECRET", attacker, proto.RepositoryOptions{})
	if caseInsensitive {
		if level != access.NoAccess || !errors.Is(createErr, proto.ErrRepoExist) {
			t.Errorf("case-insensitive data path: access %s, create %v; want no access and %v", level, createErr, proto.ErrRepoExist)
		}
	} else if level != access.ReadWriteAccess || createErr != nil {
		t.Errorf("case-sensitive data path: access %s, create %v; want read-write and the repository created", level, createErr)
	}

	r, err := s.be.Repository(s.ctx, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsPrivate() || r.UserID() != proto.UserFromContext(s.ctx).ID() {
		t.Errorf("secret: private %t, owner %d; want it unchanged", r.IsPrivate(), r.UserID())
	}
	if got := s.be.AccessLevelForUser(s.ctx, "secret", attacker); got != access.NoAccess {
		t.Errorf("attacker's access to secret = %s, want %s", got, access.NoAccess)
	}
}

// Creates of one name that race make exactly one repository: the directory
// claim decides between them.
func TestConcurrentCreateSameName(t *testing.T) {
	s := newTestServer(t)
	user := proto.UserFromContext(s.ctx)

	const workers = 8
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.be.CreateRepository(s.ctx, "raced", user, proto.RepositoryOptions{})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	var created, existed int
	for err := range errs {
		switch {
		case err == nil:
			created++
		case errors.Is(err, proto.ErrRepoExist):
			existed++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if created != 1 || existed != workers-1 {
		t.Errorf("created %d and refused %d, want 1 and %d", created, existed, workers-1)
	}
	repos, err := s.be.Repositories(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 1 {
		t.Errorf("%d repositories, want 1", len(repos))
	}
	if _, err := os.Stat(filepath.Join(s.be.repoPath("raced"), "HEAD")); err != nil {
		t.Error(err)
	}
}

// While an import holds the claim on its name's directory, before it records
// the repository, nobody else can take the name: no account or certificate
// gets access to it, a create or a rename onto it fails, and none of them
// touches the import's directory. The import then records its repository.
func TestImportClaimHoldsTheName(t *testing.T) {
	s := newTestServer(t)
	importer := s.createTestUser(t, "importer")
	callers := takenNameCallers(s, t, "imported")
	s.createTestRepo(t, "other", proto.RepositoryOptions{})

	// The import claims the directory and clones into it.
	rp := s.be.repoPath("imported")
	if err := claimRepoPath(rp); err != nil {
		t.Fatal(err)
	}
	if err := claimRepoPath(rp); !errors.Is(err, proto.ErrRepoExist) {
		t.Fatalf("second claim = %v, want %v", err, proto.ErrRepoExist)
	}
	if _, err := git.Init(rp, true); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(rp, "being-cloned")
	if err := os.WriteFile(marker, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}

	for kind, user := range callers {
		// A server admin has admin access to every name.
		if user.IsAdmin() {
			continue
		}
		if got := s.be.AccessLevelForUser(s.ctx, "imported", user); got != access.NoAccess {
			t.Errorf("%s: access mid-import = %s, want %s", kind, got, access.NoAccess)
		}
	}
	for _, user := range []proto.User{importer, proto.UserFromContext(s.ctx)} {
		if _, err := s.be.CreateRepository(s.ctx, "imported", user, proto.RepositoryOptions{}); !errors.Is(err, proto.ErrRepoExist) {
			t.Errorf("%s: CreateRepository mid-import = %v, want %v", user.Username(), err, proto.ErrRepoExist)
		}
	}
	if err := s.be.RenameRepository(s.ctx, "other", "imported"); !errors.Is(err, proto.ErrRepoExist) {
		t.Errorf("RenameRepository onto the import's name = %v, want %v", err, proto.ErrRepoExist)
	}
	if _, err := s.be.Repository(s.ctx, "other"); err != nil {
		t.Errorf("other after the refused rename: %v", err)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "kept" {
		t.Errorf("import's directory: %q, %v; want it untouched", got, err)
	}

	change, err := s.be.recordChange(s.ctx, s.be.db, models.RepositoryChange{Kind: changeImport, Name: "imported"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.be.registerRepository(s.ctx, "imported", importer, proto.RepositoryOptions{Private: true}, change, changeImport)
	if err != nil {
		t.Fatalf("registering the import: %v", err)
	}
	s.be.clearChange(s.ctx, change)
	if r.UserID() != importer.ID() || !r.IsPrivate() {
		t.Errorf("imported repository: owner %d, private %t; want %d, true", r.UserID(), r.IsPrivate(), importer.ID())
	}
	if got := s.be.AccessLevelForUser(s.ctx, "imported", importer); got != access.AdminAccess {
		t.Errorf("importer's access = %s, want %s", got, access.AdminAccess)
	}
	if _, err := s.be.CreateRepository(s.ctx, "imported", importer, proto.RepositoryOptions{}); !errors.Is(err, proto.ErrRepoExist) {
		t.Errorf("CreateRepository after the import = %v, want %v", err, proto.ErrRepoExist)
	}
}

// A rename moves only a repository: a directory with no repository row is
// not moved, and a rename onto such a directory fails without touching it.
func TestRenameRepositoryLeavesOrphanDirectories(t *testing.T) {
	s := newTestServer(t)
	s.createTestRepo(t, "repo", proto.RepositoryOptions{})
	for _, name := range []string{"orphan", "target"} {
		if err := os.MkdirAll(s.be.repoPath(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.be.repoPath(name), "marker"), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.be.RenameRepository(s.ctx, "orphan", "moved"); !errors.Is(err, proto.ErrRepoNotFound) {
		t.Errorf("RenameRepository(orphan) = %v, want %v", err, proto.ErrRepoNotFound)
	}
	if err := s.be.RenameRepository(s.ctx, "repo", "target"); !errors.Is(err, proto.ErrRepoExist) {
		t.Errorf("RenameRepository onto target = %v, want %v", err, proto.ErrRepoExist)
	}
	for _, name := range []string{"orphan", "target"} {
		if got, err := os.ReadFile(filepath.Join(s.be.repoPath(name), "marker")); err != nil || string(got) != name {
			t.Errorf("%s directory: %q, %v; want it untouched", name, got, err)
		}
	}
	if _, err := os.Stat(s.be.repoPath("moved")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("moved: %v, want nothing there", err)
	}
	if _, err := s.be.Repository(s.ctx, "repo"); err != nil {
		t.Errorf("repo after the refused rename: %v", err)
	}

	// A rename to a free name still moves the repository.
	if err := s.be.RenameRepository(s.ctx, "repo", "team/renamed"); err != nil {
		t.Fatalf("RenameRepository(repo, team/renamed) = %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.be.repoPath("team/renamed"), "HEAD")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(s.be.repoPath("repo")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old directory: %v, want it gone", err)
	}
}
