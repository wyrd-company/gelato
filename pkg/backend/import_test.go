package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test"
	"github.com/wyrd-company/gelato/pkg/test/testdb"
	"golang.org/x/crypto/ssh"
)

// newImportBackend returns a backend on a database of its own, of the kind
// the environment selects, in a temporary data path, configured from the
// environment.
func newImportBackend(t *testing.T) (*Backend, *config.Config) {
	t.Helper()

	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	// The environment carries settings a test sets with t.Setenv, as an
	// operator would.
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
		principals = []string{"user:certimporteradmin", "role:admin"}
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

// TestImportRepositoryRefusesInternalAddresses checks that an import from a
// remote on a loopback address is refused before anything connects to it,
// whatever form the address is written in, and that an LFS endpoint given at
// import is checked the same way. Server admins are held to it too.
func TestImportRepositoryRefusesInternalAddresses(t *testing.T) {
	addr, connections := test.CountConnections(t)
	_, port, _ := strings.Cut(addr, ":")

	remotes := []string{
		"http://127.0.0.1:" + port + "/x.git",
		"https://127.0.0.1:" + port + "/x.git",
		"http://localhost:" + port + "/x.git",
		"http://[::ffff:127.0.0.1]:" + port + "/x.git",
		"git://127.0.0.1:" + port + "/x.git",
		// Go and libcurl read these forms differently.
		"http://0177.0.0.1:" + port + "/x.git",
		"http://127.1:" + port + "/x.git",
		"http://2130706433:" + port + "/x.git",
		// Go cannot parse this one; git can.
		"http://a{b@127.0.0.1:" + port + "/x.git",
	}

	be, _ := newImportBackend(t)
	for _, admin := range []bool{false, true} {
		for kind, user := range importers(t, be, admin) {
			t.Run(fmt.Sprintf("%s admin=%t", kind, admin), func(t *testing.T) {
				for _, remote := range remotes {
					_, err := importWithin(t, 30*time.Second, be, "internal", user, remote, proto.RepositoryOptions{})
					if !errors.Is(err, proto.ErrInvalidRemote) {
						t.Errorf("import from %q: error = %v, want %v", remote, err, proto.ErrInvalidRemote)
					}
				}

				// A public remote with an LFS endpoint on the loopback
				// address is refused before anything is cloned.
				_, err := importWithin(t, 30*time.Second, be, "internal", user, "https://1.1.1.1/x.git", proto.RepositoryOptions{
					LFSEndpoint: "http://127.0.0.1:" + port + "/x.git/info/lfs",
				})
				if !errors.Is(err, proto.ErrInvalidRemote) {
					t.Errorf("import with a loopback LFS endpoint: error = %v, want %v", err, proto.ErrInvalidRemote)
				}

				if _, err := be.Repository(context.Background(), "internal"); !errors.Is(err, proto.ErrRepoNotFound) {
					t.Errorf("repository after refused imports: %v, want %v", err, proto.ErrRepoNotFound)
				}
			})
		}
	}

	if n := connections(); n != 0 {
		t.Errorf("refused imports made %d connections to the loopback address, want 0", n)
	}
}

// TestImportRepositorySSHRemotesNeedAdmin checks that, with no allowed ssh
// hosts configured, only a server admin may import from an ssh remote. git
// presents the server's client key to the host an ssh remote names.
func TestImportRepositorySSHRemotesNeedAdmin(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	addr, connections := test.CountConnections(t)
	_, port, _ := strings.Cut(addr, ":")
	remotes := []string{
		"ssh://git@127.0.0.1:" + port + "/x.git",
		"git+ssh://git@127.0.0.1:" + port + "/x.git",
		"[git@127.0.0.1:" + port + "]:x.git",
	}

	be, _ := newImportBackend(t)
	for kind, user := range importers(t, be, false) {
		t.Run(kind, func(t *testing.T) {
			for _, remote := range remotes {
				_, err := importWithin(t, 30*time.Second, be, "ssh-import", user, remote, proto.RepositoryOptions{})
				if !errors.Is(err, proto.ErrUnauthorized) {
					t.Errorf("import from %q: error = %v, want %v", remote, err, proto.ErrUnauthorized)
				}
			}
			// An ssh LFS endpoint is refused too: LFS objects are fetched
			// only from http and https endpoints.
			_, err := importWithin(t, 30*time.Second, be, "ssh-import", user, "https://1.1.1.1/x.git", proto.RepositoryOptions{
				LFSEndpoint: remotes[0],
			})
			if !errors.Is(err, proto.ErrUnsupportedLFSEndpoint) {
				t.Errorf("import with an ssh LFS endpoint: error = %v, want %v", err, proto.ErrUnsupportedLFSEndpoint)
			}
		})
	}
	if n := connections(); n != 0 {
		t.Fatalf("refused ssh imports made %d connections, want 0", n)
	}

	// A server admin may name any ssh host. Nothing at the address speaks
	// ssh, so the clone fails after connecting.
	for kind, user := range importers(t, be, true) {
		t.Run(kind+" admin", func(t *testing.T) {
			before := connections()
			_, err := importWithin(t, 30*time.Second, be, "ssh-import", user, remotes[0], proto.RepositoryOptions{})
			if err == nil || err.Error() != "import failed" {
				t.Errorf("admin import from %q: error = %v, want %q", remotes[0], err, "import failed")
			}
			if connections() == before {
				t.Errorf("admin import from %q did not connect", remotes[0])
			}
		})
	}
}

// TestImportRepositoryAllowedSSHHosts checks that configured allowed ssh
// hosts let any importer use them, by host and port, and that no one, server
// admins included, may use another ssh host.
func TestImportRepositoryAllowedSSHHosts(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	allowedAddr, allowedConnections := test.CountConnections(t)
	otherAddr, otherConnections := test.CountConnections(t)
	t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", allowedAddr)

	be, _ := newImportBackend(t)
	for _, admin := range []bool{false, true} {
		for kind, user := range importers(t, be, admin) {
			t.Run(fmt.Sprintf("%s admin=%t", kind, admin), func(t *testing.T) {
				before := allowedConnections()
				_, err := importWithin(t, 30*time.Second, be, "ssh-import", user, "ssh://git@"+allowedAddr+"/x.git", proto.RepositoryOptions{})
				if err == nil || err.Error() != "import failed" {
					t.Errorf("import from the allowed host: error = %v, want %q", err, "import failed")
				}
				if allowedConnections() == before {
					t.Error("import from the allowed host did not connect")
				}

				for _, remote := range []string{
					"ssh://git@" + otherAddr + "/x.git",
					"[git@" + otherAddr + "]:x.git",
				} {
					_, err := importWithin(t, 30*time.Second, be, "ssh-import", user, remote, proto.RepositoryOptions{})
					if !errors.Is(err, proto.ErrInvalidRemote) {
						t.Errorf("import from %q: error = %v, want %v", remote, err, proto.ErrInvalidRemote)
					}
				}
			})
		}
	}
	if n := otherConnections(); n != 0 {
		t.Errorf("imports from a host that is not allowed made %d connections, want 0", n)
	}
}

// TestImportRepositoryFromSSHRemote checks that a server admin imports a
// repository over ssh with the server's client key, and that the host key is
// recorded in the server's known_hosts file.
func TestImportRepositoryFromSSHRemote(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	be, cfg := newImportBackend(t)
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	head := test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)

	for kind, user := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			name := "imported-" + strings.ReplaceAll(kind, " ", "-")
			repo, err := importWithin(t, 30*time.Second, be, name, user, "ssh://git@"+srv.Addr+"/source.git", proto.RepositoryOptions{})
			if err != nil {
				t.Fatalf("import over ssh: %v", err)
			}
			if got := strings.TrimSpace(test.RunGit(t, be.repoPath(repo.Name()), "rev-parse", "refs/heads/main")); got != head {
				t.Errorf("imported main = %s, want %s", got, head)
			}
		})
	}

	knownHosts, err := os.ReadFile(filepath.Join(cfg.DataPath, "ssh", "known_hosts"))
	if err != nil || len(knownHosts) == 0 {
		t.Errorf("known_hosts after an ssh import: %v (%d bytes), want the host key recorded", err, len(knownHosts))
	}
}

// TestImportRepositoryLFSDisabled checks that with LFS turned off an import
// that asks for LFS objects records the endpoint but fetches nothing. The
// endpoint is a public address that does not serve this repository, so a
// fetch would fail the import.
func TestImportRepositoryLFSDisabled(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	t.Setenv("GELATO_LFS_ENABLED", "false")
	be, cfg := newImportBackend(t)
	if cfg.LFS.Enabled {
		t.Fatal("LFS is on, want it off")
	}
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	files := make(map[string]string, lfsBatch)
	for i, o := range lfsObjects("source", lfsBatch) {
		files[fmt.Sprintf("object-%02d.bin", i)] = o.pointer.String()
	}
	test.CommitFilesToBareRepository(t, filepath.Join(root, "source.git"), files)
	srv := test.ServeGitOverSSH(t, root, clientKey)

	endpoint := "https://1.1.1.1/x.git/info/lfs"
	for kind, user := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			name := "lfs-off-" + strings.ReplaceAll(kind, " ", "-")
			repo, err := importWithin(t, 30*time.Second, be, name, user, "ssh://git@"+srv.Addr+"/source.git", proto.RepositoryOptions{LFSEndpoint: endpoint})
			if err != nil {
				t.Fatalf("import with LFS off: %v", err)
			}
			if got := strings.TrimSpace(test.RunGit(t, be.repoPath(repo.Name()), "config", "lfs.url")); got != endpoint {
				t.Errorf("lfs.url = %q, want %q", got, endpoint)
			}
			if files := storedLFSFiles(t, cfg, repo); len(files) != 0 {
				t.Errorf("stored LFS objects %q, want none", files)
			}
		})
	}
}

// TestImportRepositoryRefusesAmbiguousRemotes checks that a remote whose host
// git and Go could read differently is refused before anything connects, for
// users who are not admins, with and without allowed ssh hosts.
func TestImportRepositoryRefusesAmbiguousRemotes(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	addr, connections := test.CountConnections(t)
	host, port, _ := strings.Cut(addr, ":")
	t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", "allowed.invalid")
	be, _ := newImportBackend(t)

	remotes := []string{
		"git://" + addr + "%2F@1.1.1.1/repo",
		"git://" + host + "%2F@1.1.1.1:" + port + "/repo",
		"git://1.1.1.1?@" + addr + "/repo",
		"git://1.1.1.1/x@[" + host + "]:" + port + "/repo",
		"ssh://allowed.invalid?@" + addr + "/repo",
		"ssh://allowed.invalid#@" + addr + "/repo",
		"ssh://" + addr + "%2F@allowed.invalid/repo",
		"ssh://git@" + host + ":" + port + "%2F@allowed.invalid/repo",
		"ssh://allowed.invalid/x@[" + host + "]:" + port + "/repo",
		"[git@allowed.invalid:22]:x@[" + host + "]:repo",
		"git@allowed.invalid:x@[" + host + "]:repo",
	}
	for kind, user := range importers(t, be, false) {
		t.Run(kind, func(t *testing.T) {
			for _, remote := range remotes {
				_, err := importWithin(t, 30*time.Second, be, "ambiguous", user, remote, proto.RepositoryOptions{})
				if !errors.Is(err, proto.ErrInvalidRemote) {
					t.Errorf("import from %q: error = %v, want %v", remote, err, proto.ErrInvalidRemote)
				}
			}
		})
	}
	if n := connections(); n != 0 {
		t.Errorf("refused imports made %d connections, want 0", n)
	}
}

// TestImportRepositoryAllowedHostIsTheHostReached checks that with allowed
// ssh hosts configured, a user who is not an admin cannot import from
// another host by naming an allowed host in a form git reads differently.
func TestImportRepositoryAllowedHostIsTheHostReached(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", "allowed.invalid")
	be, cfg := newImportBackend(t)
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)

	for kind, user := range importers(t, be, false) {
		t.Run(kind, func(t *testing.T) {
			for i, remote := range []string{
				"ssh://git@" + srv.Addr + "/source.git",
				"ssh://allowed.invalid?@" + srv.Addr + "/source.git",
				"ssh://git@allowed.invalid#@" + srv.Addr + "/source.git",
			} {
				name := fmt.Sprintf("elsewhere-%s-%d", strings.ReplaceAll(kind, " ", "-"), i)
				repo, err := importWithin(t, 30*time.Second, be, name, user, remote, proto.RepositoryOptions{})
				if err == nil {
					t.Errorf("import from %q succeeded (%s), want it refused", remote, repo.Name())
					continue
				}
				if !errors.Is(err, proto.ErrInvalidRemote) {
					t.Errorf("import from %q: error = %v, want %v", remote, err, proto.ErrInvalidRemote)
				}
			}
		})
	}
	if n := srv.Connections(); n != 0 {
		t.Errorf("refused imports made %d ssh connections, want 0", n)
	}
}

// TestImportRepositoryKeepsExistingRepository checks that an import that
// names an existing repository, or a name another import has claimed, is
// refused with "repository already exists" before anything is cloned, and
// leaves what is there untouched.
func TestImportRepositoryKeepsExistingRepository(t *testing.T) {
	be, _ := newImportBackend(t)
	ctx := context.Background()

	for kind, user := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			name := "taken-" + strings.ReplaceAll(kind, " ", "-")
			if _, err := be.CreateRepository(ctx, name, user, proto.RepositoryOptions{}); err != nil {
				t.Fatal(err)
			}
			head := test.CommitToBareRepository(t, be.repoPath(name), "README.md", "# taken\n")

			// Nothing listens on port 1, so a clone would fail and clean up.
			_, err := importWithin(t, 30*time.Second, be, name, user, "ssh://127.0.0.1:1/x.git", proto.RepositoryOptions{})
			if !errors.Is(err, proto.ErrRepoExist) {
				t.Errorf("import onto an existing repository: error = %v, want %v", err, proto.ErrRepoExist)
			}
			if got := strings.TrimSpace(test.RunGit(t, be.repoPath(name), "rev-parse", "refs/heads/main")); got != head {
				t.Errorf("existing repository's main = %q, want %s", got, head)
			}
			if _, err := be.Repository(ctx, name); err != nil {
				t.Errorf("existing repository after the import: %v", err)
			}

			// A name another import has claimed but not recorded yet.
			claimed := "claimed-" + strings.ReplaceAll(kind, " ", "-")
			if err := os.MkdirAll(be.repoPath(claimed), 0o755); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(be.repoPath(claimed), "being-cloned")
			if err := os.WriteFile(marker, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = importWithin(t, 30*time.Second, be, claimed, user, "ssh://127.0.0.1:1/x.git", proto.RepositoryOptions{})
			if !errors.Is(err, proto.ErrRepoExist) {
				t.Errorf("import of a claimed name: error = %v, want %v", err, proto.ErrRepoExist)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Errorf("claimed directory after the import: %v", err)
			}
		})
	}
}

// TestImportRepositoryNetworkEntriesAllowAddressesOnly checks that allowed
// address and network entries allow ssh remotes written as addresses inside
// them, and never a hostname, even one that resolves inside them.
func TestImportRepositoryNetworkEntriesAllowAddressesOnly(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	keyPath := filepath.Join(t.TempDir(), "client_ed25519")
	clientKey := test.WriteClientKey(t, keyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)
	_, port, _ := strings.Cut(srv.Addr, ":")

	// localhost resolves to the loopback addresses these entries name.
	t.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
	t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", "127.0.0.0/8:"+port+",[::1/128]:"+port)
	be, _ := newImportBackend(t)

	for kind, user := range importers(t, be, false) {
		t.Run(kind, func(t *testing.T) {
			name := strings.ReplaceAll(kind, " ", "-")

			before := srv.Connections()
			_, err := importWithin(t, 30*time.Second, be, "by-name-"+name, user, "ssh://git@localhost:"+port+"/source.git", proto.RepositoryOptions{})
			if !errors.Is(err, proto.ErrInvalidRemote) {
				t.Errorf("import from a hostname under network entries: error = %v, want %v", err, proto.ErrInvalidRemote)
			}
			if n := srv.Connections() - before; n != 0 {
				t.Errorf("refused import made %d ssh connections, want 0", n)
			}

			if _, err := importWithin(t, 30*time.Second, be, "by-address-"+name, user, "ssh://git@"+srv.Addr+"/source.git", proto.RepositoryOptions{}); err != nil {
				t.Errorf("import from an address inside the network: %v", err)
			}
		})
	}
}

// TestImportRepositoryRefusesRewrittenRemotes checks that an import is
// refused, before anything connects, when a url.<base>.insteadOf or
// pushInsteadOf rule in git's global configuration would rewrite its remote
// or its LFS endpoint.
func TestImportRepositoryRefusesRewrittenRemotes(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	addr, connections := test.CountConnections(t)
	global := filepath.Join(t.TempDir(), "gitconfig")
	rules := "[url \"ssh://git@" + addr + "/\"]\n\tinsteadOf = https://1.1.1.1/\n" +
		"[url \"ssh://git@" + addr + "/lfs/\"]\n\tpushInsteadOf = https://1.0.0.1/\n"
	if err := os.WriteFile(global, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	be, _ := newImportBackend(t)

	for kind, user := range importers(t, be, true) {
		t.Run(kind, func(t *testing.T) {
			for _, tc := range []struct {
				remote string
				opts   proto.RepositoryOptions
			}{
				{"https://1.1.1.1/x.git", proto.RepositoryOptions{}},
				{"https://8.8.8.8/x.git", proto.RepositoryOptions{LFSEndpoint: "https://1.0.0.1/x.git"}},
			} {
				_, err := importWithin(t, 30*time.Second, be, "rewritten", user, tc.remote, tc.opts)
				if !errors.Is(err, proto.ErrInvalidRemote) {
					t.Errorf("import from %q (%+v): error = %v, want %v", tc.remote, tc.opts, err, proto.ErrInvalidRemote)
				}
			}
		})
	}
	if n := connections(); n != 0 {
		t.Errorf("refused imports made %d connections, want 0", n)
	}
}

// TestImportRepositoryChecksTheCloneConfiguration checks that an import is
// checked against the git configuration its clone uses, including the parts
// that apply only inside the new repository: an include conditional on the
// repository's path or on its remote's URL, and the config file of
// init.templateDir. A url.<base>.insteadOf rule or an
// http.<url>.followRedirects setting in any of them, as in the global
// configuration, refuses the import; nothing is left behind and nothing is
// connected to.
func TestImportRepositoryChecksTheCloneConfiguration(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	addr, connections := test.CountConnections(t)
	be, cfg := newImportBackend(t)
	users := importers(t, be, true)
	dir := t.TempDir()
	write := func(t *testing.T, content string) string {
		t.Helper()
		f, err := os.CreateTemp(dir, "config-")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close() //nolint:errcheck
		if _, err := f.WriteString(content); err != nil {
			t.Fatal(err)
		}
		return f.Name()
	}

	for _, setting := range []struct {
		name, config string
		want         error
	}{
		{"rewrite rule", "[url \"ssh://git@" + addr + "/\"]\n\tinsteadOf = https://1.1.1.1/\n", errRewrittenURL},
		{"redirect setting", "[http \"https://1.1.1.1/\"]\n\tfollowRedirects = true\n", errRedirectsAllowed},
	} {
		for _, place := range []string{"global", "gitdir include", "hasconfig include", "template"} {
			t.Run(setting.name+" in "+place, func(t *testing.T) {
				var global string
				switch place {
				case "global":
					global = setting.config
				case "gitdir include":
					global = fmt.Sprintf("[includeIf \"gitdir:%s/\"]\n\tpath = %s\n",
						filepath.Join(cfg.DataPath, "repos"), write(t, setting.config))
				case "hasconfig include":
					global = fmt.Sprintf("[includeIf \"hasconfig:remote.*.url:https://1.1.1.1/**\"]\n\tpath = %s\n",
						write(t, setting.config))
				case "template":
					template := t.TempDir()
					if err := os.WriteFile(filepath.Join(template, "config"), []byte(setting.config), 0o600); err != nil {
						t.Fatal(err)
					}
					global = fmt.Sprintf("[init]\n\ttemplateDir = %s\n", template)
				}
				t.Setenv("GIT_CONFIG_GLOBAL", write(t, global))

				for kind, user := range users {
					_, err := importWithin(t, 30*time.Second, be, "configured", user, "https://1.1.1.1/x.git", proto.RepositoryOptions{})
					if !errors.Is(err, proto.ErrInvalidRemote) || !errors.Is(err, setting.want) {
						t.Errorf("%s import: error = %v, want %v and %v", kind, err, proto.ErrInvalidRemote, setting.want)
					}
					if _, err := os.Stat(be.repoPath("configured")); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("%s import left the repository directory behind: %v", kind, err)
					}
				}
			})
		}
	}
	if n := connections(); n != 0 {
		t.Errorf("refused imports made %d connections, want 0", n)
	}
}

// TestImportRepositoryChecksTheCloneRemote checks that an import's clone
// fetches only from the checked remote. git clone names its remote by
// clone.defaultRemoteName ("origin" by default), reads that remote's URLs
// from every configuration scope and fetches from the first. So the import
// is refused while git's configuration has settings of its own for that
// remote, in the global configuration or in an include the remote's URL
// selects, and nothing connects to the URL or proxy configured there. Settings for
// "origin" do not matter when clone.defaultRemoteName names another remote.
func TestImportRepositoryChecksTheCloneRemote(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	addr, connections := test.CountConnections(t)
	be, cfg := newImportBackend(t)
	clientKey := test.WriteClientKey(t, cfg.SSH.ClientKeyPath)
	root := t.TempDir()
	test.CommitToBareRepository(t, filepath.Join(root, "source.git"), "README.md", "# Source\n")
	srv := test.ServeGitOverSSH(t, root, clientKey)
	source := "ssh://git@" + srv.Addr + "/source.git"
	elsewhere := "ssh://git@" + addr + "/x.git"
	users := importers(t, be, true)

	dir := t.TempDir()
	write := func(t *testing.T, content string) string {
		t.Helper()
		f, err := os.CreateTemp(dir, "config-")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close() //nolint:errcheck
		if _, err := f.WriteString(content); err != nil {
			t.Fatal(err)
		}
		return f.Name()
	}
	// git refuses a remote URL in a file a hasconfig include brings in, so
	// the include sets another of the remote's settings.
	included := write(t, "[remote \"origin\"]\n\tproxy = http://"+addr+"\n")

	for i, tc := range []struct {
		name, global, remoteName string
		refused                  bool
	}{
		{"origin URL in global configuration", "[remote \"origin\"]\n\turl = " + elsewhere + "\n", "origin", true},
		{"other origin setting in global configuration", "[remote \"origin\"]\n\tproxy = http://" + addr + "\n", "origin", true},
		{"URL for the default remote name", "[clone]\n\tdefaultRemoteName = upstream\n[remote \"upstream\"]\n\turl = " + elsewhere + "\n", "upstream", true},
		{"setting from an include the remote selects", "[includeIf \"hasconfig:remote.*.url:" + source + "\"]\n\tpath = " + included + "\n", "origin", true},
		{"origin URL with another default remote name", "[clone]\n\tdefaultRemoteName = upstream\n[remote \"origin\"]\n\turl = " + elsewhere + "\n", "upstream", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GIT_CONFIG_GLOBAL", write(t, tc.global))
			for kind, user := range users {
				name := fmt.Sprintf("clone-remote-%d-%s", i, strings.ReplaceAll(kind, " ", "-"))
				_, err := importWithin(t, 30*time.Second, be, name, user, source, proto.RepositoryOptions{})
				if tc.refused {
					if !errors.Is(err, proto.ErrInvalidRemote) || !errors.Is(err, errRemoteConfigured) {
						t.Errorf("%s import: error = %v, want %v and %v", kind, err, proto.ErrInvalidRemote, errRemoteConfigured)
					}
					if _, err := os.Stat(be.repoPath(name)); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("%s import left the repository directory behind: %v", kind, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%s import: %v", kind, err)
				}
				if got := strings.TrimSpace(test.RunGit(t, be.repoPath(name), "config", "--local", "remote."+tc.remoteName+".url")); got != source {
					t.Errorf("%s import: remote %s URL = %q, want %q", kind, tc.remoteName, got, source)
				}
			}
		})
	}
	if n := connections(); n != 0 {
		t.Errorf("imports made %d connections to the configured URL or proxy, want 0", n)
	}
}

// resolveHostsTo makes every remote hostname resolve to addr for the rest of
// the test.
func resolveHostsTo(t *testing.T, addr string) {
	t.Helper()
	t.Cleanup(ssrf.SetLookupHostForTesting(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(addr)}}, nil
	}))
}

// wantPins returns the configuration entries the check gives git for remote,
// failing the test unless there is at least one.
func wantPins(t *testing.T, remote string) []ssrf.GitConfigEntry {
	t.Helper()
	v, err := ssrf.ValidateGitRemote(context.Background(), remote, ssrf.GitRemotePolicy{})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Config) == 0 {
		t.Fatalf("no pin for %s", remote)
	}
	return v.Config
}

// TestImportRepositoryPinsTheCheckedAddress checks that an import's clone
// is given the address that was checked: for https and git:// remotes on a
// made-up hostname, and for a database admin and a certificate admin, the
// git clone into the import's own directory receives every pin the check
// produced.
func TestImportRepositoryPinsTheCheckedAddress(t *testing.T) {
	resolveHostsTo(t, "1.1.1.1")
	be, _ := newImportBackend(t)
	calls := test.RecordGit(t, "clone")

	for kind, user := range importers(t, be, true) {
		for i, remote := range []string{"https://pinned.example/x.git", "git://pinned.example/x.git"} {
			name := fmt.Sprintf("pinned-%d-%s", i, strings.ReplaceAll(kind, " ", "-"))
			// The stand-in records the clone and fails it.
			if _, err := importWithin(t, 30*time.Second, be, name, user, remote, proto.RepositoryOptions{}); err == nil {
				t.Fatalf("%s import of %s succeeded, want the recorded clone to fail", kind, remote)
			}
			var clone *test.GitCall
			for _, c := range calls() {
				if slices.Contains(c.Args, be.repoPath(name)) {
					if clone != nil {
						t.Fatalf("%s import of %s ran more than one git clone into %s", kind, remote, be.repoPath(name))
					}
					clone = &c
				}
			}
			if clone == nil {
				t.Fatalf("%s import of %s ran no git clone into %s", kind, remote, be.repoPath(name))
			}
			if !slices.Contains(clone.Args, remote) {
				t.Errorf("%s clone into %s is not from %s: %v", kind, be.repoPath(name), remote, clone.Args)
			}
			for _, pin := range wantPins(t, remote) {
				if !clone.Has(pin.Key, pin.Value) {
					t.Errorf("%s clone of %s lacks %s=%s: %v", kind, remote, pin.Key, pin.Value, clone.Config)
				}
			}
		}
	}
}
