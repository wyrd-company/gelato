package testscript

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/keygen"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/test"
	"golang.org/x/crypto/ssh"
)

var (
	update    = flag.Bool("update", false, "update script files")
	keepGoing = flag.Bool("continue", false, "keep running a script after a failed command and report every failure")
	binPath   string
)

func PrepareBuildCommand(binPath string) *exec.Cmd {
	args := []string{"build", "-tags", "gelato_testscript", "-cover"}
	if _, disableRaceSet := os.LookupEnv("SOFT_SERVE_DISABLE_RACE_CHECKS"); !disableRaceSet {
		args = append(args, "-race")
	}
	args = append(args, "-o", binPath, filepath.Join("..", "cmd", "soft"))
	return exec.Command("go", args...) //nolint:noctx
}

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "soft-serve*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create temporary directory: %s", err)
		os.Exit(1)
	}
	defer os.RemoveAll(tmp)

	binPath = filepath.Join(tmp, "soft")
	if runtime.GOOS == "windows" {
		binPath += ".exe"
	}

	// Build the soft binary with -cover flag.
	cmd := PrepareBuildCommand(binPath)
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to build soft-serve binary: %s", err)
		os.Exit(1)
	}

	// Run tests
	os.Exit(m.Run())
}

func TestScript(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "source.git")
	test.CommitFilesToBareRepository(t, repo, map[string]string{
		".gitignore": "build/\n",
		"README.md":  "# Wizard Tutorial\n",
	})
	commit := test.CommitToBareRepository(t, repo, "CHANGELOG", "Initial changelog\n")
	stamp := strings.TrimSpace(test.RunGit(t, repo, "show", "-s", "--format=%ct", commit))
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	// Dumb Git HTTP serves the bare repository and its generated ref index.
	test.RunGit(t, repo, "update-server-info")
	fixture := httptest.NewServer(http.FileServer(http.Dir(root)))
	t.Cleanup(fixture.Close)
	runScripts(t, "./testdata", func(e *testscript.Env) error {
		e.Setenv("GELATO_TEST_GIT_HTTP_PORT", strconv.Itoa(fixture.Listener.Addr().(*net.TCPAddr).Port))
		e.Setenv("GIT_FIXTURE_URL", fixture.URL+"/source.git")
		e.Setenv("GIT_FIXTURE_COMMIT", commit)
		e.Setenv("GIT_FIXTURE_DATE", time.Unix(seconds, 0).UTC().Format(time.UnixDate))
		return nil
	})
}

func runScripts(t *testing.T, dir string, setup func(*testscript.Env) error) {
	flag.Parse()

	mkkey := func(name string) (string, *keygen.SSHKeyPair) {
		path := filepath.Join(t.TempDir(), name)
		pair, err := keygen.New(path, keygen.WithKeyType(keygen.Ed25519), keygen.WithWrite())
		if err != nil {
			t.Fatal(err)
		}
		return path, pair
	}

	admin1Key, admin1 := mkkey("admin1")
	_, admin2 := mkkey("admin2")
	user1Key, user1 := mkkey("user1")
	_, user2 := mkkey("user2")
	_, user3 := mkkey("user3")
	_, user4 := mkkey("user4")
	// stranger's key belongs to no account.
	_, stranger := mkkey("stranger")
	attackerKey, attacker := mkkey("attacker")
	attackerSigner := &maliciousSigner{
		publicKey: admin1.PublicKey(),
	}

	// Certificate authentication: an SSH CA stands in for OpenBao. Scripts
	// that turn certificate authentication on point the server at
	// $OPENBAO_PUBLIC_KEY_URL, which serves the CA public key.
	_, openbaoCA := mkkey("openbao-ca")
	openbao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, openbaoCA.AuthorizedKey())
	}))
	t.Cleanup(openbao.Close)

	// mkcert writes a key pair, and next to it the certificate the CA signs
	// for the given principals, where ssh -i finds it.
	mkcert := func(name string, principals ...string) (string, ssh.Signer) {
		path, pair := mkkey(name)
		now := time.Now()
		cert := &ssh.Certificate{
			Key:             pair.PublicKey(),
			CertType:        ssh.UserCert,
			KeyId:           name,
			ValidPrincipals: principals,
			ValidAfter:      uint64(now.Add(-time.Hour).Unix()),     //nolint:gosec
			ValidBefore:     uint64(now.Add(24 * time.Hour).Unix()), //nolint:gosec
		}
		if err := cert.SignCert(cryptorand.Reader, openbaoCA.Signer()); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+"-cert.pub", ssh.MarshalAuthorizedKey(cert), 0o600); err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewCertSigner(cert, pair.Signer())
		if err != nil {
			t.Fatal(err)
		}
		return path, signer
	}

	certAdminKey, certAdmin := mkcert("certadmin", "user:certadmin", "role:admin")
	certWriterKey, certWriter := mkcert("certwriter", "user:certwriter",
		"repo:repo1:write", "repo:writer-repo:write", "repo:writer-repo-renamed:write")
	certReaderKey, certReader := mkcert("certreader", "user:certreader", "repo:repo1:read")
	_, certNone := mkcert("certnone", "user:certnone")
	certGlobalWriterKey, certGlobalWriter := mkcert("certglobalwriter", "user:certglobalwriter", "access-level:write")
	_, certGlobalReader := mkcert("certglobalreader", "user:certglobalreader", "access-level:read")
	// Repository admin principals, without the server-admin role.
	_, certRepoAdmin := mkcert("certrepoadmin", "user:certrepoadmin", "repo:false:admin", "repo:read-write:admin")
	_, certOwnAdmin := mkcert("certownadmin", "user:certownadmin", "repo:own-repo:admin")
	// An admin principal for the repository named shared only.
	certSharedAdminKey, certSharedAdmin := mkcert("certsharedadmin", "user:certsharedadmin", "repo:shared:admin")

	// keyless logs in with keyboard-interactive and no key, which the server
	// accepts as anonymous when allow-keyless is on.
	keyless := ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
		return make([]string, len(questions)), nil
	})

	testscript.Run(t, testscript.Params{
		Dir:                 dir,
		UpdateScripts:       *update,
		ContinueOnError:     *keepGoing,
		RequireExplicitExec: true,
		Condition: func(name string) (bool, error) {
			if name == "github-import" {
				return os.Getenv("GELATO_TEST_GITHUB_IMPORT") == "1", nil
			}
			return false, fmt.Errorf("unknown condition %q", name)
		},
		Cmds: map[string]func(ts *testscript.TestScript, neg bool, args []string){
			"expect-event":           cmdExpectEvent,
			"soft":                   cmdSoft("admin", admin1.Signer()),
			"soft2":                  cmdSoft("mallory", admin2.Signer()),
			"usoft":                  cmdSoft("user1", user1.Signer()),
			"u2soft":                 cmdSoft("user2", user2.Signer()),
			"u3soft":                 cmdSoft("user3", user3.Signer()),
			"u4soft":                 cmdSoft("user4", user4.Signer()),
			"xsoft":                  cmdSoft("stranger", stranger.Signer()),
			"attacksoft":             cmdSoft("attacker", attackerSigner, attacker.Signer()),
			"git":                    cmdGit(admin1Key),
			"ugit":                   cmdGit(user1Key),
			"agit":                   cmdGit(attackerKey),
			"curl":                   cmdCurl,
			"mkfile":                 cmdMkfile,
			"envfile":                cmdEnvfile,
			"envmatch":               cmdEnvmatch,
			"readfile":               cmdReadfile,
			"dos2unix":               cmdDos2Unix,
			"new-webhook":            cmdNewWebhook,
			"stallserver":            cmdStallServer,
			"ensureserverrunning":    cmdEnsureServerRunning,
			"ensureservernotrunning": cmdEnsureServerNotRunning,
			"storerepo":              cmdStoreRepo,
			"storedrepo":             cmdStoredRepo,
			"stopserver":             cmdStopserver,
			"ui":                     cmdUI(admin1.Signer()),
			"uui":                    cmdUI(user1.Signer()),
			"csoft":                  cmdSoft("certadmin", certAdmin),
			"cgit":                   cmdGit(certAdminKey),
			"wsoft":                  cmdSoft("certwriter", certWriter),
			"wgit":                   cmdGit(certWriterKey),
			"rsoft":                  cmdSoft("certreader", certReader),
			"rgit":                   cmdGit(certReaderKey),
			"nsoft":                  cmdSoft("certnone", certNone),
			"gwsoft":                 cmdSoft("certglobalwriter", certGlobalWriter),
			"gwgit":                  cmdGit(certGlobalWriterKey),
			"grsoft":                 cmdSoft("certglobalreader", certGlobalReader),
			"rasoft":                 cmdSoft("certrepoadmin", certRepoAdmin),
			"oasoft":                 cmdSoft("certownadmin", certOwnAdmin),
			"sasoft":                 cmdSoft("certsharedadmin", certSharedAdmin),
			"sagit":                  cmdGit(certSharedAdminKey),
			"ksoft":                  cmdSSH("keyless", keyless),
			"login-refused-soft":     cmdLoginRefused("admin", admin1.Signer()),
		},
		Setup: func(e *testscript.Env) error {
			// Add binPath to PATH
			e.Setenv("PATH", fmt.Sprintf("%s%c%s", filepath.Dir(binPath), os.PathListSeparator, e.Getenv("PATH")))

			data := t.TempDir()
			// Disabled-service checks need concrete ports to probe. Enabled
			// services publish the ports they bind in the child process.
			sshPort := test.RandomPort()
			sshListen := fmt.Sprintf("localhost:%d", sshPort)
			gitPort := test.RandomPort()
			gitListen := fmt.Sprintf("localhost:%d", gitPort)
			httpPort := test.RandomPort()
			httpListen := fmt.Sprintf("localhost:%d", httpPort)
			statsPort := test.RandomPort()
			statsListen := fmt.Sprintf("localhost:%d", statsPort)
			serverName := "Test Soft Serve"

			e.Setenv("DATA_PATH", data)
			e.Setenv("SSH_PORT", fmt.Sprintf("%d", sshPort))
			e.Setenv("HTTP_PORT", fmt.Sprintf("%d", httpPort))
			e.Setenv("STATS_PORT", fmt.Sprintf("%d", statsPort))
			e.Setenv("GIT_PORT", fmt.Sprintf("%d", gitPort))
			e.Setenv("ADMIN1_AUTHORIZED_KEY", admin1.AuthorizedKey())
			e.Setenv("ADMIN2_AUTHORIZED_KEY", admin2.AuthorizedKey())
			e.Setenv("USER1_AUTHORIZED_KEY", user1.AuthorizedKey())
			e.Setenv("USER2_AUTHORIZED_KEY", user2.AuthorizedKey())
			e.Setenv("USER3_AUTHORIZED_KEY", user3.AuthorizedKey())
			e.Setenv("USER4_AUTHORIZED_KEY", user4.AuthorizedKey())
			e.Setenv("ATTACKER_AUTHORIZED_KEY", attacker.AuthorizedKey())
			e.Setenv("CERT_ADMIN_KEY", certAdminKey)
			e.Setenv("OPENBAO_PUBLIC_KEY_URL", openbao.URL)
			e.Setenv("SSH_KNOWN_HOSTS_FILE", filepath.Join(t.TempDir(), "known_hosts"))
			e.Setenv("SSH_KNOWN_CONFIG_FILE", filepath.Join(t.TempDir(), "config"))

			// This is used to set up test specific configuration and http endpoints
			e.Setenv("SOFT_SERVE_TESTRUN", "1")
			e.Setenv("SOFT_SERVE_TEST_READY_DIR", data)

			// This will disable the default lipgloss renderer colors
			e.Setenv("SOFT_SERVE_NO_COLOR", "1")

			// Soft Serve debug environment variables
			for _, env := range []string{
				"SOFT_SERVE_DEBUG",
				"SOFT_SERVE_VERBOSE",
			} {
				if v, ok := os.LookupEnv(env); ok {
					e.Setenv(env, v)
				}
			}

			// TODO: test different configs
			cfg := config.DefaultConfig()
			cfg.DataPath = data
			cfg.Name = serverName
			cfg.InitialAdminKeys = []string{admin1.AuthorizedKey()}
			cfg.SSH.ListenAddr = sshListen
			cfg.SSH.PublicURL = "ssh://" + sshListen
			cfg.Git.ListenAddr = gitListen
			cfg.HTTP.ListenAddr = httpListen
			cfg.HTTP.PublicURL = "http://" + httpListen
			cfg.Stats.ListenAddr = statsListen
			cfg.LFS.Enabled = true

			// Parse os SOFT_SERVE environment variables
			if err := cfg.ParseEnv(); err != nil {
				return err
			}

			// Override the database data source if we're using postgres
			// so we can create a temporary database for the tests.
			if cfg.DB.Driver == "postgres" {
				cleanup, err := setupPostgres(e.T(), cfg)
				if err != nil {
					return err
				}
				if cleanup != nil {
					e.Defer(cleanup)
				}
			}

			for _, env := range cfg.Environ() {
				parts := strings.SplitN(env, "=", 2)
				if len(parts) != 2 {
					e.T().Fatal("invalid environment variable", env)
				}
				e.Setenv(parts[0], parts[1])
			}

			if setup != nil {
				return setup(e)
			}
			return nil
		},
	})
}

func cmdSoft(user string, keys ...ssh.Signer) func(ts *testscript.TestScript, neg bool, args []string) {
	return cmdSSH(user, ssh.PublicKeys(keys...))
}

// cmdLoginRefused checks that the SSH server refuses a login with the given
// keys. Any other outcome, including a server that is not running, fails the
// script.
func cmdLoginRefused(user string, keys ...ssh.Signer) func(ts *testscript.TestScript, neg bool, args []string) {
	return func(ts *testscript.TestScript, neg bool, args []string) {
		if neg || len(args) != 0 {
			ts.Fatalf("usage: login-refused-<name> (no arguments, no negation)")
		}
		cli, err := ssh.Dial(
			"tcp",
			net.JoinHostPort("localhost", ts.Getenv("SSH_PORT")),
			&ssh.ClientConfig{
				User:            user,
				Auth:            []ssh.AuthMethod{ssh.PublicKeys(keys...)},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			},
		)
		if err == nil {
			_ = cli.Close()
			ts.Fatalf("SSH login succeeded, want it refused")
		}
		if !strings.Contains(err.Error(), "unable to authenticate") {
			ts.Fatalf("SSH login failed with %v, want an authentication refusal", err)
		}
		fmt.Fprintln(ts.Stdout(), err)
	}
}

// cmdSSH runs a command over SSH, logging in with the given methods. A last
// argument of the form <file sends that file from the script to the
// command's standard input.
func cmdSSH(user string, auth ...ssh.AuthMethod) func(ts *testscript.TestScript, neg bool, args []string) {
	return func(ts *testscript.TestScript, neg bool, args []string) {
		var stdin io.Reader
		if n := len(args); n > 0 && strings.HasPrefix(args[n-1], "<") {
			stdin = strings.NewReader(ts.ReadFile(strings.TrimPrefix(args[n-1], "<")))
			args = args[:n-1]
		}

		cli, err := ssh.Dial(
			"tcp",
			net.JoinHostPort("localhost", ts.Getenv("SSH_PORT")),
			&ssh.ClientConfig{
				User:            user,
				Auth:            auth,
				HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			},
		)
		ts.Check(err)
		defer cli.Close()

		sess, err := cli.NewSession()
		ts.Check(err)
		defer sess.Close()

		sess.Stdin = stdin
		sess.Stdout = ts.Stdout()
		sess.Stderr = ts.Stderr()

		check(ts, sess.Run(strings.Join(args, " ")), neg)
	}
}

func cmdUI(key ssh.Signer) func(ts *testscript.TestScript, neg bool, args []string) {
	return func(ts *testscript.TestScript, neg bool, args []string) {
		if len(args) < 1 {
			ts.Fatalf("usage: ui <quoted string input> [repository]")
			return
		}

		cli, err := ssh.Dial(
			"tcp",
			net.JoinHostPort("localhost", ts.Getenv("SSH_PORT")),
			&ssh.ClientConfig{
				User:            "git",
				Auth:            []ssh.AuthMethod{ssh.PublicKeys(key)},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			},
		)
		check(ts, err, neg)
		defer cli.Close()

		sess, err := cli.NewSession()
		check(ts, err, neg)
		defer sess.Close()

		// XXX: this is a hack to make the UI tests work
		// cmp command always complains about an extra newline
		// in the output
		defer ts.Stdout().Write([]byte("\n"))

		sess.Stdout = ts.Stdout()
		sess.Stderr = ts.Stderr()

		stdin, err := sess.StdinPipe()
		check(ts, err, neg)

		err = sess.RequestPty("dumb", 40, 80, ssh.TerminalModes{})
		check(ts, err, neg)
		// A repository name opens the UI on that repository.
		initialRepo := ""
		if len(args) > 1 {
			initialRepo = args[1]
		}
		check(ts, sess.Start(initialRepo), neg)

		in, err := strconv.Unquote(args[0])
		check(ts, err, neg)
		reader := strings.NewReader(in)
		go func() {
			defer stdin.Close()
			for {
				r, _, err := reader.ReadRune()
				if err == io.EOF {
					break
				}
				check(ts, err, neg)
				_, _ = io.WriteString(stdin, string(r))

				// Wait for the UI to process the input
				time.Sleep(100 * time.Millisecond)
			}
		}()

		check(ts, sess.Wait(), neg)
	}
}

func cmdDos2Unix(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("unsupported: ! dos2unix")
	}
	if len(args) < 1 {
		ts.Fatalf("usage: dos2unix paths...")
	}
	for _, arg := range args {
		filename := ts.MkAbs(arg)
		data, err := os.ReadFile(filename)
		if err != nil {
			ts.Fatalf("%s: %v", filename, err)
		}

		// Replace all '\r\n' with '\n'.
		data = bytes.ReplaceAll(data, []byte{'\r', '\n'}, []byte{'\n'})

		if err := os.WriteFile(filename, data, 0o644); err != nil {
			ts.Fatalf("%s: %v", filename, err)
		}
	}
}

var sshConfig = `
Host *
  UserKnownHostsFile %q
  StrictHostKeyChecking no
  IdentityAgent none
  IdentitiesOnly yes
  ServerAliveInterval 60
`

func cmdGit(key string) func(ts *testscript.TestScript, neg bool, args []string) {
	return func(ts *testscript.TestScript, neg bool, args []string) {
		ts.Check(os.WriteFile(
			ts.Getenv("SSH_KNOWN_CONFIG_FILE"),
			[]byte(fmt.Sprintf(sshConfig, ts.Getenv("SSH_KNOWN_HOSTS_FILE"))),
			0o600,
		))
		sshArgs := []string{
			"-F", filepath.ToSlash(ts.Getenv("SSH_KNOWN_CONFIG_FILE")),
			"-i", filepath.ToSlash(key),
		}
		ts.Setenv(
			"GIT_SSH_COMMAND",
			strings.Join(append([]string{"ssh"}, sshArgs...), " "),
		)
		// Disable git prompting for credentials.
		ts.Setenv("GIT_TERMINAL_PROMPT", "0")
		args = append([]string{
			"-c", "user.email=john@example.com",
			"-c", "user.name=John Doe",
		}, args...)
		check(ts, ts.Exec("git", args...), neg)
	}
}

func cmdMkfile(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 2 {
		ts.Fatalf("usage: mkfile path content")
	}
	check(ts, os.WriteFile(
		ts.MkAbs(args[0]),
		[]byte(strings.Join(args[1:], " ")),
		0o644,
	), neg)
}

func check(ts *testscript.TestScript, err error, neg bool) {
	if neg && err == nil {
		ts.Fatalf("expected error, got nil")
	}
	if !neg {
		ts.Check(err)
	}
}

func cmdReadfile(ts *testscript.TestScript, neg bool, args []string) {
	ts.Stdout().Write([]byte(ts.ReadFile(args[0])))
}

func cmdEnvfile(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 1 {
		ts.Fatalf("usage: envfile key=file...")
	}

	for _, arg := range args {
		parts := strings.SplitN(arg, "=", 2)
		if len(parts) != 2 {
			ts.Fatalf("usage: envfile key=file...")
		}
		key := parts[0]
		file := parts[1]
		ts.Setenv(key, strings.TrimSpace(ts.ReadFile(file)))
	}
}

// cmdEnvmatch sets an environment variable to the first submatch of a
// regular expression in the standard output of the last command, and fails
// when nothing matches.
func cmdEnvmatch(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: envmatch <env-name> <regexp with one group>")
	}
	re, err := regexp.Compile(args[1])
	ts.Check(err)
	m := re.FindStringSubmatch(ts.ReadFile("stdout"))
	if len(m) != 2 {
		ts.Fatalf("envmatch: %q has no single-group match in stdout", args[1])
	}
	ts.Setenv(args[0], m[1])
}

func cmdNewWebhook(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: new-webhook <env-name>")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /webhook", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	ts.Defer(server.Close)
	ts.Setenv("GELATO_TEST_WEBHOOK_PORT", strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port))
	ts.Setenv(args[0], server.URL+"/webhook")
}

// cmdStallServer starts a server on the loopback address that stands for a
// remote that accepts the connection and then stalls: it accepts TCP
// connections and never sends anything on them. It sets the environment
// variable to the server's host:port. The server stops, closing what is
// still open, when the script ends.
// Usage: stallserver ENV
func cmdStallServer(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: stallserver <env-name>")
	}

	l, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx
	ts.Check(err)
	conns := make(chan net.Conn, 100)
	ts.Defer(func() {
		_ = l.Close()
		close(conns)
		for conn := range conns {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conns <- conn
		}
	}()
	ts.Setenv(args[0], l.Addr().String())
}

// cmdStoreRepo gives a repository another stored name in the server's
// database, exactly as given, and moves its directory, as data written by an
// earlier version can hold: it can store a name that creating or renaming a
// repository does not store, such as one ending in .git, with its Git
// directory elsewhere than the name gives. The server may be running.
// Usage: storerepo NAME STORED DIR
// DIR is relative to the data path's repos directory.
func cmdStoreRepo(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 3 {
		ts.Fatalf("usage: storerepo NAME STORED DIR")
	}
	cfg := config.DefaultConfig()
	cfg.DataPath = ts.Getenv("SOFT_SERVE_DATA_PATH")
	if v := ts.Getenv("SOFT_SERVE_DB_DRIVER"); v != "" {
		cfg.DB.Driver = v
	}
	if v := ts.Getenv("SOFT_SERVE_DB_DATA_SOURCE"); v != "" {
		cfg.DB.DataSource = v
	}
	ts.Check(cfg.Validate())

	ctx := config.WithContext(context.Background(), cfg)
	ctx = log.WithContext(ctx, log.New(io.Discard))
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	ts.Check(err)
	defer dbx.Close() //nolint:errcheck
	res, err := dbx.ExecContext(ctx, dbx.Rebind("UPDATE repos SET name = ? WHERE name = ?;"), args[1], args[0])
	ts.Check(err)
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		ts.Fatalf("storing %s as %s: %d rows, %v; want 1", args[0], args[1], n, err)
	}
	repos := filepath.Join(cfg.DataPath, "repos")
	ts.Check(os.Rename(filepath.Join(repos, args[0]+".git"), filepath.Join(repos, args[2])))
}

// cmdStoredRepo checks that the server's database has a repository row with
// exactly the given name, which a repository command cannot always reach.
// The server may be running.
// Usage: [!] storedrepo NAME
func cmdStoredRepo(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 1 {
		ts.Fatalf("usage: [!] storedrepo NAME")
	}
	cfg := config.DefaultConfig()
	cfg.DataPath = ts.Getenv("SOFT_SERVE_DATA_PATH")
	if v := ts.Getenv("SOFT_SERVE_DB_DRIVER"); v != "" {
		cfg.DB.Driver = v
	}
	if v := ts.Getenv("SOFT_SERVE_DB_DATA_SOURCE"); v != "" {
		cfg.DB.DataSource = v
	}
	ts.Check(cfg.Validate())

	ctx := config.WithContext(context.Background(), cfg)
	ctx = log.WithContext(ctx, log.New(io.Discard))
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	ts.Check(err)
	defer dbx.Close() //nolint:errcheck
	var n int
	ts.Check(dbx.GetContext(ctx, &n, dbx.Rebind("SELECT COUNT(*) FROM repos WHERE name = ?;"), args[0]))
	if (n == 1) == neg {
		ts.Fatalf("repository rows stored as %s: %d", args[0], n)
	}
}

func cmdCurl(ts *testscript.TestScript, neg bool, args []string) {
	var verbose bool
	var headers []string
	var data string
	method := http.MethodGet

	cmd := &cobra.Command{
		Use:  "curl",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			url, err := url.Parse(args[0])
			if err != nil {
				return err
			}

			req, err := http.NewRequest(method, url.String(), nil) //nolint:noctx
			if err != nil {
				return err
			}

			if data != "" {
				req.Body = io.NopCloser(strings.NewReader(data))
			}

			if verbose {
				fmt.Fprintf(cmd.ErrOrStderr(), "< %s %s\n", req.Method, url.String())
			}

			for _, header := range headers {
				parts := strings.SplitN(header, ":", 2)
				if len(parts) != 2 {
					return fmt.Errorf("invalid header: %s", header)
				}
				req.Header.Add(strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]))
			}

			if userInfo := url.User; userInfo != nil {
				password, _ := userInfo.Password()
				req.SetBasicAuth(userInfo.Username(), password)
			}

			if verbose {
				for key, values := range req.Header {
					for _, value := range values {
						fmt.Fprintf(cmd.ErrOrStderr(), "< %s: %s\n", key, value)
					}
				}
			}

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}

			if verbose {
				fmt.Fprintf(ts.Stderr(), "> %s\n", resp.Status)
				for key, values := range resp.Header {
					for _, value := range values {
						fmt.Fprintf(cmd.ErrOrStderr(), "> %s: %s\n", key, value)
					}
				}
			}

			defer resp.Body.Close()
			buf, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}

			cmd.Print(string(buf))

			return nil
		},
	}

	cmd.SetArgs(args)
	cmd.SetOut(ts.Stdout())
	cmd.SetErr(ts.Stderr())

	cmd.Flags().BoolVarP(&verbose, "verbose", "v", verbose, "verbose")
	cmd.Flags().StringArrayVarP(&headers, "header", "H", nil, "HTTP header")
	cmd.Flags().StringVarP(&method, "request", "X", method, "HTTP method")
	cmd.Flags().StringVarP(&data, "data", "d", data, "HTTP data")

	check(ts, cmd.Execute(), neg)
}

func cmdEnsureServerRunning(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: ensureserverrunning SSH_PORT|HTTP_PORT|GIT_PORT|STATS_PORT")
	}

	cmds := ts.BackgroundCmds()
	if len(cmds) == 0 {
		ts.Fatalf("start soft serve before checking readiness")
	}
	pid := cmds[len(cmds)-1].Process.Pid
	path := filepath.Join(ts.Getenv("SOFT_SERVE_TEST_READY_DIR"), fmt.Sprintf("ready-%d.json", pid))

	// Wait for this process to publish the sockets that it owns.
	deadline := time.Now().Add(30 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var ports map[string]int
			ts.Check(json.Unmarshal(data, &ports))
			port := ports[args[0]]
			if port == 0 {
				ts.Fatalf("server did not bind %s", args[0])
			}
			for service, port := range ports {
				ts.Setenv(service, strconv.Itoa(port))
			}
			ts.Logf("Server is running on port: %d", port)
			return
		}
		if !os.IsNotExist(err) {
			ts.Check(err)
		}
		if time.Now().After(deadline) {
			ts.Fatalf("server process %d did not publish its ports within 30s", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func cmdEnsureServerNotRunning(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 1 {
		ts.Fatalf("Must supply a TCP port of one of the services to connect to. " +
			"These are set as env vars as they are randomized. " +
			"Example usage: \"cmdensureservernotrunning SSH_PORT\"\n" +
			"Valid values for the env var: SSH_PORT|HTTP_PORT|GIT_PORT|STATS_PORT")
	}

	port := ts.Getenv(args[0])

	// verify that the server is not up
	addr := net.JoinHostPort("localhost", port)
	conn, _ := net.DialTimeout( //nolint:noctx
		"tcp",
		addr,
		time.Second,
	)
	if conn != nil {
		ts.Fatalf("server is running on port %s while it should not be running", port)
		conn.Close()
	}
}

func cmdStopserver(ts *testscript.TestScript, neg bool, args []string) {
	// stop the server
	resp, err := http.DefaultClient.Head(fmt.Sprintf("http://localhost:%s/__stop", ts.Getenv("HTTP_PORT"))) //nolint:noctx
	check(ts, err, neg)
	resp.Body.Close()
	time.Sleep(time.Second * 2) // Allow some time for the server to stop
}

func setupPostgres(t testscript.T, cfg *config.Config) (func(), error) {
	// Indicates postgres
	// Create a disposable database
	rnd := rand.New(rand.NewSource(time.Now().UnixNano()))
	dbName := fmt.Sprintf("softserve_test_%d", rnd.Int63())
	dbDsn := cfg.DB.DataSource
	if dbDsn == "" {
		cfg.DB.DataSource = "postgres://postgres@localhost:5432/postgres?sslmode=disable"
	}

	dbUrl, err := url.Parse(cfg.DB.DataSource)
	if err != nil {
		return nil, err
	}

	scheme := dbUrl.Scheme
	if scheme == "" {
		scheme = "postgres"
	}

	host := dbUrl.Hostname()
	if host == "" {
		host = "localhost"
	}

	connInfo := fmt.Sprintf("host=%s sslmode=disable", host)
	username := dbUrl.User.Username()
	if username != "" {
		connInfo += fmt.Sprintf(" user=%s", username)
		password, ok := dbUrl.User.Password()
		if ok {
			username = fmt.Sprintf("%s:%s", username, password)
			connInfo += fmt.Sprintf(" password=%s", password)
		}
		username = fmt.Sprintf("%s@", username)
	} else {
		connInfo += " user=postgres"
		username = "postgres@"
	}

	port := dbUrl.Port()
	if port != "" {
		connInfo += fmt.Sprintf(" port=%s", port)
		port = fmt.Sprintf(":%s", port)
	}

	cfg.DB.DataSource = fmt.Sprintf("%s://%s%s%s/%s?sslmode=disable",
		scheme,
		username,
		host,
		port,
		dbName,
	)

	// Create the database
	dbx, err := db.Open(context.TODO(), cfg.DB.Driver, connInfo)
	if err != nil {
		return nil, err
	}

	if _, err := dbx.ExecContext(context.TODO(), "CREATE DATABASE "+dbName); err != nil {
		return nil, err
	}

	return func() {
		dbx, err := db.Open(context.TODO(), cfg.DB.Driver, connInfo)
		if err != nil {
			t.Fatal("failed to open database", dbName, err)
		}

		if _, err := dbx.ExecContext(context.TODO(), "DROP DATABASE "+dbName); err != nil {
			t.Fatal("failed to drop database", dbName, err)
		}
	}, nil
}

type maliciousSigner struct {
	publicKey ssh.PublicKey
}

var _ ssh.Signer = (*maliciousSigner)(nil)

// PublicKey implements ssh.Signer.
func (m *maliciousSigner) PublicKey() ssh.PublicKey {
	return m.publicKey
}

// Sign implements ssh.Signer.
func (m *maliciousSigner) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	// The attacker doesn't know how to sign the data without a private key.
	return &ssh.Signature{}, nil
}
