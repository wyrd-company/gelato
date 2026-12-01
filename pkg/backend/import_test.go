package backend

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"golang.org/x/crypto/ssh"
)

// newImportBackend returns a backend on a fresh SQLite database in a
// temporary data path.
func newImportBackend(t *testing.T) (*Backend, *config.Config) {
	t.Helper()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := log.WithContext(config.WithContext(context.Background(), cfg), log.New(io.Discard))
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	st := database.New(ctx, dbx)
	ctx = db.WithContext(ctx, dbx)
	ctx = store.WithContext(ctx, st)
	return New(ctx, cfg, dbx, st), cfg
}

// importers returns the kinds of user that may import a repository: a
// database user, and a user signed in with a certificate. Both are server
// admins when admin is true.
func importers(t *testing.T, be *Backend, admin bool) map[string]proto.User {
	t.Helper()

	name := "importer"
	principals := []string{"user:certimporter", "access-level:read-write"}
	if admin {
		name = "importer-admin"
		principals = []string{"user:certimporter", "role:admin"}
	}
	dbUser, err := be.CreateUser(context.Background(), name, proto.UserOptions{Admin: admin})
	if err != nil {
		t.Fatal(err)
	}
	cert := &ssh.Certificate{CertType: ssh.UserCert, KeyId: "certimporter", ValidPrincipals: principals}
	return map[string]proto.User{
		"database user": dbUser,
		"certificate":   certauth.NewIdentity(cert),
	}
}

// importWithin runs an import and fails the test if it does not return
// within the limit.
func importWithin(t *testing.T, limit time.Duration, be *Backend, name string, user proto.User, remote string, opts proto.RepositoryOptions) (proto.Repository, error) {
	t.Helper()

	type result struct {
		repo proto.Repository
		err  error
	}
	resc := make(chan result, 1)
	go func() {
		r, err := be.ImportRepository(context.Background(), name, user, remote, opts)
		resc <- result{r, err}
	}()
	select {
	case res := <-resc:
		return res.repo, res.err
	case <-time.After(limit):
		t.Fatalf("import of %q did not return within %s", remote, limit)
		return nil, nil
	}
}

// TestImportRepositoryReturnsWhenCloneFails checks that an import whose clone
// fails returns promptly with a fixed error and leaves nothing behind.
func TestImportRepositoryReturnsWhenCloneFails(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	be, _ := newImportBackend(t)
	for kind, user := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			// Nothing listens on port 1 of the loopback address, so the
			// clone fails at once.
			repo, err := importWithin(t, 30*time.Second, be, "broken", user, "ssh://127.0.0.1:1/x.git", proto.RepositoryOptions{})
			if repo != nil {
				t.Errorf("import returned repository %q, want none", repo.Name())
			}
			// The clone's own message stays in the server log.
			if err == nil || err.Error() != "import failed" {
				t.Fatalf("import error = %v, want %q", err, "import failed")
			}
			if _, err := be.Repository(context.Background(), "broken"); !errors.Is(err, proto.ErrRepoNotFound) {
				t.Errorf("repository after a failed import: %v, want %v", err, proto.ErrRepoNotFound)
			}
			if _, err := os.Stat(be.repoPath("broken")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("repository directory after a failed import: %v, want it absent", err)
			}
		})
	}
}
