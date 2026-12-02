package daemon

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/format/pktline"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/git"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
)

// failOneRepoRead is a store that fails one repository read: the one numbered
// failAt, counting from 1, after the count was last reset.
type failOneRepoRead struct {
	store.Store
	reads, failAt *atomic.Int64
}

func (s failOneRepoRead) GetRepoByName(ctx context.Context, h db.Handler, name string) (models.Repo, error) {
	if s.reads.Add(1) == s.failAt.Load() {
		return models.Repo{}, errors.New("test: database unavailable")
	}
	return s.Store.GetRepoByName(ctx, h, name)
}

// A repository the daemon finds, but cannot read again when it decides
// access, is not served.
func TestUnreadableRepositoryIsNotServed(t *testing.T) {
	ctx := context.Background()
	dp := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataPath = dp
	cfg.DB.Driver = "sqlite"
	cfg.DB.DataSource = dp + "/test.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	cfg.Git.ListenAddr = "127.0.0.1:0"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx = config.WithContext(ctx, cfg)
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	ctx = db.WithContext(ctx, dbx)
	var reads, failAt atomic.Int64
	datastore := failOneRepoRead{Store: database.New(ctx, dbx), reads: &reads, failAt: &failAt}
	ctx = store.WithContext(ctx, datastore)
	be := backend.New(ctx, cfg, dbx, datastore)
	ctx = backend.WithContext(ctx, be)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"open", "secret"} {
		if _, err := be.CreateRepository(ctx, name, owner, proto.RepositoryOptions{Private: name == "secret"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, setting := range []func() error{
		func() error { return be.SetAllowKeyless(ctx, true) },
		func() error { return be.SetAnonAccess(ctx, access.ReadOnlyAccess) },
	} {
		if err := setting(); err != nil {
			t.Fatal(err)
		}
	}

	d, err := NewGitDaemon(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go d.Serve(listener) //nolint:errcheck
	t.Cleanup(func() { _ = d.Close() })

	// fetch asks for the repository and returns the first line of the
	// answer, or the error the daemon sent.
	fetch := func(repo string, failRead int64) (string, error) {
		t.Helper()
		reads.Store(0)
		failAt.Store(failRead)
		var dialer net.Dialer
		c, err := dialer.DialContext(ctx, "tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close() //nolint:errcheck
		if err := pktline.NewEncoder(c).EncodeString("git-upload-pack /" + repo + ".git\x00host=localhost\x00"); err != nil {
			t.Fatal(err)
		}
		return readPktline(c)
	}

	// With every read working, the public repository is served and the
	// private one refused.
	if line, err := fetch("open", 0); err != nil {
		t.Fatalf("public repository: %v, want it served", err)
	} else if strings.Contains(line, git.ErrNotAuthed.Error()) {
		t.Fatalf("public repository: %q, want it served", line)
	}
	if _, err := fetch("secret", 0); err == nil || err.Error() != git.ErrNotAuthed.Error() {
		t.Fatalf("private repository: %v, want %q", err, git.ErrNotAuthed)
	}

	// The daemon reads the repository before it decides access. When any
	// of those reads fails, neither repository is served, and the answer is
	// the one for a repository that does not exist.
	if _, err := fetch("open", 0); err != nil {
		t.Fatal(err)
	}
	served := reads.Load()
	if served == 0 {
		t.Fatal("serving the public repository read no repository")
	}
	for failRead := int64(1); failRead <= served; failRead++ {
		for _, repo := range []string{"open", "secret"} {
			line, err := fetch(repo, failRead)
			if err == nil || err.Error() != git.ErrNotAuthed.Error() {
				t.Errorf("%s, read %d of %d failing: got %q, %v; want %q", repo, failRead, served, line, err, git.ErrNotAuthed)
			}
		}
	}
	if _, err := fetch("missing", 0); err == nil || err.Error() != git.ErrNotAuthed.Error() {
		t.Errorf("missing repository: %v, want %q", err, git.ErrNotAuthed)
	}
}
