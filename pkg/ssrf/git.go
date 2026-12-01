package ssrf

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

var (
	// ErrUnsupportedRemoteScheme is returned when a git remote is not a
	// network remote git can be pointed at: file://, ext::, or a local path.
	ErrUnsupportedRemoteScheme = errors.New("remote scheme is not allowed")
	// ErrAmbiguousHost is returned when a remote host is neither a canonical
	// IP literal nor a valid DNS name. Non-canonical IPv4 literals such as
	// "0177.0.0.1" end up here: Go and libcurl read them as different
	// addresses, so the address Go checks may not be the one git reaches.
	ErrAmbiguousHost = errors.New("remote host is not a canonical IP or DNS name")
)

// GitRemoteTransport is how git reaches a checked remote.
type GitRemoteTransport int

const (
	// GitTransportHTTP is an http or https remote. Its address is checked and
	// pinned to the address that was checked.
	GitTransportHTTP GitRemoteTransport = iota
	// GitTransportGit is a git:// remote. Its address is checked but cannot
	// be pinned, since git dials it itself rather than through libcurl.
	GitTransportGit
	// GitTransportSSH is an ssh remote. Which hosts it may name is set by the
	// GitRemotePolicy, since git authenticates to it with the server's own
	// client key.
	GitTransportSSH
)

// GitConfigEntry is a single git configuration key and value.
type GitConfigEntry struct {
	Key   string
	Value string
}

// ValidatedGitRemote is the result of checking a git remote URL.
type ValidatedGitRemote struct {
	// Transport is how git reaches the remote.
	Transport GitRemoteTransport
	// Config is the git configuration the check depends on, such as pinning
	// a hostname to the address that was checked. Render it with GitEnv,
	// which adds the settings every remote needs.
	Config []GitConfigEntry
}

// GitEnv returns the environment a git command must run with when it
// reaches the given checked remotes.
//
// git resolves hostnames again itself and follows the first HTTP redirect by
// default, so a remote that passed the check could still lead git somewhere
// else. This environment turns redirects off and pins each checked address.
// Every git command that reaches a checked remote must run with it.
func GitEnv(remotes ...ValidatedGitRemote) []string {
	// With redirects off, a repository that has moved must be named by its
	// new URL.
	entries := []GitConfigEntry{{Key: "http.followRedirects", Value: "false"}}
	for _, r := range remotes {
		entries = append(entries, r.Config...)
	}

	env := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(entries))}
	for i, e := range entries {
		env = append(env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, e.Key),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, e.Value),
		)
	}
	return env
}

// ValidateGitRemote checks that a git remote URL is a network remote on a
// public address, or, for ssh, a host the policy allows.
//
// The result must be rendered with GitEnv and applied to every git command
// that reaches the remote; the check depends on it.
//
// ssh remotes are not checked against address ranges: git authenticates to
// them with the server's own client key, so which hosts they may name is the
// operator's policy, applied here from policy.
//
// git:// remotes cannot be pinned, since git dials them itself rather than
// through libcurl. git resolves the hostname again on every fetch, so a name
// whose answer changes between the check and the connection is not caught
// for that transport.
func ValidateGitRemote(remote string, policy GitRemotePolicy) (ValidatedGitRemote, error) {
	if remote == "" {
		return ValidatedGitRemote{}, ErrInvalidURL
	}

	// scp-like syntax is recognised by git's own rules, never as "whatever
	// url.Parse rejects", since Go and libcurl disagree about what parses.
	if user, host, ok := parseBareSSHRemote(remote); ok {
		// The bracketed form [user@host:port]:path carries a port.
		host, port := splitHostPort(host)
		if err := validateSSHHost(user, host); err != nil {
			return ValidatedGitRemote{}, err
		}
		if err := policy.checkSSH(host, port); err != nil {
			return ValidatedGitRemote{}, err
		}
		return ValidatedGitRemote{Transport: GitTransportSSH}, nil
	}

	// The parser's message is not passed on: the typed error and a fixed
	// reason are all the caller needs.
	u, err := url.Parse(remote)
	if err != nil {
		return ValidatedGitRemote{}, fmt.Errorf("%w: cannot parse remote", ErrInvalidURL)
	}

	switch u.Scheme {
	case "ssh", "git+ssh", "ssh+git":
		if err := validateSSHHost(u.User.Username(), u.Hostname()); err != nil {
			return ValidatedGitRemote{}, err
		}
		if err := policy.checkSSH(u.Hostname(), u.Port()); err != nil {
			return ValidatedGitRemote{}, err
		}
		return ValidatedGitRemote{Transport: GitTransportSSH}, nil

	case "git":
		// git:// connects to any host and port, so it gets the same
		// address check as http.
		if _, err := validateRemoteHost(u.Hostname()); err != nil {
			return ValidatedGitRemote{}, err
		}
		return ValidatedGitRemote{Transport: GitTransportGit}, nil

	case "http", "https":
		addr, err := validateRemoteHost(u.Hostname())
		if err != nil {
			return ValidatedGitRemote{}, err
		}
		// Pin the checked address so git's own lookup cannot reach a
		// different one.
		return ValidatedGitRemote{
			Transport: GitTransportHTTP,
			Config:    curlResolvePin(u, addr),
		}, nil

	default:
		// file://, ext:: and local paths end up here. None is a network
		// remote, and ext:: runs a command.
		return ValidatedGitRemote{}, fmt.Errorf("%w: %q", ErrUnsupportedRemoteScheme, u.Scheme)
	}
}

// validateRemoteHost checks that a remote host is on a public address and
// returns the address to pin.
func validateRemoteHost(host string) (netip.Addr, error) {
	if host == "" {
		return netip.Addr{}, fmt.Errorf("%w: missing hostname", ErrInvalidURL)
	}

	if isLocalhost(host) {
		return netip.Addr{}, ErrPrivateIP
	}

	// netip.ParseAddr accepts only canonical forms, so non-canonical IPv4
	// literals (octal, hex, short forms) fall through to the DNS name check
	// below and are refused there rather than looked up.
	if addr, err := netip.ParseAddr(host); err == nil {
		if isPrivateOrInternal(net.IP(addr.AsSlice())) {
			return netip.Addr{}, ErrPrivateIP
		}
		return addr, nil
	}

	if !isDNSName(host) {
		return netip.Addr{}, fmt.Errorf("%w: %q", ErrAmbiguousHost, host)
	}

	// The resolver's message names the server's DNS resolver, which is not
	// the caller's to know. The fixed reason still tells them to check the
	// hostname.
	ips, err := net.DefaultResolver.LookupIPAddr(context.Background(), host)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%w: cannot resolve hostname", ErrInvalidURL)
	}
	if len(ips) == 0 {
		return netip.Addr{}, fmt.Errorf("%w: no addresses for hostname", ErrInvalidURL)
	}

	// Every address the name resolves to must be public, since git may
	// connect to any of them.
	for _, ip := range ips {
		if isPrivateOrInternal(ip.IP) {
			return netip.Addr{}, ErrPrivateIP
		}
	}

	addr, ok := netip.AddrFromSlice(ips[0].IP)
	if !ok {
		return netip.Addr{}, fmt.Errorf("%w: unusable address for hostname", ErrInvalidURL)
	}
	return addr.Unmap(), nil
}

// isDNSName reports whether a host is a valid DNS name. The final label must
// not be all-numeric (RFC 1123 section 2.1), which is what separates a real
// hostname from an IPv4 literal that netip rejected as non-canonical.
func isDNSName(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return false
	}

	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range label {
			c := label[i]
			isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
			if !isAlnum && c != '-' && c != '_' {
				return false
			}
		}
	}

	// An all-numeric final label means an IP address was meant. netip
	// already rejected it as non-canonical, so refuse rather than guess.
	last := labels[len(labels)-1]
	if _, err := strconv.ParseUint(last, 0, 64); err == nil {
		return false
	}

	return true
}

// curlResolvePin returns git configuration that pins the URL's host to the
// checked address, or nothing if the URL needs no pin.
func curlResolvePin(u *url.URL, addr netip.Addr) []GitConfigEntry {
	// An IP literal is already the address that was checked.
	if !addr.IsValid() || isIPLiteral(u.Hostname()) {
		return nil
	}

	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}

	return []GitConfigEntry{{
		Key:   "http.curloptResolve",
		Value: fmt.Sprintf("%s:%s:%s", u.Hostname(), port, addr.String()),
	}}
}

// isIPLiteral reports whether a host is a canonical IP address.
func isIPLiteral(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}

// parseBareSSHRemote recognises git's scp-like remote syntax
// (user@host:path, [user@host:port]:path, user@[v6:addr]:path) and returns
// the user and host. The rules follow git's connect.c: "://" makes a URL, a
// slash before the first colon makes a local path, "::" selects a remote
// helper, and brackets count only at the start or right after "user@".
func parseBareSSHRemote(remote string) (user, host string, ok bool) {
	colon, slash := strings.IndexByte(remote, ':'), strings.IndexByte(remote, '/')
	if strings.Contains(remote, "://") || colon < 0 || (slash >= 0 && slash < colon) {
		return "", "", false
	}
	userHost, rest := remote[:colon], remote[colon:]
	if open := strings.IndexByte(remote, '['); open == 0 || (open > 0 && open < colon && remote[open-1] == '@') {
		end := strings.IndexByte(remote, ']')
		if end < 0 {
			return "", "", false
		}
		userHost, rest = remote[:open]+remote[open+1:end], remote[end+1:]
	}
	if !strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, "::") {
		return "", "", false
	}
	if at := strings.LastIndexByte(userHost, '@'); at >= 0 {
		return userHost[:at], userHost[at+1:], true
	}
	return "", userHost, true
}

// validateSSHHost refuses ssh remotes with no host, whose user or host would
// reach ssh as a command-line option (git refuses these too), or whose host
// is not a plain DNS name or IP literal. The last rule keeps the host policy
// meaningful: ssh connects to exactly the name the policy matched.
func validateSSHHost(user, host string) error {
	if host == "" {
		return fmt.Errorf("%w: missing hostname", ErrInvalidURL)
	}
	if strings.HasPrefix(host, "-") || strings.HasPrefix(user, "-") {
		return fmt.Errorf("%w: ssh user or host looks like a command-line option", ErrInvalidURL)
	}
	if !isDNSName(host) && !isIPLiteral(host) {
		return fmt.Errorf("%w: %q", ErrAmbiguousHost, host)
	}
	return nil
}
