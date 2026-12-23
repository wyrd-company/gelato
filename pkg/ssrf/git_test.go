package ssrf

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// anySSH is the policy of a server admin with no allowed hosts configured.
// It keeps the address table independent of the ssh policy.
var anySSH = GitRemotePolicy{AllowAnySSHHost: true}

func TestValidateGitRemote(t *testing.T) {
	tests := []struct {
		name      string
		remote    string
		transport GitRemoteTransport
		wantErr   error
	}{
		// Accepted network remotes. IP literals only, so the table does not
		// depend on DNS; hostnames are covered separately.
		{"public http", "http://1.1.1.1/x.git", GitTransportHTTP, nil},
		{"public https", "https://1.1.1.1/x.git", GitTransportHTTP, nil},
		{"public https with port", "https://1.1.1.1:8443/x.git", GitTransportHTTP, nil},
		{"public ipv6", "https://[2606:4700::1111]/x.git", GitTransportHTTP, nil},

		// ssh remotes, under a policy that allows any host.
		{"ssh url", "ssh://git@10.0.0.1/x.git", GitTransportSSH, nil},
		{"bare ssh", "git@github.com:charmbracelet/soft-serve.git", GitTransportSSH, nil},
		{"git+ssh", "git+ssh://git@example.com/x.git", GitTransportSSH, nil},
		{"ssh+git", "ssh+git://git@example.com/x.git", GitTransportSSH, nil},

		// Loopback and private ranges over http.
		{"loopback", "http://127.0.0.1/x.git", 0, ErrPrivateIP},
		{"localhost", "http://localhost:8080/x.git", 0, ErrPrivateIP},
		{"private 10.x", "http://10.0.0.1/x.git", 0, ErrPrivateIP},
		{"private 192.168.x", "http://192.168.1.1/x.git", 0, ErrPrivateIP},
		{"cloud metadata", "http://169.254.169.254/latest/meta-data/", 0, ErrPrivateIP},
		{"ipv6 loopback", "http://[::1]/x.git", 0, ErrPrivateIP},
		{"ipv4-mapped loopback", "http://[::ffff:127.0.0.1]/x.git", 0, ErrPrivateIP},

		// git:// remotes get the same address check as http.
		{"git scheme private", "git://10.0.0.1/x.git", 0, ErrPrivateIP},
		{"git scheme metadata", "git://169.254.169.254/x.git", 0, ErrPrivateIP},
		{"git scheme public", "git://1.1.1.1/x.git", GitTransportGit, nil},

		// Go and libcurl read non-canonical IPv4 literals as different
		// addresses, so these are refused.
		{"octal loopback", "http://0177.0.0.1/x.git", 0, ErrAmbiguousHost},
		{"hex loopback", "http://0x7f.1/x.git", 0, ErrAmbiguousHost},
		{"short-form loopback", "http://127.1/x.git", 0, ErrAmbiguousHost},
		{"decimal loopback", "http://2130706433/x.git", 0, ErrAmbiguousHost},
		{"octal private", "http://010.0.0.1/x.git", 0, ErrAmbiguousHost},

		// Non-network schemes are not remotes at all.
		{"file scheme", "file:///etc/passwd", 0, ErrUnsupportedRemoteScheme},
		{"ext scheme", "ext::sh -c whoami", 0, ErrUnsupportedRemoteScheme},
		{"local path", "/data/repos/secret.git", 0, ErrUnsupportedRemoteScheme},

		{"empty", "", 0, ErrInvalidURL},
		{"no host", "https:///x.git", 0, ErrInvalidURL},
		{"ssh no host", "ssh:///x.git", 0, ErrInvalidURL},

		// URLs that Go cannot parse are refused, whatever libcurl would
		// make of them.
		{"unparseable http userinfo", "http://a{b@127.0.0.1:8080/", 0, ErrInvalidURL},
		{"unparseable git userinfo", "git://a{b@127.0.0.1:9418/x", 0, ErrInvalidURL},
		{"unparseable http port", "http://a@127.0.0.1:80x/", 0, ErrInvalidURL},
		{"unparseable http space", "http://a b@127.0.0.1/", 0, ErrInvalidURL},

		// scp-style remotes that are really SSH.
		{"bare ssh no user", "github.com:charmbracelet/soft-serve.git", GitTransportSSH, nil},
		{"bare ssh ipv6", "git@[::1]:x.git", GitTransportSSH, nil},
		{"bare ssh bracketed host port", "[git@example.com:2222]:x.git", GitTransportSSH, nil},
		{"bare ssh brace in user", "a{b@127.0.0.1:x", 0, ErrInvalidURL},
		{"bare ssh scheme-looking host", "http:foo", GitTransportSSH, nil},

		// Things that look a bit like scp syntax but are not SSH remotes.
		{"bare ssh option host", "-oProxyCommand=id:x", 0, ErrInvalidURL},
		{"bare ssh option user", "-oProxyCommand=id@host:x", 0, ErrInvalidURL},
		{"bare ssh option host after user", "user@-host:x", 0, ErrInvalidURL},
		{"ssh url option user", "ssh://-user@example.com/x", 0, ErrInvalidURL},
		{"bare ssh slash before colon", "dir/host:x", 0, ErrUnsupportedRemoteScheme},
		{"bare ssh slash inside brackets", "[a/b@c]:x", 0, ErrUnsupportedRemoteScheme},
		{"bare ssh no colon", "host", 0, ErrUnsupportedRemoteScheme},
		{"bare ssh user no colon", "user@host", 0, ErrUnsupportedRemoteScheme},
		{"bare ssh unterminated bracket", "[host:22]path", 0, ErrInvalidURL},
		{"bare ssh empty host", ":path", 0, ErrInvalidURL},
		{"remote helper syntax", "host::path", 0, ErrUnsupportedRemoteScheme},
		// Authorities that git and Go read differently are refused: git
		// decodes percent-encoding before it reads the host and does not
		// end the host at "?" or "#".
		{"ssh percent-encoded slash in user", "ssh://other.test%2F@allowed.example/repo", 0, ErrAmbiguousHost},
		{"ssh percent-encoded port in user", "ssh://other.test:2222%2F@allowed.example/repo", 0, ErrAmbiguousHost},
		{"ssh percent-encoded at sign in user", "ssh://git%40other.test@allowed.example/repo", 0, ErrAmbiguousHost},
		{"git percent-encoded slash in user", "git://127.0.0.1:6379%2F@1.1.1.1/repo", 0, ErrAmbiguousHost},
		{"git double-encoded slash in user", "git://127.0.0.1%252F@1.1.1.1/repo", 0, ErrAmbiguousHost},
		{"ssh query marker in authority", "ssh://allowed.example?@other.test/repo.git", 0, ErrAmbiguousHost},
		{"ssh fragment marker in authority", "ssh://allowed.example#@other.test/repo.git", 0, ErrAmbiguousHost},
		{"git query marker in authority", "git://1.1.1.1?@127.0.0.1/repo.git", 0, ErrAmbiguousHost},
		{"git user in authority", "git://user@1.1.1.1/repo.git", 0, ErrAmbiguousHost},
		// git removes brackets after any "@[" in the remote, not only
		// around the host.
		{"ssh bracket after at sign in path", "ssh://allowed.example/x@[other.test]/y", 0, ErrAmbiguousHost},
		{"git bracket after at sign in path", "git://1.1.1.1/x@[127.0.0.1]:6379/y", 0, ErrAmbiguousHost},
		{"scp bracket after at sign in path", "git@allowed.example:x@[other.test]:repo", 0, ErrAmbiguousHost},
		{"scp bracket after at sign, no user", "allowed.example:@[other.test]:repo", 0, ErrAmbiguousHost},
		{"scp second bracketed part", "git@[allowed.example]:x@[other.test]:y", 0, ErrAmbiguousHost},
		{"scp user with at sign", "a@b@allowed.example:repo", 0, ErrInvalidURL},
		{"scp bracketed user and host", "[git@allowed.example]:repo", GitTransportSSH, nil},
		{"ssh port with leading zero", "ssh://allowed.example:022/repo", GitTransportSSH, nil},
		// An ssh host must be a plain DNS name or IP literal, so that ssh
		// connects to the name the policy matched.
		{"ssh url non-canonical ip", "ssh://git@0177.0.0.1/x.git", 0, ErrAmbiguousHost},
		{"ssh url unicode host", "ssh://git@gît.example/x.git", 0, ErrAmbiguousHost},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateGitRemote(context.Background(), tt.remote, anySSH)

			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("ValidateGitRemote(context.Background(), %q) error = %v, want %v", tt.remote, err, tt.wantErr)
				}
				return
			}

			if err != nil {
				t.Fatalf("ValidateGitRemote(context.Background(), %q) unexpected error: %v", tt.remote, err)
			}
			if got.Transport != tt.transport {
				t.Errorf("ValidateGitRemote(context.Background(), %q) transport = %v, want %v", tt.remote, got.Transport, tt.transport)
			}
		})
	}
}

// TestValidateGitRemoteResolvesHostnames checks that a DNS answer and the
// remote's explicit port are passed to git as a pin.
func TestValidateGitRemoteResolvesHostnames(t *testing.T) {
	t.Cleanup(SetLookupHostForTesting(func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host != "source.test" {
			t.Fatalf("looked up %q, want source.test", host)
		}
		return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
	}))

	v, err := ValidateGitRemote(context.Background(), "https://source.test:8443/source.git", anySSH)
	if err != nil {
		t.Fatalf("public hostname rejected: %v", err)
	}
	if v.Transport != GitTransportHTTP {
		t.Errorf("transport = %v, want %v", v.Transport, GitTransportHTTP)
	}
	if !hasGitConfig(GitEnv(v), "http.curloptResolve", "source.test:8443:1.1.1.1") {
		t.Errorf("git configuration = %+v, want the resolved address and port pinned", v.Config)
	}
}

// TestValidateGitRemoteChecksEveryResolvedAddress checks that a remote that
// names a host is accepted only when every address the name resolves to is
// public, since git may connect to any of them, and that the remote is
// pinned to a resolved address.
func TestValidateGitRemoteChecksEveryResolvedAddress(t *testing.T) {
	answers := map[string][]string{
		"public.test":     {"1.1.1.1", "2606:4700:4700::1111"},
		"private.test":    {"10.1.2.3"},
		"link-local.test": {"169.254.169.254"},
		"loopback6.test":  {"::1"},
		"mapped.test":     {"::ffff:127.0.0.1"},
		"mixed.test":      {"1.1.1.1", "169.254.169.254"},
		"mixed-last.test": {"1.1.1.1", "2606:4700:4700::1111", "fd00::1"},
	}
	orig := lookupRemoteHost
	lookupRemoteHost = func(_ context.Context, host string) ([]net.IPAddr, error) {
		var out []net.IPAddr
		for _, a := range answers[host] {
			out = append(out, net.IPAddr{IP: net.ParseIP(a)})
		}
		return out, nil
	}
	t.Cleanup(func() { lookupRemoteHost = orig })

	for host := range answers {
		for _, remote := range []string{"https://" + host + "/x.git", "git://" + host + "/x.git"} {
			v, err := ValidateGitRemote(context.Background(), remote, GitRemotePolicy{})
			if host == "public.test" {
				if err != nil || len(v.Config) == 0 {
					t.Errorf("ValidateGitRemote(context.Background(), %q) = %+v, %v; want it accepted and pinned", remote, v, err)
				}
				continue
			}
			if !errors.Is(err, ErrPrivateIP) {
				t.Errorf("ValidateGitRemote(context.Background(), %q) error = %v, want %v", remote, err, ErrPrivateIP)
			}
		}
	}
}

// TestGitEnvDisablesRedirects checks that git is told not to follow HTTP
// redirects, so a checked remote cannot send git to another address.
func TestGitEnvDisablesRedirects(t *testing.T) {
	for _, name := range []string{"no remotes", "one remote"} {
		t.Run(name, func(t *testing.T) {
			var env []string
			if name == "no remotes" {
				env = GitEnv()
			} else {
				env = GitEnv(ValidatedGitRemote{Transport: GitTransportHTTP})
			}
			if !hasGitConfig(env, "http.followRedirects", "false") {
				t.Errorf("GitEnv did not disable redirects: %v", env)
			}
		})
	}
}

// TestCurlResolvePin checks that a hostname is pinned to the checked
// address, since git looks the name up again itself.
func TestCurlResolvePin(t *testing.T) {
	tests := []struct {
		name string
		url  string
		addr string
		want string
	}{
		{"https default port", "https://example.com/x.git", "1.1.1.1", "example.com:443:1.1.1.1"},
		{"http default port", "http://example.com/x.git", "1.1.1.1", "example.com:80:1.1.1.1"},
		{"explicit port", "https://example.com:8443/x.git", "1.1.1.1", "example.com:8443:1.1.1.1"},
		{"ipv6 address", "https://example.com/x.git", "2606:4700::1111", "example.com:443:2606:4700::1111"},
		// An IP literal is already the checked address.
		{"ip literal needs no pin", "https://1.1.1.1/x.git", "1.1.1.1", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := url.Parse(tt.url)
			if err != nil {
				t.Fatalf("bad test url: %v", err)
			}

			got := curlResolvePin(u, netip.MustParseAddr(tt.addr))

			if tt.want == "" {
				if len(got) != 0 {
					t.Fatalf("curlResolvePin(%q) = %v, want none", tt.url, got)
				}
				return
			}

			if len(got) != 1 {
				t.Fatalf("curlResolvePin(%q) = %v, want 1 entry", tt.url, got)
			}
			if got[0].Key != "http.curloptResolve" {
				t.Errorf("key = %q, want http.curloptResolve", got[0].Key)
			}
			if got[0].Value != tt.want {
				t.Errorf("value = %q, want %q", got[0].Value, tt.want)
			}
		})
	}
}

// TestGitEnvCountMatchesEntries checks the encoding itself. git reads exactly
// GIT_CONFIG_COUNT entries, so a miscount would drop settings without an
// error.
func TestGitEnvCountMatchesEntries(t *testing.T) {
	pinned := ValidatedGitRemote{
		Transport: GitTransportHTTP,
		Config: []GitConfigEntry{{
			Key:   "http.curloptResolve",
			Value: "example.com:443:1.1.1.1",
		}},
	}

	for _, tc := range []struct {
		name    string
		remotes []ValidatedGitRemote
	}{
		{"none", nil},
		{"unpinned", []ValidatedGitRemote{{Transport: GitTransportSSH}}},
		{"one pinned", []ValidatedGitRemote{pinned}},
		{"multiple pinned", []ValidatedGitRemote{pinned, pinned}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := GitEnv(tc.remotes...)

			var count string
			keys := 0
			for _, e := range env {
				switch {
				case strings.HasPrefix(e, "GIT_CONFIG_COUNT="):
					count = strings.TrimPrefix(e, "GIT_CONFIG_COUNT=")
				case strings.HasPrefix(e, "GIT_CONFIG_KEY_"):
					keys++
				}
			}

			if want := strconv.Itoa(keys); count != want {
				t.Errorf("GIT_CONFIG_COUNT = %q, want %q (env: %v)", count, want, env)
			}
			// Every key must have a matching value at the same index.
			for i := range keys {
				if !slices.ContainsFunc(env, func(e string) bool {
					return strings.HasPrefix(e, "GIT_CONFIG_VALUE_"+strconv.Itoa(i)+"=")
				}) {
					t.Errorf("GIT_CONFIG_KEY_%d has no matching value: %v", i, env)
				}
			}
		})
	}
}

func TestIsDNSName(t *testing.T) {
	tests := []struct {
		host string
		want bool
	}{
		{"example.com", true},
		{"sub.example.com", true},
		{"example.com.", true},
		{"my-host", true},

		// An all-numeric final label means an IP address was meant. netip
		// already rejected these as non-canonical, so they are not looked up.
		{"0177.0.0.1", false},
		{"127.1", false},
		{"2130706433", false},
		{"0x7f.1", false},

		{"", false},
		{"-leading.com", false},
		{"trailing-.com", false},
		{"has space.com", false},
		{"double..dot", false},
	}

	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			if got := isDNSName(tt.host); got != tt.want {
				t.Errorf("isDNSName(%q) = %v, want %v", tt.host, got, tt.want)
			}
		})
	}
}

func hasGitConfig(env []string, key, value string) bool {
	for _, e := range env {
		name, v, ok := strings.Cut(e, "=")
		if !ok || !strings.HasPrefix(name, "GIT_CONFIG_KEY_") || v != key {
			continue
		}
		idx := strings.TrimPrefix(name, "GIT_CONFIG_KEY_")
		if slices.Contains(env, "GIT_CONFIG_VALUE_"+idx+"="+value) {
			return true
		}
	}
	return false
}

// TestValidateGitRemoteErrorsOmitResolverDetail checks that the messages
// returned to an importing user carry a fixed reason, not the resolver's own
// message, which names the server's DNS resolver.
func TestValidateGitRemoteErrorsOmitResolverDetail(t *testing.T) {
	if testing.Short() {
		t.Skip("requires DNS")
	}

	for _, remote := range []string{
		"https://does-not-exist.invalid/x.git",
		"git://does-not-exist.invalid/x.git",
	} {
		_, err := ValidateGitRemote(context.Background(), remote, anySSH)
		if !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("ValidateGitRemote(context.Background(), %q) error = %v, want ErrInvalidURL", remote, err)
		}
		if got, want := err.Error(), "invalid URL: cannot resolve hostname"; got != want {
			t.Errorf("ValidateGitRemote(context.Background(), %q) error = %q, want %q", remote, got, want)
		}
	}

	// A URL Go cannot parse gives the typed error and a fixed reason, not
	// the parser's own message.
	_, err := ValidateGitRemote(context.Background(), "http://a{b@127.0.0.1:8080/", anySSH)
	if !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("unparseable remote error = %v, want ErrInvalidURL", err)
	}
	if got, want := err.Error(), "invalid URL: cannot parse remote"; got != want {
		t.Errorf("unparseable remote error = %q, want %q", got, want)
	}
}
