package backend

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
