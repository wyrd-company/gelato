package daemon

import (
	"context"
	"fmt"
	"log"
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
	_ "modernc.org/sqlite" // sqlite driver
)

var (
	testDaemon  *GitDaemon
	testBackend *backend.Backend
)

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "soft-serve-test")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmp)
	ctx := context.TODO()
	cfg := config.DefaultConfig()
	cfg.DataPath = tmp
	cfg.Git.MaxConnections = 3
	cfg.Git.MaxTimeout = 100
	cfg.Git.IdleTimeout = 1
	cfg.Git.ListenAddr = fmt.Sprintf(":%d", test.RandomPort())
	if err := cfg.Validate(); err != nil {
		log.Fatal(err)
	}
	ctx = config.WithContext(ctx, cfg)
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		log.Fatal(err)
	}
	defer dbx.Close() //nolint: errcheck
	if err := migrate.Migrate(ctx, dbx); err != nil {
		log.Fatal(err)
	}
	datastore := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, datastore)
	be := backend.New(ctx, cfg, dbx, datastore)
	testBackend = be
	ctx = backend.WithContext(ctx, be)
	d, err := NewGitDaemon(ctx)
	if err != nil {
		log.Fatal(err)
	}
	testDaemon = d
	go d.ListenAndServe() //nolint:errcheck
	code := m.Run()
	os.Unsetenv("SOFT_SERVE_DATA_PATH")
	os.Unsetenv("SOFT_SERVE_GIT_MAX_CONNECTIONS")
	os.Unsetenv("SOFT_SERVE_GIT_MAX_TIMEOUT")
	os.Unsetenv("SOFT_SERVE_GIT_IDLE_TIMEOUT")
	os.Unsetenv("SOFT_SERVE_GIT_LISTEN_ADDR")
	_ = d.Close()
	_ = dbx.Close()
	os.Exit(code)
}

func TestIdleTimeout(t *testing.T) {
	var err error
	var c net.Conn
	var tries int
	var dialer net.Dialer
	for {
		c, err = dialer.DialContext(t.Context(), "tcp", testDaemon.addr)
		if err != nil && tries >= 3 {
			t.Fatalf("failed to connect to daemon after %d tries: %v", tries, err)
		}
		tries++
		if testDaemon.conns.Size() != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(2 * time.Second)
	_, err = readPktline(c)
	if err == nil {
		t.Errorf("expected error, got nil")
	}
}

// requestUploadPack asks the daemon for a repository and returns the first
// line of its answer, or the error it sent.
func requestUploadPack(t *testing.T, repo string) string {
	t.Helper()
	// The test daemon takes few connections at once; wait until those of
	// earlier requests are closed.
	for deadline := time.Now().Add(5 * time.Second); testDaemon.conns.Size() > 0; {
		if time.Now().After(deadline) {
			t.Fatalf("the daemon still has %d connections", testDaemon.conns.Size())
		}
		time.Sleep(10 * time.Millisecond)
	}
	var dialer net.Dialer
	c, err := dialer.DialContext(t.Context(), "tcp", testDaemon.addr)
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
	ctx := t.Context()
	owner, err := testBackend.CreateUser(ctx, "owner", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for name, private := range map[string]bool{"private": true, "public": false} {
		if _, err := testBackend.CreateRepository(ctx, name, owner, proto.RepositoryOptions{Private: private}); err != nil {
			t.Fatalf("create %s repository: %v", name, err)
		}
	}

	want := git.ErrNotAuthed.Error()
	for _, repo := range []string{"test", "private", "../escape", "private/../private"} {
		if got := requestUploadPack(t, repo); got != want {
			t.Errorf("%s: got %q, want %q", repo, got, want)
		}
	}

	if got := requestUploadPack(t, "public"); got == want || got == git.ErrInvalidRepo.Error() {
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
	ctx := t.Context()
	owner, err := testBackend.CreateUser(ctx, "downer", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testBackend.CreateRepository(ctx, "dshared", owner, proto.RepositoryOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := testBackend.CreateRepository(ctx, "dshared.git.git.git", owner, proto.RepositoryOptions{Private: true}); err != nil {
		t.Fatal(err)
	}
	if second, err := testBackend.Repository(ctx, "dshared.git.git.git"); err != nil || second.Name() != "dshared.git" {
		t.Fatalf("second repository = %v, %v; want it stored as dshared.git", second, err)
	}

	// requestUploadPack asks for "/NAME.git".
	want := git.ErrNotAuthed.Error()
	for _, repo := range []string{"dshared", "/dshared"} {
		if got := requestUploadPack(t, repo); got == want || got == git.ErrInvalidRepo.Error() {
			t.Errorf("%s.git: refused with %q, want it served", repo, got)
		}
	}
	for _, repo := range []string{"dshared.git", "/dshared.git", "dshared.git.git"} {
		if got := requestUploadPack(t, repo); got != want {
			t.Errorf("%s.git: got %q, want %q", repo, got, want)
		}
	}
}
