package backend

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/hooks"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
)

const zeroHash = "0000000000000000000000000000000000000000"

// repositoryWithRemote creates a repository owned by owner with one commit
// on main and origin set to remote, and returns the commit's hash.
func repositoryWithRemote(t *testing.T, be *Backend, name string, owner proto.User, remote string) string {
	t.Helper()

	if _, err := be.CreateRepository(context.Background(), name, owner, proto.RepositoryOptions{}); err != nil {
		t.Fatal(err)
	}
	path := be.repoPath(name)
	head := test.CommitToBareRepository(t, path, "README.md", "# "+name+"\n")
	test.RunGit(t, path, "remote", "add", "origin", remote)
	return head
}

// TestPushUpdatedRefRefusesInternalRemote checks that a remote push to a
// stored remote on a loopback address is refused before anything connects
// to it, whoever owns the repository, and that a push to an ssh remote is
// refused for a repository whose owner is not a server admin.
func TestPushUpdatedRefRefusesInternalRemote(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	addr, connections := test.CountConnections(t)
	be, _ := newImportBackend(t)

	type pushCase struct {
		name, remote string
		owner        proto.User
	}
	var cases []pushCase
	users := importers(t, be, false)
	for _, admin := range []bool{false, true} {
		owners := users
		if admin {
			owners = importers(t, be, true)
		}
		for kind, owner := range owners {
			for _, remote := range []string{
				"http://" + addr + "/x.git",
				"git://" + addr + "/x.git",
			} {
				cases = append(cases, pushCase{fmt.Sprintf("%s admin=%t", kind, admin), remote, owner})
			}
		}
	}
	cases = append(cases,
		pushCase{"database user over ssh", "ssh://git@" + addr + "/x.git", users["database user"]},
		pushCase{"database user over scp-style ssh", "[git@" + addr + "]:x.git", users["database user"]},
		pushCase{"database user, encoded slash", "git://" + addr + "%2F@1.1.1.1/x.git", users["database user"]},
	)

	for i, tc := range cases {
		t.Run(tc.name+" "+tc.remote, func(t *testing.T) {
			name := fmt.Sprintf("push-%d", i)
			head := repositoryWithRemote(t, be, name, tc.owner, tc.remote)
			err := be.PushUpdatedRef(context.Background(), name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head})
			if err == nil {
				t.Errorf("push to %q succeeded, want it refused", tc.remote)
			}
		})
	}

	if n := connections(); n != 0 {
		t.Errorf("refused pushes made %d connections, want 0", n)
	}
}

// TestPushUpdatedRefOverSSH checks that a remote push reaches an ssh remote
// with the server's client key, for a repository owned by a server admin and
// for one with no owning user.
func TestPushUpdatedRefOverSSH(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	be, cfg := newImportBackend(t)
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	srv := test.ServeGitOverSSH(t, root, clientKey)

	owners := importers(t, be, true)
	owners["no owning user"] = importers(t, be, false)["certificate"]
	for kind, owner := range owners {
		t.Run(kind, func(t *testing.T) {
			target := strings.ReplaceAll(kind, " ", "-") + ".git"
			test.RunGit(t, root, "init", "--bare", target)
			name := "pushed-" + strings.ReplaceAll(kind, " ", "-")
			head := repositoryWithRemote(t, be, name, owner, "ssh://git@"+srv.Addr+"/"+target)

			if err := be.PushUpdatedRef(context.Background(), name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head}); err != nil {
				t.Fatalf("push over ssh: %v", err)
			}
			if got := strings.TrimSpace(test.RunGit(t, filepath.Join(root, target), "rev-parse", "refs/heads/main")); got != head {
				t.Errorf("remote main = %s, want %s", got, head)
			}
		})
	}
}

// TestPushUpdatedRefStopsAtTheTimeLimit checks that a remote push to a
// remote that accepts the connection and then stalls stops at
// remote_push.timeout with an error saying so, and that no process stays
// connected to the remote. Repositories owned by a database admin, a
// certificate admin, no user, and users who are not admins with the
// remote's host allowed are checked.
func TestPushUpdatedRefStopsAtTheTimeLimit(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	keyPath := filepath.Join(t.TempDir(), "client_ed25519")
	t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
	remotes := stalledRemotes(t, &config.Config{SSH: config.SSHConfig{ClientKeyPath: keyPath}})
	var hosts []string
	for _, r := range remotes {
		hosts = append(hosts, strings.TrimSuffix(strings.TrimPrefix(r.url, "ssh://git@"), "/x.git"))
	}
	t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", strings.Join(hosts, ","))
	t.Setenv("GELATO_REMOTE_PUSH_ENABLED", "true")
	t.Setenv("GELATO_REMOTE_PUSH_TIMEOUT", "2s")
	be, _ := newImportBackend(t)

	owners := map[string]proto.User{}
	for kind, u := range importers(t, be, true) {
		owners[kind+" admin"] = u
	}
	for kind, u := range importers(t, be, false) {
		owners[kind] = u
	}
	i := 0
	for kind, owner := range owners {
		for remoteKind, remote := range remotes {
			t.Run(kind+" "+remoteKind, func(t *testing.T) {
				i++
				name := fmt.Sprintf("stalled-push-%d", i)
				head := repositoryWithRemote(t, be, name, owner, remote.url)

				done := make(chan error, 1)
				start := time.Now()
				go func() {
					done <- be.PushUpdatedRef(context.Background(), name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head})
				}()
				var err error
				select {
				case err = <-done:
				case <-time.After(30 * time.Second):
					t.Fatal("push to a stalled remote did not return within 30s")
				}
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "stopped at remote_push.timeout (2s) while pushing") {
					t.Errorf("push error = %v, want it stopped at remote_push.timeout (2s) while pushing", err)
				}
				if elapsed := time.Since(start); elapsed < 2*time.Second {
					t.Errorf("push stopped after %s, before the 2s limit", elapsed)
				}
				waitClosed(t, remote)
			})
		}
	}
}

// TestPushUpdatedRefTimeLimitCoversRemoteCheck checks that the time limit
// starts before a remote push checks its remote: a push whose hostname
// lookup never answers stops at remote_push.timeout, for repositories owned
// by a database user and by no user.
func TestPushUpdatedRefTimeLimitCoversRemoteCheck(t *testing.T) {
	t.Setenv("GELATO_REMOTE_PUSH_ENABLED", "true")
	t.Setenv("GELATO_REMOTE_PUSH_TIMEOUT", "1s")
	be, _ := newImportBackend(t)
	lookups := stallLookups(t)

	for kind, owner := range importers(t, be, false) {
		t.Run(kind, func(t *testing.T) {
			name := "lookup-" + strings.ReplaceAll(kind, " ", "-")
			head := repositoryWithRemote(t, be, name, owner, "https://stalled.example/x.git")

			done := make(chan error, 1)
			go func() {
				done <- be.PushUpdatedRef(context.Background(), name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head})
			}()
			var err error
			select {
			case err = <-done:
			case <-time.After(30 * time.Second):
				t.Fatal("push whose remote check never finishes did not return within 30s")
			}
			if lookups() == 0 {
				t.Fatal("the push did not look the hostname up, so the test proves nothing")
			}
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "stopped at remote_push.timeout (1s) while checking the remote") {
				t.Errorf("push error = %v, want it stopped at remote_push.timeout (1s) while checking the remote", err)
			}
		})
	}
}

// TestPushUpdatedRefRefusesRewrittenRemote checks that a remote push is
// refused, before anything connects, when a pushInsteadOf rule in the
// repository's configuration would rewrite the URL it pushes to.
func TestPushUpdatedRefRefusesRewrittenRemote(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	addr, connections := test.CountConnections(t)
	be, _ := newImportBackend(t)
	for kind, owner := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			name := "rewritten-" + strings.ReplaceAll(kind, " ", "-")
			head := repositoryWithRemote(t, be, name, owner, "git://1.1.1.1/x.git")
			test.RunGit(t, be.repoPath(name), "config", "url.ssh://git@"+addr+"/.pushInsteadOf", "git://1.1.1.1/")
			if err := be.PushUpdatedRef(context.Background(), name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head}); err == nil {
				t.Error("push through a rewritten URL succeeded, want it refused")
			}
		})
	}
	if n := connections(); n != 0 {
		t.Errorf("refused pushes made %d connections, want 0", n)
	}
}

// TestPushUpdatedRefChecksRedirectSettings checks that a remote push to an
// https remote is refused while the repository's git configuration could
// follow HTTP redirects for it.
func TestPushUpdatedRefChecksRedirectSettings(t *testing.T) {
	be, _ := newImportBackend(t)
	for kind, owner := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			name := "redirects-" + strings.ReplaceAll(kind, " ", "-")
			head := repositoryWithRemote(t, be, name, owner, "https://1.1.1.1/x.git")
			test.RunGit(t, be.repoPath(name), "config", "http.https://1.1.1.1/.followRedirects", "true")
			err := be.PushUpdatedRef(context.Background(), name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head})
			if !errors.Is(err, errRedirectsAllowed) {
				t.Errorf("push: error = %v, want %v", err, errRedirectsAllowed)
			}
		})
	}
}

// TestPushUpdatedRefChecksPushURLs checks that a remote push checks the URLs
// git pushes to: a remote's pushurl when it has one, not its url. A push to
// an internal pushurl is refused, with nothing connecting to it, though the
// url is an allowed ssh remote; a push to an allowed pushurl goes ahead,
// though the url is internal.
func TestPushUpdatedRefChecksPushURLs(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	addr, connections := test.CountConnections(t)
	be, cfg := newImportBackend(t)
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	srv := test.ServeGitOverSSH(t, root, clientKey)
	internal := "http://" + addr + "/x.git"

	for kind, owner := range importers(t, be, true) {
		slug := strings.ReplaceAll(kind, " ", "-")
		t.Run(kind+" internal pushurl", func(t *testing.T) {
			target := "refused-" + slug + ".git"
			test.RunGit(t, root, "init", "--bare", target)
			name := "pushurl-internal-" + slug
			head := repositoryWithRemote(t, be, name, owner, "ssh://git@"+srv.Addr+"/"+target)
			test.RunGit(t, be.repoPath(name), "remote", "set-url", "--push", "origin", internal)

			if err := be.PushUpdatedRef(context.Background(), name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head}); err == nil {
				t.Error("push to an internal pushurl succeeded, want it refused")
			}
		})
		t.Run(kind+" internal url", func(t *testing.T) {
			target := "pushed-" + slug + ".git"
			test.RunGit(t, root, "init", "--bare", target)
			name := "pushurl-allowed-" + slug
			head := repositoryWithRemote(t, be, name, owner, internal)
			test.RunGit(t, be.repoPath(name), "remote", "set-url", "--push", "origin", "ssh://git@"+srv.Addr+"/"+target)

			if err := be.PushUpdatedRef(context.Background(), name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head}); err != nil {
				t.Fatalf("push to an allowed pushurl: %v", err)
			}
			if got := strings.TrimSpace(test.RunGit(t, filepath.Join(root, target), "rev-parse", "refs/heads/main")); got != head {
				t.Errorf("pushurl main = %s, want %s", got, head)
			}
		})
	}
	if n := connections(); n != 0 {
		t.Errorf("pushes made %d connections to the internal address, want 0", n)
	}
}

// TestPushUpdatedRefPinsTheCheckedAddress checks that a remote push is given
// the address that was checked: for https and git:// remotes on a made-up
// hostname, the git push command receives every pin the check produced.
func TestPushUpdatedRefPinsTheCheckedAddress(t *testing.T) {
	resolveHostsTo(t, "1.1.1.1")
	be, _ := newImportBackend(t)

	type pushCase struct{ kind, name, remote, head string }
	var cases []pushCase
	for kind, owner := range importers(t, be, true) {
		for i, remote := range []string{"https://pinned.example/x.git", "git://pinned.example/x.git"} {
			name := fmt.Sprintf("pinned-%d-%s", i, strings.ReplaceAll(kind, " ", "-"))
			cases = append(cases, pushCase{kind, name, remote, repositoryWithRemote(t, be, name, owner, remote)})
		}
	}

	// Recording starts after the repositories are made, which pushes too.
	calls := test.RecordGit(t, "push")
	for _, tc := range cases {
		// The stand-in records the push and fails it.
		if err := be.PushUpdatedRef(context.Background(), tc.name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: tc.head}); err == nil {
			t.Fatalf("%s push to %s succeeded, want the recorded push to fail", tc.kind, tc.remote)
		}
		dir, err := filepath.EvalSymlinks(be.repoPath(tc.name))
		if err != nil {
			t.Fatal(err)
		}
		var push *test.GitCall
		for _, c := range calls() {
			if c.Dir == dir {
				push = &c
			}
		}
		if push == nil {
			t.Fatalf("%s push to %s ran no git push", tc.kind, tc.remote)
		}
		for _, pin := range wantPins(t, tc.remote) {
			if !push.Has(pin.Key, pin.Value) {
				t.Errorf("%s push to %s lacks %s=%s: %v", tc.kind, tc.remote, pin.Key, pin.Value, push.Config)
			}
		}
	}
}

// TestPushUpdatedRefToARemoteNamedLikeAnOption checks that a remote push
// reaches the checked remote when the remote's name starts with a dash: git
// reads the name as the destination, not as an option, and the ref arrives
// at the remote.
func TestPushUpdatedRefToARemoteNamedLikeAnOption(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	be, cfg := newImportBackend(t)
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	srv := test.ServeGitOverSSH(t, root, clientKey)

	for kind, owner := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			slug := strings.ReplaceAll(kind, " ", "-")
			target := "dashed-" + slug + ".git"
			test.RunGit(t, root, "init", "--bare", target)
			name := "dashed-" + slug
			if _, err := be.CreateRepository(context.Background(), name, owner, proto.RepositoryOptions{}); err != nil {
				t.Fatal(err)
			}
			head := test.CommitToBareRepository(t, be.repoPath(name), "README.md", "# "+name+"\n")
			test.RunGit(t, be.repoPath(name), "config", "remote.-dash.url", "ssh://git@"+srv.Addr+"/"+target)

			if err := be.PushUpdatedRef(context.Background(), name, hooks.HookArg{RefName: "refs/heads/main", OldSha: zeroHash, NewSha: head}); err != nil {
				t.Fatalf("push to the remote named -dash: %v", err)
			}
			if got := strings.TrimSpace(test.RunGit(t, filepath.Join(root, target), "rev-parse", "refs/heads/main")); got != head {
				t.Errorf("remote main = %s, want %s", got, head)
			}
		})
	}
}
