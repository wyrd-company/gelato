package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/test"
	"golang.org/x/crypto/ssh"
)

// TestValidateImportRemote checks which import remotes are refused, the
// error each refusal maps to, and that an accepted remote's environment turns
// off HTTP redirects.
func TestValidateImportRemote(t *testing.T) {
	allowed, err := ssrf.ParseAllowedHosts([]string{"git.internal.example", "10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	nobody := ssrf.GitRemotePolicy{}
	admin := ssrf.GitRemotePolicy{AllowAnySSHHost: true}
	listed := ssrf.GitRemotePolicy{AllowedSSHHosts: allowed}

	tests := []struct {
		name    string
		remote  string
		policy  ssrf.GitRemotePolicy
		wantErr error
	}{
		{"public https", "https://1.1.1.1/x.git", nobody, nil},
		{"public git", "git://1.1.1.1/x.git", nobody, nil},
		// With no allowed hosts configured, ssh is for server admins; others
		// are told they are not authorized rather than that the remote is
		// unusable.
		{"ssh admin", "ssh://git@10.0.0.1/x.git", admin, nil},
		{"ssh user", "ssh://git@10.0.0.1/x.git", nobody, proto.ErrUnauthorized},
		{"ssh allowed by name", "ssh://git@git.internal.example/x.git", listed, nil},
		{"ssh allowed by network", "git@10.1.1.1:x.git", listed, nil},
		{"ssh not allowed", "ssh://git@other.example/x.git", listed, proto.ErrInvalidRemote},
		{"scp no user", "github.com:wyrd-company/gelato.git", admin, nil},
		{"scp ipv6", "git@[::1]:x.git", admin, nil},

		{"loopback", "http://127.0.0.1/x.git", nobody, proto.ErrInvalidRemote},
		{"localhost", "http://localhost:8080/x.git", nobody, proto.ErrInvalidRemote},
		{"private network", "http://10.0.0.1/x.git", nobody, proto.ErrInvalidRemote},
		{"cloud metadata", "http://169.254.169.254/latest/meta-data/", nobody, proto.ErrInvalidRemote},
		{"NAT64 cloud metadata", "http://[64:ff9b::a9fe:a9fe]/latest/meta-data/", admin, proto.ErrInvalidRemote},
		{"git scheme private", "git://10.0.0.1/x.git", nobody, proto.ErrInvalidRemote},
		{"octal loopback", "http://0177.0.0.1/x.git", nobody, proto.ErrInvalidRemote},
		{"local path", "/data/repos/secret.git", nobody, proto.ErrInvalidRemote},
		{"file scheme", "file:///etc/passwd", nobody, proto.ErrInvalidRemote},
		{"ext helper", "ext::sh -c true", admin, proto.ErrInvalidRemote},
		{"empty", "", nobody, proto.ErrInvalidRemote},
		{"unparseable http to loopback", "http://a{b@127.0.0.1:8080/", admin, proto.ErrInvalidRemote},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := validateImportRemote(context.Background(), tt.remote, tt.policy)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("validateImportRemote(%q) error = %v, want %v", tt.remote, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("validateImportRemote(%q) unexpected error: %v", tt.remote, err)
			}
			env := ssrf.GitEnv(v)
			if !slices.Contains(env, "GIT_CONFIG_KEY_0=http.followRedirects") || !slices.Contains(env, "GIT_CONFIG_VALUE_0=false") {
				t.Errorf("environment for %q does not turn off redirects: %v", tt.remote, env)
			}
		})
	}
}

func TestRedactRemote(t *testing.T) {
	tests := map[string]string{
		"https://user:secret@example.com/x.git": "https://user:xxxxx@example.com/x.git",
		"https://user@example.com/x.git":        "https://user@example.com/x.git",
		"https://example.com/x.git":             "https://example.com/x.git",
		"git@github.com:x/y.git":                "git@github.com:x/y.git",
		"ssh://git@10.0.0.1/x.git":              "ssh://git@10.0.0.1/x.git",
	}
	for in, want := range tests {
		if got := redactRemote(in); got != want {
			t.Errorf("redactRemote(%q) = %q, want %q", in, got, want)
		}
	}
}

// ownedBy is a repository reporting another owner's user ID.
type ownedBy struct {
	proto.Repository
	id int64
}

func (r ownedBy) UserID() int64 { return r.id }

// TestRepositoryRemotePolicy checks whose policy applies to a repository's
// stored remotes: the owner's, no user's when the owner cannot be found, and
// a server admin's for a repository with no owning user.
func TestRepositoryRemotePolicy(t *testing.T) {
	be, _ := newImportBackend(t)
	ctx := context.Background()

	admin, err := be.CreateUser(ctx, "owner-admin", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	user, err := be.CreateUser(ctx, "owner-user", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cert := certauth.NewIdentity(&ssh.Certificate{CertType: ssh.UserCert, KeyId: "writer", ValidPrincipals: []string{"user:writer", "access-level:read-write"}})

	repo := func(name string, owner proto.User) proto.Repository {
		r, err := be.CreateRepository(ctx, name, owner, proto.RepositoryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	adminRepo := repo("policy-admin", admin)
	userRepo := repo("policy-user", user)
	certRepo := repo("policy-cert", cert)
	if certRepo.UserID() != 0 {
		t.Fatalf("repository created with a certificate has owner %d, want none", certRepo.UserID())
	}

	for _, tt := range []struct {
		name   string
		repo   proto.Repository
		anySSH bool
	}{
		{"admin owner", adminRepo, true},
		{"user owner", userRepo, false},
		{"owner not found", ownedBy{userRepo, 1 << 40}, false},
		{"no owning user", certRepo, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := be.RepositoryRemotePolicy(ctx, tt.repo).AllowAnySSHHost; got != tt.anySSH {
				t.Errorf("AllowAnySSHHost = %t, want %t", got, tt.anySSH)
			}
		})
	}
}

// TestValidateRepositoryRemotes checks that every URL git would use for a
// repository's remotes is checked: each fetch URL, push URLs for a push, and
// URLs after url.<base>.insteadOf rewriting.
func TestValidateRepositoryRemotes(t *testing.T) {
	ctx := context.Background()
	admin := ssrf.GitRemotePolicy{AllowAnySSHHost: true}

	newRepo := func(t *testing.T, config ...[2]string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "repo.git")
		test.RunGit(t, filepath.Dir(path), "init", "--bare", path)
		for _, kv := range config {
			test.RunGit(t, path, "config", "--add", kv[0], kv[1])
		}
		return path
	}

	for _, tt := range []struct {
		name    string
		config  [][2]string
		push    bool
		names   []string
		wantErr error
		want    int
	}{
		{"public origin", [][2]string{{"remote.origin.url", "https://1.1.1.1/x.git"}}, false, nil, nil, 1},
		{"internal origin", [][2]string{{"remote.origin.url", "http://127.0.0.1/x.git"}}, false, nil, ssrf.ErrPrivateIP, 0},
		{"internal second remote", [][2]string{
			{"remote.origin.url", "https://1.1.1.1/x.git"},
			{"remote.backup.url", "http://192.168.1.1/x.git"},
		}, false, nil, ssrf.ErrPrivateIP, 0},
		{"internal second URL", [][2]string{
			{"remote.origin.url", "https://1.1.1.1/x.git"},
			{"remote.origin.url", "http://10.0.0.1/x.git"},
		}, true, []string{"origin"}, ssrf.ErrPrivateIP, 0},
		{"internal push URL", [][2]string{
			{"remote.origin.url", "https://1.1.1.1/x.git"},
			{"remote.origin.pushurl", "http://10.0.0.1/x.git"},
		}, true, []string{"origin"}, ssrf.ErrPrivateIP, 0},
		{"push URL not used for fetch", [][2]string{
			{"remote.origin.url", "https://1.1.1.1/x.git"},
			{"remote.origin.pushurl", "http://10.0.0.1/x.git"},
		}, false, nil, nil, 1},
		{"rewritten by insteadOf", [][2]string{
			{"remote.origin.url", "https://example.com/x.git"},
			{"url.http://127.0.0.1/.insteadOf", "https://example.com/"},
		}, false, nil, errRewrittenURL, 0},
		{"rewritten by pushInsteadOf", [][2]string{
			{"remote.origin.url", "https://1.1.1.1/x.git"},
			{"url.ssh://git@10.0.0.1/.pushInsteadOf", "https://1.1.1.1/"},
		}, true, []string{"origin"}, errRewrittenURL, 0},
		{"push URL rewritten", [][2]string{
			{"remote.origin.url", "https://1.1.1.1/x.git"},
			{"remote.origin.pushurl", "https://1.0.0.1/x.git"},
			{"url.ssh://git@10.0.0.1/.insteadOf", "https://1.0.0.1/"},
		}, false, nil, errRewrittenURL, 0},
		{"unparseable URL", [][2]string{{"remote.origin.url", "http://[::1/x.git"}}, false, nil, ssrf.ErrInvalidURL, 0},
		{"no remote", nil, false, nil, nil, -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := newRepo(t, tt.config...)
			got, err := ValidateRepositoryRemotes(ctx, path, admin, tt.push, tt.names...)
			switch {
			case tt.want < 0:
				if err == nil {
					t.Fatal("ValidateRepositoryRemotes() accepted a repository with no remote")
				}
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("ValidateRepositoryRemotes() error = %v, want %v", err, tt.wantErr)
				}
			default:
				if err != nil {
					t.Fatalf("ValidateRepositoryRemotes() unexpected error: %v", err)
				}
				if len(got) != tt.want {
					t.Errorf("ValidateRepositoryRemotes() returned %d remotes, want %d", len(got), tt.want)
				}
			}
		})
	}
}

// TestURLRewriteRulesEmptyAndMissingPrefix checks, from git configuration
// alone, that an insteadOf or pushInsteadOf rule with an empty value counts
// as a prefix of every URL, as git applies it, and that one written with no
// value, which git refuses as bad configuration, is not a prefix.
func TestURLRewriteRulesEmptyAndMissingPrefix(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, config string
		refused      bool
	}{
		{"empty insteadOf", "[url \"ssh://git@10.0.0.1/\"]\n\tinsteadOf = \"\"\n", true},
		{"empty pushInsteadOf", "[url \"ssh://git@10.0.0.1/\"]\n\tpushInsteadOf =\n", true},
		{"insteadOf with no value", "[url \"ssh://git@10.0.0.1/\"]\n\tinsteadOf\n", false},
		{"no rule", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo.git")
			test.RunGit(t, filepath.Dir(repo), "init", "--bare", repo)
			cfgFile := filepath.Join(repo, "config")
			existing, err := os.ReadFile(cfgFile)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgFile, append(existing, tc.config...), 0o600); err != nil {
				t.Fatal(err)
			}

			rules, err := urlRewriteRules(ctx, repo)
			if err != nil {
				t.Fatalf("urlRewriteRules() = %v", err)
			}
			err = refuseRewrittenURLs(rules, "https://1.1.1.1/x.git")
			if tc.refused && !errors.Is(err, errRewrittenURL) {
				t.Errorf("rules %q: error = %v, want %v", rules, err, errRewrittenURL)
			}
			if !tc.refused && err != nil {
				t.Errorf("rules %q: error = %v, want nil", rules, err)
			}
		})
	}
}

// TestRemoteErrorsOmitUserInformation checks that the errors for a
// rewritten remote, and for a remote whose host part reads two ways, carry
// no part of the URL's user information.
func TestRemoteErrorsOmitUserInformation(t *testing.T) {
	err := refuseRewrittenURLs([]string{"https://"}, "https://user:secret-word@1.1.1.1/x.git")
	if err == nil || strings.Contains(err.Error(), "secret-word") || strings.Contains(err.Error(), "1.1.1.1") {
		t.Errorf("rewrite refusal = %v, want a fixed message", err)
	}
	for _, remote := range []string{
		"ssh://alice:secret-word@allowed.example?@other.test/x.git",
		"ssh://alice:secret-word@allowed.example/x.git",
		"[alice:secret-word@allowed.example]x:repo",
		"[alice!secret-word@allowed.example]:repo",
	} {
		_, err := validateImportRemote(context.Background(), remote, ssrf.GitRemotePolicy{AllowAnySSHHost: true})
		if err == nil || strings.Contains(err.Error(), "secret-word") || strings.Contains(err.Error(), "alice") {
			t.Errorf("validateImportRemote(%q) = %v, want an error without the user information", remote, err)
		}
	}
}
