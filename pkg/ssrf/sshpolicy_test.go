package ssrf

import (
	"context"
	"errors"
	"testing"
)

// mustAllowedHosts parses entries or fails the test.
func mustAllowedHosts(t *testing.T, entries ...string) AllowedHosts {
	t.Helper()
	a, err := ParseAllowedHosts(entries)
	if err != nil {
		t.Fatalf("ParseAllowedHosts(%q): %v", entries, err)
	}
	return a
}

func TestAllowedHostsMatch(t *testing.T) {
	tests := []struct {
		name    string
		allow   []string
		host    string
		port    string
		wantErr error
	}{
		// Hostnames match by name as written, case-insensitively. A trailing
		// dot is part of the name: it makes the name fully qualified.
		{"hostname match", []string{"git.internal.example"}, "git.internal.example", "", nil},
		{"hostname case", []string{"Git.Internal.Example"}, "git.internal.example", "", nil},
		{"trailing dot on the remote only", []string{"git.internal.example"}, "git.internal.example.", "", ErrSSHHostNotAllowed},
		{"trailing dot on the entry only", []string{"git.internal.example."}, "git.internal.example", "", ErrSSHHostNotAllowed},
		{"trailing dot on both", []string{"git.internal.example."}, "Git.Internal.Example.", "", nil},
		{"hostname mismatch", []string{"git.internal.example"}, "other.example", "", ErrSSHHostNotAllowed},
		{"hostname subdomain is not a match", []string{"internal.example"}, "git.internal.example", "", ErrSSHHostNotAllowed},

		// IP literals and CIDRs match remotes written as addresses.
		{"ip literal entry", []string{"10.1.2.3"}, "10.1.2.3", "", nil},
		{"ip literal other", []string{"10.1.2.3"}, "10.1.2.4", "", ErrSSHHostNotAllowed},
		{"cidr match", []string{"10.0.0.0/8"}, "10.20.30.40", "", nil},
		{"cidr miss", []string{"10.0.0.0/8"}, "192.168.1.1", "", ErrSSHHostNotAllowed},
		{"cidr v6 match", []string{"fd00::/8"}, "fd12::1", "", nil},
		{"ipv4-mapped matches v4 cidr", []string{"10.0.0.0/8"}, "::ffff:10.1.1.1", "", nil},
		{"ip literal not covered by hostname entry", []string{"git.internal.example"}, "10.0.0.1", "", ErrSSHHostNotAllowed},

		// A hostname matches only hostname entries: address and network
		// entries never allow a name, whatever it resolves to.
		{"hostname under network entry", []string{"10.0.0.0/8"}, "inside.example", "", ErrSSHHostNotAllowed},
		{"hostname under v6 network entry", []string{"fd00::/8"}, "v6.example", "", ErrSSHHostNotAllowed},
		{"hostname under address entry", []string{"127.0.0.1"}, "localhost", "", ErrSSHHostNotAllowed},

		// Ports. No port on the entry means any port; a port on the entry
		// must match, with a missing remote port meaning 22.
		{"entry without port, any port", []string{"gitlab.corp"}, "gitlab.corp", "2222", nil},
		{"entry port match", []string{"gitlab.corp:2222"}, "gitlab.corp", "2222", nil},
		{"entry port mismatch", []string{"gitlab.corp:2222"}, "gitlab.corp", "22", ErrSSHHostNotAllowed},
		{"entry port 22 matches default", []string{"gitlab.corp:22"}, "gitlab.corp", "", nil},
		{"entry port mismatch default", []string{"gitlab.corp:2222"}, "gitlab.corp", "", ErrSSHHostNotAllowed},
		{"entry port with leading zero", []string{"gitlab.corp:02222"}, "gitlab.corp", "2222", nil},
		{"cidr with port match", []string{"10.0.0.0/8:2222"}, "10.1.1.1", "2222", nil},
		{"cidr with port mismatch", []string{"10.0.0.0/8:2222"}, "10.1.1.1", "", ErrSSHHostNotAllowed},
		{"bracketed v6 cidr with port", []string{"[fd00::/8]:2222"}, "fd00::1", "2222", nil},
		{"bracketed v6 cidr with port mismatch", []string{"[fd00::/8]:2222"}, "fd00::1", "22", ErrSSHHostNotAllowed},

		{"no entries", nil, "git.internal.example", "", ErrSSHHostNotAllowed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mustAllowedHosts(t, tt.allow...).Match(tt.host, tt.port)
			if tt.wantErr == nil && err != nil {
				t.Fatalf("Match(%q, %q) = %v, want nil", tt.host, tt.port, err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("Match(%q, %q) = %v, want %v", tt.host, tt.port, err, tt.wantErr)
			}
		})
	}
}

func TestParseAllowedHostsRejectsBadEntries(t *testing.T) {
	for _, entry := range []string{
		"",
		"   ",
		"10.0.0.0/33",
		"not a host",
		"host:notaport",
		"host:70000",
		":22",
		"0177.0.0.1",
		"-oProxyCommand=id",
		// An explicit empty port, text after a closing bracket, and
		// brackets where they do not belong.
		"git.internal.example:",
		"10.0.0.1:",
		"[fd00::1]:",
		"[fd00::1]x",
		"[fd00::/8]:22x",
		"[fd00::1]]",
		"host[1]",
		"host:0",
	} {
		if _, err := ParseAllowedHosts([]string{entry}); err == nil {
			t.Errorf("ParseAllowedHosts(%q) accepted a bad entry", entry)
		}
	}
}

// TestValidateGitRemotePolicy covers the ssh policy as applied through
// ValidateGitRemote, for both URL and scp-style remotes.
func TestValidateGitRemotePolicy(t *testing.T) {
	listed := GitRemotePolicy{AllowedSSHHosts: mustAllowedHosts(t, "git.internal.example", "10.0.0.0/8", "gitlab.corp:2222")}
	// Allowed hosts, once configured, apply to admins too.
	listedAdmin := GitRemotePolicy{AllowedSSHHosts: listed.AllowedSSHHosts, AllowAnySSHHost: true}
	nobody := GitRemotePolicy{}
	admin := GitRemotePolicy{AllowAnySSHHost: true}

	tests := []struct {
		name    string
		remote  string
		policy  GitRemotePolicy
		wantErr error
	}{
		// Non-ssh transports are untouched by the ssh policy.
		{"https ignores policy", "https://1.1.1.1/x.git", nobody, nil},
		{"https still address checked", "https://10.0.0.1/x.git", listed, ErrPrivateIP},
		{"git ignores policy", "git://1.1.1.1/x.git", nobody, nil},

		// With allowed hosts configured, the host must be one of them, for
		// everyone.
		{"ssh url allowed by name", "ssh://git@git.internal.example/x.git", listed, nil},
		{"ssh url with a trailing dot", "ssh://git@git.internal.example./x.git", listed, ErrSSHHostNotAllowed},
		{"scp with a trailing dot", "git@git.internal.example.:x.git", listed, ErrSSHHostNotAllowed},
		{"ssh url allowed by cidr", "ssh://git@10.2.3.4/x.git", listed, nil},
		{"ssh url denied", "ssh://git@evil.example/x.git", listed, ErrSSHHostNotAllowed},
		{"ssh url denied for admin too", "ssh://git@evil.example/x.git", listedAdmin, ErrSSHHostNotAllowed},
		{"ssh url wrong port", "ssh://git@gitlab.corp/x.git", listed, ErrSSHHostNotAllowed},
		{"ssh url right port", "ssh://git@gitlab.corp:2222/x.git", listed, nil},
		{"ssh url ipv6 port", "ssh://git@[fd00::1]:2222/x.git", GitRemotePolicy{AllowedSSHHosts: mustAllowedHosts(t, "[fd00::/8]:2222")}, nil},
		{"git+ssh denied", "git+ssh://git@evil.example/x.git", listed, ErrSSHHostNotAllowed},
		{"ssh+git allowed", "ssh+git://git@git.internal.example/x.git", listed, nil},
		{"scp allowed", "git@git.internal.example:x.git", listed, nil},
		{"scp denied", "git@evil.example:x.git", listed, ErrSSHHostNotAllowed},
		{"scp bracketed port right", "[git@gitlab.corp:2222]:x.git", listed, nil},
		{"scp bracketed port wrong", "[git@gitlab.corp:22]:x.git", listed, ErrSSHHostNotAllowed},
		{"scp cidr", "git@10.9.9.9:x.git", listed, nil},
		{"scp ipv6 literal", "git@[fd00::1]:x.git", GitRemotePolicy{AllowedSSHHosts: mustAllowedHosts(t, "fd00::/8")}, nil},

		// With no allowed hosts configured, only a policy that allows any
		// host passes.
		{"no allowlist, admin", "ssh://git@10.0.0.1/x.git", admin, nil},
		{"no allowlist, scp admin", "git@10.0.0.1:x.git", admin, nil},
		{"no allowlist, user", "ssh://git@10.0.0.1/x.git", nobody, ErrSSHRequiresAdmin},
		{"no allowlist, scp user", "git@10.0.0.1:x.git", nobody, ErrSSHRequiresAdmin},
		{"no allowlist, user bracketed", "[git@10.0.0.1:2222]:x.git", nobody, ErrSSHRequiresAdmin},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := ValidateGitRemote(context.Background(), tt.remote, tt.policy)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if v.Transport == GitTransportSSH && len(v.Config) != 0 {
				t.Errorf("ssh remote carries git config: %v", v.Config)
			}
		})
	}
}

func TestSplitAllowedHostPort(t *testing.T) {
	tests := []struct {
		in, host, port string
		ok             bool
	}{
		{"example.com", "example.com", "", true},
		{"example.com:2222", "example.com", "2222", true},
		{"10.0.0.0/8", "10.0.0.0/8", "", true},
		{"10.0.0.0/8:2222", "10.0.0.0/8", "2222", true},
		{"fd00::1", "fd00::1", "", true},
		{"fd00::/8", "fd00::/8", "", true},
		{"[fd00::1]", "fd00::1", "", true},
		{"[fd00::1]:2222", "fd00::1", "2222", true},
		{"[fd00::/8]:22", "fd00::/8", "22", true},
		{"example.com:", "", "", false},
		{"[fd00::1]:", "", "", false},
		{"[fd00::1]x", "", "", false},
		{"[fd00::1", "", "", false},
		{"a[b]", "", "", false},
	}
	for _, tt := range tests {
		host, port, ok := splitAllowedHostPort(tt.in)
		if host != tt.host || port != tt.port || ok != tt.ok {
			t.Errorf("splitAllowedHostPort(%q) = %q, %q, %t; want %q, %q, %t", tt.in, host, port, ok, tt.host, tt.port, tt.ok)
		}
	}
}
