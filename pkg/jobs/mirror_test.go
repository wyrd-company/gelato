package jobs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test"
	"github.com/wyrd-company/gelato/pkg/test/testdb"
	"golang.org/x/crypto/ssh"
)

// mirrorHarness is a backend on a database of its own, of the kind the
// environment selects, with the context the mirror job runs in.
type mirrorHarness struct {
	ctx context.Context
	cfg *config.Config
	be  *backend.Backend
}

func newMirrorHarness(t *testing.T) *mirrorHarness {
	t.Helper()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	ctx := log.WithContext(config.WithContext(context.Background(), cfg), log.New(io.Discard))
	dbx := testdb.Open(ctx, t, cfg)
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	st := database.New(ctx, dbx)
	ctx = db.WithContext(ctx, dbx)
	ctx = store.WithContext(ctx, st)
	be := backend.New(ctx, cfg, dbx, st)
	ctx = backend.WithContext(ctx, be)
	return &mirrorHarness{ctx: ctx, cfg: cfg, be: be}
}

// mirror creates a mirror repository owned by owner whose remotes are the
// given name and URL pairs, and returns its path.
func (h *mirrorHarness) mirror(t *testing.T, name string, owner proto.User, remotes ...[2]string) string {
	t.Helper()

	repo, err := h.be.CreateRepository(h.ctx, name, owner, proto.RepositoryOptions{Mirror: true})
	if err != nil {
		t.Fatal(err)
	}
	r, err := repo.Open()
	if err != nil {
		t.Fatal(err)
	}
	for _, remote := range remotes {
		test.RunGit(t, r.Path, "remote", "add", "--mirror=fetch", remote[0], remote[1])
	}
	return r.Path
}

// sync runs one mirror job pass and waits for it to finish.
func (h *mirrorHarness) sync() {
	mirrorPull{}.Func(h.ctx)()
}

func certificateUser(principals ...string) proto.User {
	return certauth.NewIdentity(&ssh.Certificate{CertType: ssh.UserCert, KeyId: principals[0], ValidPrincipals: principals})
}

// TestMirrorSyncRefusesInternalRemotes checks that a mirror sync does not
// reach a stored remote on a loopback address, from any of the mirror's
// remotes or its LFS endpoint, and does not use an ssh remote for a mirror
// whose owner is not a server admin. Nothing connects to such a remote.
func TestMirrorSyncRefusesInternalRemotes(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	addr, connections := test.CountConnections(t)

	clientKey := test.WriteClientKey(t, h.cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	// The source points to an LFS object, so a sync of the LFS mirror below
	// has an object to fetch from its endpoint.
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), map[string]string{
		"README.md": "# Source\n",
		"object.bin": "version https://git-lfs.github.com/spec/v1\n" +
			"oid sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824\n" +
			"size 5\n",
	})
	srv := test.ServeGitOverSSH(t, root, clientKey)
	source := "ssh://git@" + srv.Addr + "/source.git"

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	user, err := h.be.CreateUser(h.ctx, "mirror-user", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ownerless := certificateUser("user:certwriter", "access-level:read-write")

	h.mirror(t, "http-origin-user", user, [2]string{"origin", "http://" + addr + "/x.git"})
	h.mirror(t, "http-origin-admin", admin, [2]string{"origin", "http://" + addr + "/x.git"})
	h.mirror(t, "http-origin-ownerless", ownerless, [2]string{"origin", "http://" + addr + "/x.git"})
	h.mirror(t, "git-origin-admin", admin, [2]string{"origin", "git://" + addr + "/x.git"})
	h.mirror(t, "git-origin-encoded-admin", admin, [2]string{"origin", "git://" + addr + "%2F@1.1.1.1/x.git"})
	h.mirror(t, "ssh-origin-user", user, [2]string{"origin", "ssh://git@" + addr + "/x.git"})
	// The sync fetches from every remote, so an internal second remote
	// stops the sync of an allowed origin too.
	h.mirror(t, "second-remote-admin", admin,
		[2]string{"origin", source},
		[2]string{"upstream", "http://" + addr + "/x.git"},
	)
	// A rule in the mirror's own configuration that rewrites its remote is
	// refused, though the remote as written is public and the rewritten one
	// is an ssh host the admin owner could use.
	rewritten := h.mirror(t, "rewritten-origin-admin", admin, [2]string{"origin", "git://1.1.1.1/x.git"})
	test.RunGit(t, rewritten, "config", "url.ssh://git@"+addr+"/.insteadOf", "git://1.1.1.1/")
	// The LFS endpoint stored at import is checked before the object the
	// synced source points to is fetched from it.
	lfsMirror := h.mirror(t, "lfs-endpoint-admin", admin, [2]string{"origin", source})
	test.RunGit(t, lfsMirror, "config", "lfs.url", "http://"+addr+"/x.git")

	h.sync()

	if n := connections(); n != 0 {
		t.Errorf("mirror sync made %d connections to the loopback address, want 0", n)
	}
	if got := strings.TrimSpace(test.RunGit(t, lfsMirror, "for-each-ref", "--format=%(refname)", "refs/heads/main")); got != "refs/heads/main" {
		t.Errorf("mirror with an allowed origin did not sync main: %q", got)
	}
	// The LFS client's own address check would also stop the fetch, so the
	// log shows that the endpoint check refused it first.
	if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "repo=lfs-endpoint-admin") && strings.Contains(line, "lfs endpoint not allowed")
	}) {
		t.Errorf("no LFS endpoint refusal logged for lfs-endpoint-admin:\n%s", logs.String())
	}
}

// TestMirrorSyncOverSSH checks that a mirror syncs from an ssh remote with
// the server's client key when its owner is a server admin or it has no
// owning user, not when its owner is another user, and that a configured
// allowed ssh host lets a mirror owned by any user sync.
func TestMirrorSyncOverSSH(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, tc := range []struct {
		name      string
		allowHost bool
		owner     string
		wantSync  bool
	}{
		{"admin owner", false, "admin", true},
		{"no owning user", false, "none", true},
		{"user owner", false, "user", false},
		{"user owner, host allowed", true, "user", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keyPath := filepath.Join(t.TempDir(), "client_ed25519")
			clientKey := test.WriteClientKey(t, keyPath)
			root := t.TempDir()
			head := test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
			srv := test.ServeGitOverSSH(t, root, clientKey)

			t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
			if tc.allowHost {
				t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", srv.Addr)
			}
			h := newMirrorHarness(t)

			var owner proto.User
			switch tc.owner {
			case "admin":
				u, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
				if err != nil {
					t.Fatal(err)
				}
				owner = u
			case "user":
				u, err := h.be.CreateUser(h.ctx, "mirror-user", proto.UserOptions{})
				if err != nil {
					t.Fatal(err)
				}
				owner = u
			default:
				owner = certificateUser("user:certwriter", "access-level:read-write")
			}
			path := h.mirror(t, "mirror", owner, [2]string{"origin", "ssh://git@" + srv.Addr + "/source.git"})

			h.sync()

			got := strings.TrimSpace(test.RunGit(t, path, "for-each-ref", "--format=%(objectname)", "refs/heads/main"))
			if synced := got == head; synced != tc.wantSync {
				t.Errorf("main after sync = %q (synced %t), want synced %t", got, synced, tc.wantSync)
			}
			if !tc.wantSync && srv.Connections() != 0 {
				t.Errorf("refused sync made %d ssh connections, want 0", srv.Connections())
			}
		})
	}
}

// oldGitChild marks the child process of TestMirrorSyncStopsWhenGitIsTooOld.
const oldGitChild = "GELATO_TEST_MIRROR_OLD_GIT"

// TestMirrorSyncStopsWhenGitIsTooOld checks that a mirror sync does nothing
// when the installed git is too old to apply the checks on remotes. The git
// version is read once per process, so the sync runs in a child process whose
// git reports an old version.
func TestMirrorSyncStopsWhenGitIsTooOld(t *testing.T) {
	if os.Getenv(oldGitChild) == "1" {
		mirrorSyncWithOldGit(t)
		return
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	bin := t.TempDir()
	fake := "#!/bin/sh\nif [ \"$1\" = version ] || [ \"$1\" = --version ]; then\n  echo 'git version 2.30.2'\n  exit 0\nfi\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(fake), 0o755); err != nil { //nolint:gosec
		t.Fatal(err)
	}

	// The child gets its own time limit, and the parent stops waiting for
	// it, or for processes that still hold its output, soon after that.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], //nolint:gosec
		"-test.run=^TestMirrorSyncStopsWhenGitIsTooOld$", "-test.v", "-test.timeout=90s")
	cmd.Env = append(os.Environ(), oldGitChild+"=1", "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mirror sync with an old git: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: TestMirrorSyncStopsWhenGitIsTooOld") {
		t.Fatalf("child did not run the sync:\n%s", out)
	}
}

// mirrorSyncWithOldGit runs one mirror sync of a mirror that would sync over
// ssh if git were new enough, and checks that it made no connection.
func mirrorSyncWithOldGit(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "client_ed25519")
	clientKey := test.WriteClientKey(t, keyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)

	t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
	h := newMirrorHarness(t)

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	path := h.mirror(t, "mirror", admin, [2]string{"origin", "ssh://git@" + srv.Addr + "/source.git"})

	h.sync()

	if n := srv.Connections(); n != 0 {
		t.Errorf("mirror sync with an old git made %d ssh connections, want 0", n)
	}
	if got := strings.TrimSpace(test.RunGit(t, path, "for-each-ref", "refs/heads/main")); got != "" {
		t.Errorf("mirror synced main (%s) with an old git", got)
	}
}

// TestMirrorSyncRefusalLogOmitsCredentials checks that the warning logged
// for a mirror whose remote git configuration would rewrite carries no part
// of the remote URL, which can hold a password.
func TestMirrorSyncRefusalLogOmitsCredentials(t *testing.T) {
	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	path := h.mirror(t, "rewritten", admin, [2]string{"origin", "https://mirror-user:secret-word@1.1.1.1/x.git"})
	test.RunGit(t, path, "config", "url.https://1.0.0.1/.insteadOf", "https://mirror-user:secret-word@1.1.1.1/")

	h.sync()

	if !strings.Contains(logs.String(), "skipping mirror sync") {
		t.Fatalf("no refusal logged:\n%s", logs.String())
	}
	for _, part := range []string{"secret-word", "mirror-user", "1.1.1.1"} {
		if strings.Contains(logs.String(), part) {
			t.Errorf("log contains %q:\n%s", part, logs.String())
		}
	}
}

// TestMirrorSyncChecksRedirectSettings checks that a mirror sync is skipped
// while the mirror's git configuration could follow HTTP redirects for its
// https remote.
func TestMirrorSyncChecksRedirectSettings(t *testing.T) {
	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	path := h.mirror(t, "redirects-admin", admin, [2]string{"origin", "https://1.1.1.1/x.git"})
	test.RunGit(t, path, "config", "http.https://1.1.1.1/.followRedirects", "true")

	h.sync()

	if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "skipping mirror sync: cannot prepare the git environment") &&
			strings.Contains(line, "repo=redirects-admin")
	}) {
		t.Errorf("mirror sync not skipped for its redirect setting:\n%s", logs.String())
	}
}

// TestMirrorSyncPinsTheCheckedAddress checks that a mirror sync is given the
// address that was checked: for mirrors of https and git:// remotes on a
// made-up hostname, the sync runs one git fetch and one git ls-remote naming
// the mirror's remote, and no git remote update, and each receives every
// pin the check produced. The stand-in for git answers the fetch and the
// ls-remote as if the remote had no refs.
func TestMirrorSyncPinsTheCheckedAddress(t *testing.T) {
	t.Cleanup(ssrf.SetLookupHostForTesting(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
	}))
	h := newMirrorHarness(t)
	calls := test.RecordGitWithStatus(t, 0, "fetch", "ls-remote", "remote-update")

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	mirrors := map[string]string{}
	for i, remote := range []string{"https://pinned.example/x.git", "git://pinned.example/x.git"} {
		path := h.mirror(t, fmt.Sprintf("pinned-%d", i), admin, [2]string{"origin", remote})
		dir, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		mirrors[dir] = remote
	}

	h.sync()

	type command struct{ dir, name string }
	ran := map[command]int{}
	for _, c := range calls() {
		remote, ok := mirrors[c.Dir]
		if !ok {
			continue
		}
		name := c.Args[0]
		if slices.Equal(c.Args[:min(2, len(c.Args))], []string{"remote", "update"}) {
			name = "remote update"
		}
		ran[command{c.Dir, name}]++
		if !slices.Contains(c.Args, "origin") {
			t.Errorf("git %v for %s does not name the remote", c.Args, remote)
		}
		v, err := ssrf.ValidateGitRemote(remote, ssrf.GitRemotePolicy{})
		if err != nil || len(v.Config) == 0 {
			t.Fatalf("no pin for %s: %v", remote, err)
		}
		for _, pin := range v.Config {
			if !c.Has(pin.Key, pin.Value) {
				t.Errorf("git %v for %s lacks %s=%s: %v", c.Args, remote, pin.Key, pin.Value, c.Config)
			}
		}
	}
	for dir, remote := range mirrors {
		for name, want := range map[string]int{"fetch": 1, "ls-remote": 1, "remote update": 0} {
			if n := ran[command{dir, name}]; n != want {
				t.Errorf("mirror of %s ran git %s %d times, want %d", remote, name, n, want)
			}
		}
	}
}

// TestMirrorSyncFetchesOnlyFromItsRemotes checks that a mirror sync fetches
// from the mirror's checked remotes by name, never from a destination git
// would choose itself. Neither a branch.<name>.remote that names a URL nor a
// remotes.default group leads the sync anywhere else, and the mirror still
// syncs from its remote. A remotes.<group> setting with the name of a remote
// skips the sync. Nothing connects to the URLs those settings name.
func TestMirrorSyncFetchesOnlyFromItsRemotes(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	addr, connections := test.CountConnections(t)
	elsewhere := "http://" + addr + "/x.git"

	clientKey := test.WriteClientKey(t, h.cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)
	source := "ssh://git@" + srv.Addr + "/source.git"

	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	branchRemote := h.mirror(t, "branch-remote", admin, [2]string{"origin", source})
	test.RunGit(t, branchRemote, "config", "branch.main.remote", elsewhere)
	defaultGroup := h.mirror(t, "default-group", admin, [2]string{"origin", source})
	test.RunGit(t, defaultGroup, "config", "remotes.default", elsewhere)
	sameNameGroup := h.mirror(t, "same-name-group", admin, [2]string{"origin", source})
	test.RunGit(t, sameNameGroup, "config", "remotes.origin", elsewhere+" "+elsewhere+"/2")

	h.sync()

	if n := connections(); n != 0 {
		t.Errorf("mirror sync made %d connections to URLs those settings name, want 0", n)
	}
	for _, path := range []string{branchRemote, defaultGroup} {
		if got := strings.TrimSpace(test.RunGit(t, path, "for-each-ref", "--format=%(refname)", "refs/heads/main")); got != "refs/heads/main" {
			t.Errorf("mirror %s did not sync main from its remote: %q", filepath.Base(path), got)
		}
	}
	if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		return strings.Contains(line, "skipping mirror sync: remote not allowed") && strings.Contains(line, "repo=same-name-group")
	}) {
		t.Errorf("mirror sync with a remote group named like its remote was not skipped:\n%s", logs.String())
	}
}

// syncSources serves bare repositories over ssh for mirror sync tests, with
// the server's client key, and returns the ssh URL of each, a function that
// adds a commit writing content to README.md on main in one of them, and the
// directory that holds them (each is <name>.git there).
func syncSources(t *testing.T, h *mirrorHarness, names ...string) (map[string]string, func(name, content string), string) {
	t.Helper()

	clientKey := test.WriteClientKey(t, h.cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	srv := test.ServeGitOverSSH(t, root, clientKey)
	urls := map[string]string{}
	for _, name := range names {
		urls[name] = "ssh://git@" + srv.Addr + "/" + name + ".git"
	}
	commit := func(name, content string) {
		t.Helper()
		test.CommitToBareRepository(t, filepath.Join(root, name+".git"), "README.md", content)
	}
	return urls, commit, root
}

// mirrorReadme returns README.md at ref in the mirror at path, or "" if the
// ref does not exist.
func mirrorReadme(t *testing.T, path, ref string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", "show", ref+":README.md")
	cmd.Dir = path
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// eventRecorder records the repository events published through it.
type eventRecorder struct {
	mu     sync.Mutex
	events []messages.RepositoryEvent
}

func (r *eventRecorder) PublishRepositoryEvent(_ context.Context, event messages.RepositoryEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
	return nil
}

func (r *eventRecorder) Close() error { return nil }

// pulled counts the remote-pulled events published for the repository.
func (r *eventRecorder) pulled(repo string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.events {
		if e.Type == messages.EventRepositoryRemotePulled && e.Repository == repo {
			n++
		}
	}
	return n
}

// TestMirrorSyncWithARemoteNamedDefault checks that a mirror with two
// remotes, one of them named "default", syncs from both, whether "default"
// comes first or last in the mirror's list of remotes: after each of two
// syncs, each remote's branch holds the content last committed to that
// remote's source, and the sync has published its remote-pulled event.
func TestMirrorSyncWithARemoteNamedDefault(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	published := &eventRecorder{}
	h.ctx = events.WithPublisher(h.ctx, published)
	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}

	// git remote lists remotes by name: "backup" comes before "default",
	// "origin" after it.
	cases := map[string][]string{"default-last": {"backup", "default"}, "default-first": {"default", "origin"}}
	var sources []string
	for name, remotes := range cases {
		for _, remote := range remotes {
			sources = append(sources, name+"-"+remote)
		}
	}
	urls, commit, _ := syncSources(t, h, sources...)
	paths := map[string]string{}
	for name, remotes := range cases {
		path := h.mirror(t, name, admin)
		for _, remote := range remotes {
			commit(name+"-"+remote, "# "+name+" "+remote+" 1\n")
			test.RunGit(t, path, "remote", "add", remote, urls[name+"-"+remote])
		}
		paths[name] = path
	}

	for round := 1; round <= 2; round++ {
		if round == 2 {
			for name, remotes := range cases {
				for _, remote := range remotes {
					commit(name+"-"+remote, fmt.Sprintf("# %s %s %d\n", name, remote, round))
				}
			}
		}
		h.sync()
		for name, remotes := range cases {
			if n := published.pulled(name); n != round {
				t.Errorf("after sync %d, %s has %d remote-pulled events, want %d", round, name, n, round)
			}
			for _, remote := range remotes {
				want := fmt.Sprintf("# %s %s %d\n", name, remote, round)
				if got := mirrorReadme(t, paths[name], "refs/remotes/"+remote+"/main"); got != want {
					t.Errorf("sync %d of %s: %s's main has README %q, want %q", round, name, remote, got, want)
				}
			}
		}
	}
	if strings.Contains(logs.String(), "error syncing mirror") || strings.Contains(logs.String(), "skipping mirror sync") {
		t.Errorf("mirror sync logged an error:\n%s", logs.String())
	}
}

// TestMirrorSyncSkipsRemotesLeftOutOfUpdates checks that a mirror sync
// fetches from the remotes git's remote update fetches from: a remote whose
// remote.<name>.skipDefaultUpdate or remote.<name>.skipFetchAll is true is
// left out, so its branch is not fetched and nothing connects to it, while
// the mirror's other remote syncs.
func TestMirrorSyncSkipsRemotesLeftOutOfUpdates(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	addr, connections := test.CountConnections(t)
	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	urls, commit, _ := syncSources(t, h, "origin", "skipped-update", "skipped-fetch-all")
	path := h.mirror(t, "opted-out", admin)
	for name, url := range urls {
		commit(name, "# "+name+"\n")
		test.RunGit(t, path, "remote", "add", name, url)
	}
	test.RunGit(t, path, "config", "remote.skipped-update.skipDefaultUpdate", "true")
	test.RunGit(t, path, "config", "remote.skipped-fetch-all.skipFetchAll", "yes")
	test.RunGit(t, path, "remote", "add", "skipped-internal", "http://"+addr+"/x.git")
	test.RunGit(t, path, "config", "remote.skipped-internal.skipDefaultUpdate", "true")

	h.sync()

	if got := mirrorReadme(t, path, "refs/remotes/origin/main"); got != "# origin\n" {
		t.Errorf("origin's main has README %q, want it synced", got)
	}
	for _, name := range []string{"skipped-update", "skipped-fetch-all"} {
		if got := mirrorReadme(t, path, "refs/remotes/"+name+"/main"); got != "" {
			t.Errorf("%s's main was fetched (README %q), want it left out", name, got)
		}
	}
	if n := connections(); n != 0 {
		t.Errorf("mirror sync made %d connections to a remote left out of updates, want 0", n)
	}
}

// TestMirrorSyncKeepsEveryRemotesRefs checks that a mirror sync keeps the
// refs each of the mirror's remotes provides when one remote's refspec
// covers another's: a mirror remote with +refs/*:refs/* beside a tracking
// remote whose refs/remotes/<name>/* falls under it, whichever of the two
// comes first in the mirror's list of remotes. After each of two syncs,
// both remotes' branches are there with the content last committed to their
// sources, a branch deleted at its own remote is gone, and the sync has
// published its remote-pulled event.
func TestMirrorSyncKeepsEveryRemotesRefs(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	h := newMirrorHarness(t)
	var logs bytes.Buffer
	h.ctx = log.WithContext(h.ctx, log.New(&logs))
	published := &eventRecorder{}
	h.ctx = events.WithPublisher(h.ctx, published)
	admin, err := h.be.CreateUser(h.ctx, "mirror-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}

	// git remote lists remotes by name: "upstream" comes after the mirror
	// remote "origin", "backup" before it.
	cases := map[string]string{"tracking-last": "upstream", "tracking-first": "backup"}
	var sources []string
	for name := range cases {
		sources = append(sources, name+"-mirror", name+"-tracking")
	}
	urls, commit, root := syncSources(t, h, sources...)
	branch := func(source string, args ...string) {
		t.Helper()
		test.RunGit(t, filepath.Join(root, source+".git"), append([]string{"branch"}, args...)...)
	}
	paths := map[string]string{}
	for name, tracking := range cases {
		commit(name+"-mirror", "# "+name+" mirror 1\n")
		branch(name+"-mirror", "feature", "main")
		commit(name+"-tracking", "# "+name+" tracking 1\n")
		branch(name+"-tracking", "topic", "main")
		path := h.mirror(t, name, admin, [2]string{"origin", urls[name+"-mirror"]})
		test.RunGit(t, path, "remote", "add", tracking, urls[name+"-tracking"])
		paths[name] = path
	}

	check := func(round int) {
		t.Helper()
		for name, tracking := range cases {
			want := map[string]string{
				"refs/heads/main":                    fmt.Sprintf("# %s mirror %d\n", name, round),
				"refs/remotes/" + tracking + "/main": fmt.Sprintf("# %s tracking %d\n", name, round),
			}
			gone := []string{}
			if round == 1 {
				want["refs/heads/feature"] = "# " + name + " mirror 1\n"
				want["refs/remotes/"+tracking+"/topic"] = "# " + name + " tracking 1\n"
			} else {
				gone = append(gone, "refs/heads/feature", "refs/remotes/"+tracking+"/topic")
			}
			for ref, readme := range want {
				if got := mirrorReadme(t, paths[name], ref); got != readme {
					t.Errorf("after sync %d of %s, %s has README %q, want %q", round, name, ref, got, readme)
				}
			}
			for _, ref := range gone {
				if got := mirrorReadme(t, paths[name], ref); got != "" {
					t.Errorf("after sync %d of %s, %s is still there; its branch was deleted at its remote", round, name, ref)
				}
			}
			if n := published.pulled(name); n != round {
				t.Errorf("after sync %d, %s has %d remote-pulled events, want %d", round, name, n, round)
			}
		}
	}

	h.sync()
	check(1)

	for name := range cases {
		commit(name+"-mirror", "# "+name+" mirror 2\n")
		branch(name+"-mirror", "-D", "feature")
		commit(name+"-tracking", "# "+name+" tracking 2\n")
		branch(name+"-tracking", "-D", "topic")
	}
	h.sync()
	check(2)

	if strings.Contains(logs.String(), "error syncing mirror") || strings.Contains(logs.String(), "skipping mirror sync") {
		t.Errorf("mirror sync logged an error:\n%s", logs.String())
	}
}
