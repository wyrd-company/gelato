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
	// GitTransportGit is a git:// remote. Its address is checked and, for a
	// hostname, pinned by rewriting the remote to the checked address.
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
	// Host and Port are the host and port git connects to (for ssh, the
	// host and port ssh connects to). Port is a plain decimal number; the
	// transport's default port when the remote names none.
	Host, Port string
	// URL is, for an http or https remote, the remote without user
	// information, query or fragment: the URL git's http.<url>.* settings
	// are matched against.
	URL string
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
	// new URL. This setting is read last, so it overrides the plain
	// http.followRedirects of any other configuration. git still prefers an
	// http.<url>.followRedirects setting that matches the URL, and likewise
	// an http.<url>.curloptResolve over the pins added here; callers refuse
	// http remotes while such settings are configured (see the backend's
	// RemoteGitEnv).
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
// For ssh and git:// remotes the host and port are read the way git reads
// them (see parseGitTarget). A URL whose authority Go and git could read
// differently is refused rather than interpreted.
//
// ssh remotes are not checked against address ranges: git authenticates to
// them with the server's own client key, so which hosts they may name is the
// operator's policy, applied here from policy.
//
// Looking up a hostname stops when ctx ends; the remote is then refused.
func ValidateGitRemote(ctx context.Context, remote string, policy GitRemotePolicy) (ValidatedGitRemote, error) {
	if remote == "" {
		return ValidatedGitRemote{}, ErrInvalidURL
	}

	// "<transport>::<address>" selects a git remote helper, such as ext::,
	// which runs a command.
	if helper := remoteHelperName(remote); helper != "" {
		return ValidatedGitRemote{}, fmt.Errorf("%w: %q", ErrUnsupportedRemoteScheme, helper)
	}

	if target, ok := parseGitTarget(remote); ok {
		if gitIsURL(remote) {
			// A URL remote: Go must read the same authority as git.
			u, err := url.Parse(remote)
			if err != nil {
				return ValidatedGitRemote{}, fmt.Errorf("%w: cannot parse remote", ErrInvalidURL)
			}
			if !authorityIsPlain(remote, u) || u.Hostname() != target.host ||
				normalizePort(u.Port(), "") != normalizePort(target.port, "") ||
				(target.transport == GitTransportSSH && u.User.Username() != target.user) {
				return ValidatedGitRemote{}, fmt.Errorf("%w: %q", ErrAmbiguousHost, withoutUserInfo(urlAuthority(remote)))
			}
		} else if !scpIsPlain(remote) {
			return ValidatedGitRemote{}, fmt.Errorf("%w: %q", ErrAmbiguousHost, withoutUserInfo(target.hostAndPort))
		}

		switch target.transport {
		case GitTransportSSH:
			return validateSSHTarget(target, policy)
		default:
			return validateGitDaemonTarget(ctx, remote, target)
		}
	}

	// The parser's message is not passed on: the typed error and a fixed
	// reason are all the caller needs.
	u, err := url.Parse(remote)
	if err != nil {
		return ValidatedGitRemote{}, fmt.Errorf("%w: cannot parse remote", ErrInvalidURL)
	}

	switch u.Scheme {
	case "http", "https":
		addr, err := validateHTTPRemoteHost(ctx, u)
		if err != nil {
			return ValidatedGitRemote{}, err
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		// Pin the checked address so git's own lookup cannot reach a
		// different one.
		plain := *u
		plain.User, plain.RawQuery, plain.ForceQuery, plain.Fragment, plain.RawFragment = nil, "", false, "", ""
		return ValidatedGitRemote{
			Transport: GitTransportHTTP,
			Host:      u.Hostname(),
			Port:      port,
			URL:       plain.String(),
			Config:    curlResolvePin(u, addr),
		}, nil

	default:
		// file://, local paths and schemes git hands to other programs end
		// up here. None is a network remote this server reaches.
		return ValidatedGitRemote{}, fmt.Errorf("%w: %q", ErrUnsupportedRemoteScheme, u.Scheme)
	}
}

var validateHTTPRemoteHost = func(ctx context.Context, u *url.URL) (netip.Addr, error) {
	return validateRemoteHost(ctx, u.Hostname())
}

// remoteHelperName returns the helper a "<transport>::<address>" remote
// selects, as git's transport_get reads it, or "".
func remoteHelperName(remote string) string {
	i := 0
	for i < len(remote) && isURLSchemeChar(i == 0, remote[i]) {
		i++
	}
	if i > 0 && strings.HasPrefix(remote[i:], "::") {
		return remote[:i]
	}
	return ""
}

// validateSSHTarget checks an ssh remote's user, host and port, and applies
// the policy.
func validateSSHTarget(target gitTarget, policy GitRemotePolicy) (ValidatedGitRemote, error) {
	if err := validateSSHHost(target.user, target.host); err != nil {
		return ValidatedGitRemote{}, err
	}
	port := normalizePort(target.port, "22")
	if port == "0" {
		return ValidatedGitRemote{}, fmt.Errorf("%w: invalid port", ErrInvalidURL)
	}
	if err := policy.checkSSH(target.host, port); err != nil {
		return ValidatedGitRemote{}, err
	}
	return ValidatedGitRemote{Transport: GitTransportSSH, Host: target.host, Port: port}, nil
}

// validateGitDaemonTarget checks a git:// remote's host against address
// ranges and pins a hostname to the address that was checked.
func validateGitDaemonTarget(ctx context.Context, remote string, target gitTarget) (ValidatedGitRemote, error) {
	port := normalizePort(target.port, "9418")
	if port == "0" {
		return ValidatedGitRemote{}, fmt.Errorf("%w: invalid port", ErrInvalidURL)
	}
	addr, err := validateRemoteHost(ctx, target.host)
	if err != nil {
		return ValidatedGitRemote{}, err
	}
	return ValidatedGitRemote{
		Transport: GitTransportGit,
		Host:      target.host,
		Port:      port,
		Config:    gitDaemonPin(remote, target.host, port, addr),
	}, nil
}

// gitDaemonPin returns git configuration that makes git connect a git://
// remote to the checked address: git looks the hostname up again itself,
// and url.<base>.insteadOf rewrites the remote to the address before it
// does. An IP literal needs no pin.
func gitDaemonPin(remote, host, port string, addr netip.Addr) []GitConfigEntry {
	if !addr.IsValid() || isIPLiteral(host) {
		return nil
	}
	// The remote's authority is plain (see authorityIsPlain), so this prefix
	// is the text git matches.
	rest := remote[len("git://"):]
	prefix := remote
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		prefix = remote[:len("git://")+i+1]
	}
	pinned := "git://" + net.JoinHostPort(addr.String(), port) + "/"
	return []GitConfigEntry{{Key: "url." + pinned + ".insteadOf", Value: prefix}}
}

// lookupRemoteHost resolves a remote's hostname. Tests replace it.
var lookupRemoteHost = net.DefaultResolver.LookupIPAddr

// SetLookupHostForTesting makes remote hostnames resolve with lookup until
// the returned function is called. It lets tests in other packages check
// remotes that name made-up hosts without depending on DNS.
func SetLookupHostForTesting(lookup func(ctx context.Context, host string) ([]net.IPAddr, error)) (restore func()) {
	orig := lookupRemoteHost
	lookupRemoteHost = lookup
	return func() { lookupRemoteHost = orig }
}

// validateRemoteHost checks that a remote host is on a public address and
// returns the address to pin. A lookup stops when ctx ends.
func validateRemoteHost(ctx context.Context, host string) (netip.Addr, error) {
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
	ips, err := lookupRemoteHost(ctx, host)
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

// scpIsPlain reports whether an scp-style remote is free of forms git reads
// in surprising ways: spaces or control characters, and brackets other than
// one pair around the start of the host part ("[user@host:port]:path",
// "[host]:path", "user@[host]:path") right before the colon that starts the
// path.
func scpIsPlain(remote string) bool {
	for i := range len(remote) {
		if remote[i] <= ' ' || remote[i] == 0x7f {
			return false
		}
	}
	open, closing := strings.IndexByte(remote, '['), strings.IndexByte(remote, ']')
	if open < 0 && closing < 0 {
		return true
	}
	if strings.Count(remote, "[") != 1 || strings.Count(remote, "]") != 1 || closing < open {
		return false
	}
	if !strings.HasPrefix(remote[closing+1:], ":") {
		return false
	}
	if open == 0 {
		return true
	}
	// user@[host]: the bracket follows the only "@" before it, and no colon
	// comes before it.
	return remote[open-1] == '@' && strings.IndexByte(remote[:open], ':') < 0 &&
		strings.IndexByte(remote[:open-1], '@') < 0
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
	if !isPlainSSHUser(user) {
		// The user part is not repeated: it may hold a password.
		return fmt.Errorf("%w: ssh user name is not plain", ErrInvalidURL)
	}
	if !isDNSName(host) && !isIPLiteral(host) {
		return fmt.Errorf("%w: %q", ErrAmbiguousHost, host)
	}
	return nil
}

// isPlainSSHUser reports whether an ssh user name is empty or made of
// letters, digits and ".", "_", "~", "+" and "-" only.
func isPlainSSHUser(user string) bool {
	for i := range len(user) {
		c := user[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '~' || c == '+' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}
