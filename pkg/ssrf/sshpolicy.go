package ssrf

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
)

var (
	// ErrSSHHostNotAllowed is returned when an ssh remote names a host that is
	// not in the operator's list of allowed hosts.
	ErrSSHHostNotAllowed = errors.New("remote host is not allowed")
	// ErrSSHRequiresAdmin is returned when no allowed ssh hosts are
	// configured and the caller may not choose an ssh host themselves.
	ErrSSHRequiresAdmin = errors.New("ssh remotes require a server admin when no allowed hosts are configured")
)

// GitRemotePolicy is the operator's policy for ssh remotes, applied by
// ValidateGitRemote on top of its address checks.
type GitRemotePolicy struct {
	// AllowedSSHHosts lists the hosts an ssh remote may name. git presents
	// the server's client key to every ssh host it reaches, so this is the
	// set of hosts the operator trusts with that key. When it is not empty it
	// applies to everyone, server admins included.
	AllowedSSHHosts AllowedHosts
	// AllowAnySSHHost permits ssh remotes to any host when AllowedSSHHosts is
	// empty. It is set for server admins, who may decide that themselves;
	// everyone else gets ErrSSHRequiresAdmin.
	AllowAnySSHHost bool
}

// checkSSH applies the policy to an ssh host and port ("" meaning the ssh
// default).
func (p GitRemotePolicy) checkSSH(host, port string) error {
	if len(p.AllowedSSHHosts) > 0 {
		return p.AllowedSSHHosts.Match(host, port)
	}
	if p.AllowAnySSHHost {
		return nil
	}
	return ErrSSHRequiresAdmin
}

// AllowedHosts is a parsed list of allowed hosts. Build one with
// ParseAllowedHosts.
type AllowedHosts []allowedHost

// allowedHost is one entry: a hostname or a network prefix, and an optional
// port.
type allowedHost struct {
	name   string
	prefix netip.Prefix
	port   string
}

// ParseAllowedHosts parses allowed-host entries. Each is a hostname, IP
// address or CIDR range, with an optional port:
//
//	git.internal.example, gitlab.corp:2222, 10.0.0.0/8, [fd00::/8]:22
//
// It fails on the first entry it cannot read, so a mistake in the
// configuration is reported when the configuration loads instead of quietly
// matching nothing.
func ParseAllowedHosts(entries []string) (AllowedHosts, error) {
	hosts := make(AllowedHosts, 0, len(entries))
	for _, raw := range entries {
		h, err := parseAllowedHost(raw)
		if err != nil {
			return nil, err
		}
		hosts = append(hosts, h)
	}
	return hosts, nil
}

func parseAllowedHost(raw string) (allowedHost, error) {
	entry := strings.TrimSpace(raw)
	if entry == "" {
		return allowedHost{}, fmt.Errorf("allowed host %q: empty entry", raw)
	}

	host, port, ok := splitAllowedHostPort(entry)
	if !ok {
		return allowedHost{}, fmt.Errorf("allowed host %q: not host, host:port, [address]:port or [network]:port", raw)
	}
	if port != "" {
		if !gitValidPort(port) || normalizePort(port, "") == "0" {
			return allowedHost{}, fmt.Errorf("allowed host %q: invalid port", raw)
		}
		port = normalizePort(port, "")
	}
	if host == "" {
		return allowedHost{}, fmt.Errorf("allowed host %q: missing host", raw)
	}

	if strings.Contains(host, "/") {
		p, err := netip.ParsePrefix(host)
		if err != nil {
			return allowedHost{}, fmt.Errorf("allowed host %q: invalid network", raw)
		}
		return allowedHost{prefix: p.Masked(), port: port}, nil
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return allowedHost{prefix: netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()), port: port}, nil
	}
	if !isDNSName(host) {
		return allowedHost{}, fmt.Errorf("allowed host %q: not a hostname, address, or network", raw)
	}
	return allowedHost{name: canonicalHostname(host), port: port}, nil
}

// Match reports whether host (and port, "" meaning the ssh default) is
// allowed. A hostname matches only hostname entries, by name. An IP address
// matches only address and network entries. Nothing is looked up: ssh
// connects to the host it is given, so a hostname is allowed only by name,
// and an address or network entry allows only remotes written as addresses.
func (a AllowedHosts) Match(host, port string) error {
	if port == "" {
		port = "22"
	}
	notAllowed := fmt.Errorf("%w: %q", ErrSSHHostNotAllowed, net.JoinHostPort(host, port))

	var candidates []allowedHost
	for _, h := range a {
		if h.port == "" || h.port == port {
			candidates = append(candidates, h)
		}
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		if containsAddr(candidates, addr) {
			return nil
		}
		return notAllowed
	}

	name := canonicalHostname(host)
	for _, h := range candidates {
		if h.name != "" && h.name == name {
			return nil
		}
	}
	return notAllowed
}

func containsAddr(hosts []allowedHost, addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, h := range hosts {
		if h.prefix.IsValid() && h.prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// canonicalHostname lower-cases a hostname. A trailing dot is kept: the
// resolver takes a name ending in a dot as fully qualified and skips its
// search domains, so with and without the dot a name can reach different
// hosts.
func canonicalHostname(host string) string {
	return strings.ToLower(host)
}

// splitAllowedHostPort splits an allowed-host entry into its host and
// optional port. The forms are host, host:port, an IPv6 address or network
// without a port, and [address]:port or [network]:port. ok is false for
// anything else, such as text after a closing bracket or a colon with no
// port after it.
func splitAllowedHostPort(s string) (host, port string, ok bool) {
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 || strings.Count(s, "[") != 1 || strings.Count(s, "]") != 1 {
			return "", "", false
		}
		host, rest := s[1:end], s[end+1:]
		switch {
		case rest == "":
			return host, "", true
		case strings.HasPrefix(rest, ":") && len(rest) > 1:
			return host, rest[1:], true
		default:
			return "", "", false
		}
	}
	if strings.ContainsAny(s, "[]") {
		return "", "", false
	}
	switch strings.Count(s, ":") {
	case 0:
		return s, "", true
	case 1:
		colon := strings.IndexByte(s, ':')
		if colon == len(s)-1 {
			return "", "", false
		}
		return s[:colon], s[colon+1:], true
	default:
		// An IPv6 address or network without brackets has no port.
		return s, "", true
	}
}
