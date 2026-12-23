package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing/format/pktline"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/git"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test"
	"github.com/wyrd-company/gelato/pkg/test/testdb"
	_ "modernc.org/sqlite" // sqlite driver
)

func startTestDaemon(t *testing.T) (*GitDaemon, *db.DB) {
	t.Helper()

	t.Setenv("GELATO_DATA_PATH", t.TempDir())
	cfg := config.DefaultConfig()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	cfg.Git.MaxConnections = 3
	cfg.Git.MaxTimeout = 100 * time.Second
	cfg.Git.IdleTimeout = time.Second
	ctx := config.WithContext(t.Context(), cfg)
	dbx := testdb.Open(ctx, t, cfg)
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	datastore := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, datastore)
	be := backend.New(ctx, cfg, dbx, datastore)
	ctx = backend.WithContext(ctx, be)

	// Keep the socket bound from port allocation through serving.
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Git.ListenAddr = listener.Addr().String()
	d, err := NewGitDaemon(ctx)
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- d.Serve(listener) }()
	t.Cleanup(func() {
		// Stop the accept loop before waiting for its handlers to finish.
		_ = listener.Close()
		if err := <-served; !errors.Is(err, net.ErrClosed) {
			t.Errorf("serve daemon: %v", err)
		}
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := d.Shutdown(shutdownCtx); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("shut down daemon: %v", err)
		}
	})
	return d, dbx
}

func TestIdleTimeout(t *testing.T) {
	d, _ := startTestDaemon(t)
	var dialer net.Dialer
	c, err := dialer.DialContext(t.Context(), "tcp", d.addr)
	if err != nil {
		t.Fatalf("failed to connect to daemon: %v", err)
	}
	defer c.Close() //nolint:errcheck
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = readPktline(c)
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("expected the daemon to end the idle connection, got %v", err)
	}
}

// requestUploadPack asks the daemon for a repository and returns the first
// line of its answer, or the error it sent.
func requestUploadPack(t *testing.T, d *GitDaemon, repo string) string {
	t.Helper()
	// The test daemon takes few connections at once; wait until those of
	// earlier requests are closed.
	for deadline := time.Now().Add(5 * time.Second); d.conns.Size() > 0; {
		if time.Now().After(deadline) {
			t.Fatalf("the daemon still has %d connections", d.conns.Size())
		}
		time.Sleep(10 * time.Millisecond)
	}
	var dialer net.Dialer
	c, err := dialer.DialContext(t.Context(), "tcp", d.addr)
	if err != nil {
		t.Fatalf("failed to connect to daemon: %v", err)
	}
	defer c.Close() //nolint:errcheck
	if err := pktline.NewEncoder(c).EncodeString("git-upload-pack /" + repo + ".git\x00"); err != nil {
		t.Fatalf("expected nil, got error: %v", err)
	}
	line, err := readPktline(c)
	if err != nil {
		return err.Error()
	}
	return line
}

// The daemon's callers are anonymous: a missing repository and a private one
// get the same answer, and a public one is served.
func TestInvalidRepo(t *testing.T) {
	d, _ := startTestDaemon(t)
	ctx := t.Context()
	owner, err := d.be.CreateUser(ctx, "owner", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for name, private := range map[string]bool{"private": true, "public": false} {
		if _, err := d.be.CreateRepository(ctx, name, owner, proto.RepositoryOptions{Private: private}); err != nil {
			t.Fatalf("create %s repository: %v", name, err)
		}
	}

	want := git.ErrNotAuthed.Error()
	for _, repo := range []string{"test", "private", "../escape", "private/../private"} {
		if got := requestUploadPack(t, d, repo); got != want {
			t.Errorf("%s: got %q, want %q", repo, got, want)
		}
	}

	if got := requestUploadPack(t, d, "public"); got == want || got == git.ErrInvalidRepo.Error() {
		t.Errorf("public repository refused: %q", got)
	}
}

func readPktline(c net.Conn) (string, error) {
	pktout := pktline.NewScanner(c)
	if !pktout.Scan() {
		return "", pktout.Err()
	}
	return strings.TrimSpace(string(pktout.Bytes())), nil
}

// The daemon serves the repository access was decided for. Beside a public
// repository "dshared" there is a private repository stored as
// "dshared.git", whose Git directory is "dshared.git.git". A request for
// that directory's name is refused, as for a repository that does not exist,
// while "dshared" is served under its names.
func TestDaemonServesTheRepositoryDecidedFor(t *testing.T) {
	d, dbx := startTestDaemon(t)
	ctx := t.Context()
	owner, err := d.be.CreateUser(ctx, "downer", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.be.CreateRepository(ctx, "dshared", owner, proto.RepositoryOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.be.CreateRepository(ctx, "dsecond", owner, proto.RepositoryOptions{Private: true}); err != nil {
		t.Fatal(err)
	}
	test.StoreRepositoryUnder(t, ctx, dbx, d.cfg.DataPath, "dsecond", "dshared.git", "dshared.git.git")

	// requestUploadPack asks for "/NAME.git".
	want := git.ErrNotAuthed.Error()
	for _, repo := range []string{"dshared", "/dshared"} {
		if got := requestUploadPack(t, d, repo); got == want || got == git.ErrInvalidRepo.Error() {
			t.Errorf("%s.git: refused with %q, want it served", repo, got)
		}
	}
	for _, repo := range []string{"dshared.git", "/dshared.git", "dshared.git.git"} {
		if got := requestUploadPack(t, d, repo); got != want {
			t.Errorf("%s.git: got %q, want %q", repo, got, want)
		}
	}
}
