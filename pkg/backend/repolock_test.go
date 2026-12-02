package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/hooks"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test"
)

// pushWorkerChild marks the child process of TestRemotePushWorker*: it
// pushes the named repository's main branch as the update hook's worker
// does, in a process of its own, and prints the result.
const pushWorkerChild = "GELATO_TEST_PUSH_WORKER"

// TestPushWorkerChild is the child process of the TestRemotePushWorker*
// tests. It does nothing unless pushWorkerChild is set.
func TestPushWorkerChild(t *testing.T) {
	name := os.Getenv(pushWorkerChild)
	if name == "" {
		t.Skip("run by the TestRemotePushWorker tests")
	}

	cfg := config.DefaultConfig()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	ctx := log.WithContext(config.WithContext(context.Background(), cfg), log.New(io.Discard))
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		t.Fatal(err)
	}
	defer dbx.Close() //nolint:errcheck
	st := database.New(ctx, dbx)
	ctx = store.WithContext(db.WithContext(ctx, dbx), st)
	be := New(ctx, cfg, dbx, st)

	err = be.PushUpdatedRef(ctx, name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: os.Getenv(pushWorkerChild + "_HEAD")})
	fmt.Printf("PUSH RESULT: %v\n", err)
}

// pushWorkerHarness is a repository with a remote, whose git is a stand-in
// that logs when fetch and push start and end. fetch waits for the file
// fetchRelease, push for pushRelease, when they are named.
type pushWorkerHarness struct {
	be                        *Backend
	cfg                       *config.Config
	name, path, head          string
	logFile                   string
	fetchRelease, pushRelease string
}

func newPushWorkerHarness(t *testing.T) *pushWorkerHarness {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the git stand-in is a shell script")
	}

	be, cfg := newImportBackend(t)
	h := &pushWorkerHarness{be: be, cfg: cfg, name: "worker"}
	h.head = repositoryWithRemote(t, be, h.name, importers(t, be, true)["database user"], "https://1.1.1.1/x.git")
	h.path = be.repoPath(h.name)

	dir := t.TempDir()
	h.logFile = filepath.Join(dir, "log")
	h.fetchRelease, h.pushRelease = filepath.Join(dir, "fetch-release"), filepath.Join(dir, "push-release")
	test.WriteGitWrapper(t, dir, "case \"$1\" in\n"+
		"fetch) echo 'fetch start' >> '"+h.logFile+"'; while [ ! -e '"+h.fetchRelease+"' ]; do sleep 0.05; done; echo 'fetch end' >> '"+h.logFile+"'; exit 0 ;;\n"+
		"push) echo 'push start' >> '"+h.logFile+"'; while [ ! -e '"+h.pushRelease+"' ]; do sleep 0.05; done; echo 'push end' >> '"+h.logFile+"'; exit 0 ;;\n"+
		"esac")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return h
}

func (h *pushWorkerHarness) logged() string {
	content, _ := os.ReadFile(h.logFile)
	return strings.Join(strings.Fields(strings.ReplaceAll(string(content), " ", "_")), " ")
}

func (h *pushWorkerHarness) release(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// waitLogged waits until the log is want, and fails the test if it is not
// within 30 seconds.
func (h *pushWorkerHarness) waitLogged(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for h.logged() != want {
		if time.Now().After(deadline) {
			t.Fatalf("git ran %q, want %q", h.logged(), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// sync runs a mirror sync of the repository in this process.
func (h *pushWorkerHarness) sync() error {
	ctx := context.Background()
	s, err := PrepareMirrorSync(ctx, h.path, ssrf.GitRemotePolicy{AllowAnySSHHost: true})
	if err != nil {
		return err
	}
	env, err := RemoteGitEnv(ctx, h.cfg, h.path, s.Remotes...)
	if err != nil {
		return err
	}
	return s.Run(ctx, env)
}

// startWorker starts a remote push of the repository's main branch in a
// process of its own, as the update hook does, with the given push time
// limit, and returns a channel that delivers what the worker printed.
func (h *pushWorkerHarness) startWorker(t *testing.T, timeout string) <-chan string {
	t.Helper()

	//nolint:gosec,noctx // the test binary runs one of its own tests
	cmd := exec.Command(os.Args[0], "-test.run=^TestPushWorkerChild$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(),
		pushWorkerChild+"="+h.name,
		pushWorkerChild+"_HEAD="+h.head,
		"GELATO_DATA_PATH="+h.cfg.DataPath,
		"GELATO_DB_DRIVER="+h.cfg.DB.Driver,
		"GELATO_DB_DATA_SOURCE="+h.cfg.DB.DataSource,
		"GELATO_REMOTE_PUSH_ENABLED=true",
		"GELATO_REMOTE_PUSH_TIMEOUT="+timeout,
	)
	out := make(chan string, 1)
	go func() {
		b, err := cmd.CombinedOutput()
		if err != nil {
			out <- fmt.Sprintf("worker failed: %v\n%s", err, b)
			return
		}
		out <- string(b)
	}()
	return out
}

func waitWorker(t *testing.T, out <-chan string) string {
	t.Helper()
	select {
	case s := <-out:
		if !strings.Contains(s, "PUSH RESULT:") {
			t.Fatalf("the worker printed no result:\n%s", s)
		}
		return s
	case <-time.After(time.Minute):
		t.Fatal("the push worker did not finish within a minute")
		return ""
	}
}

// TestRemotePushWorkerWaitsForMirrorSync checks that a remote push run by
// the update hook's worker, a process of its own, waits for a mirror sync of
// the repository running in the server's process, and pushes once it ends.
func TestRemotePushWorkerWaitsForMirrorSync(t *testing.T) {
	h := newPushWorkerHarness(t)

	synced := make(chan error, 1)
	go func() { synced <- h.sync() }()
	h.waitLogged(t, "fetch_start")

	h.release(t, h.pushRelease)
	worker := h.startWorker(t, "1m")
	// Give the worker time to start and reach the lock.
	time.Sleep(2 * time.Second)
	if got := h.logged(); got != "fetch_start" {
		t.Errorf("git ran %q while the sync was fetching, want only %q: the worker pushed during the sync", got, "fetch_start")
	}

	h.release(t, h.fetchRelease)
	if err := <-synced; err != nil {
		t.Errorf("sync: %v", err)
	}
	if out := waitWorker(t, worker); !strings.Contains(out, "PUSH RESULT: <nil>") {
		t.Errorf("worker push failed:\n%s", out)
	}
	if got, want := h.logged(), "fetch_start fetch_end push_start push_end"; got != want {
		t.Errorf("git ran %q, want %q", got, want)
	}
}

// TestRemotePushWorkerStopsWaitingAtTheTimeLimit checks that the worker's
// wait for a mirror sync in the server counts against remote_push.timeout:
// it gives up at the limit without pushing.
func TestRemotePushWorkerStopsWaitingAtTheTimeLimit(t *testing.T) {
	h := newPushWorkerHarness(t)

	synced := make(chan error, 1)
	go func() { synced <- h.sync() }()
	defer func() {
		h.release(t, h.fetchRelease)
		<-synced
	}()
	h.waitLogged(t, "fetch_start")

	h.release(t, h.pushRelease)
	out := waitWorker(t, h.startWorker(t, "1s"))
	if !strings.Contains(out, "stopped at remote_push.timeout (1s) while waiting for a mirror sync") {
		t.Errorf("worker result = %q, want it stopped at remote_push.timeout (1s) waiting for a mirror sync", out)
	}
	if got := h.logged(); got != "fetch_start" {
		t.Errorf("git ran %q, want %q: the worker must not push", got, "fetch_start")
	}
}

// TestMirrorSyncSkipsWhileRemotePushWorkerPushes checks the other way round:
// while the worker pushes, a mirror sync in the server is skipped.
func TestMirrorSyncSkipsWhileRemotePushWorkerPushes(t *testing.T) {
	h := newPushWorkerHarness(t)
	h.release(t, h.fetchRelease)

	worker := h.startWorker(t, "1m")
	h.waitLogged(t, "push_start")
	if err := h.sync(); !errors.Is(err, ErrMirrorSyncRunning) {
		t.Errorf("sync while the worker pushes: %v, want %v", err, ErrMirrorSyncRunning)
	}

	h.release(t, h.pushRelease)
	if out := waitWorker(t, worker); !strings.Contains(out, "PUSH RESULT: <nil>") {
		t.Errorf("worker push failed:\n%s", out)
	}
	if err := h.sync(); err != nil {
		t.Errorf("sync after the push: %v", err)
	}
	if got, want := h.logged(), "push_start push_end fetch_start fetch_end"; got != want {
		t.Errorf("git ran %q, want %q", got, want)
	}
}
