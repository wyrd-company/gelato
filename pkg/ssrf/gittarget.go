package ssrf

import (
	"net/url"
	"strconv"
	"strings"
)

// gitTarget is where git connects for an ssh, git:// or scp-style remote.
type gitTarget struct {
	transport GitRemoteTransport
	// user is the user git hands ssh, empty for none. Always empty for
	// git://.
	user string
	// host is the host git connects to (for ssh, the host ssh reads from
	// the destination git gives it).
	host string
	// port is the port, as git hands it on, or empty for the default.
	port string
	// hostAndPort is the text git takes the host and port from, before
	// brackets are removed and the port is split off.
	hostAndPort string
}

// parseGitTarget reads remote the way git's connect code does
// (parse_connect_url, get_host_and_port and get_port in git's connect.c), and
// the ssh destination the way ssh does (the user ends at the last "@"). It
// returns ok false for a remote git does not reach over ssh or git://, such as
// a local path or a URL with another scheme.
//
// Following git rather than a URL parser is what makes the result the host
// and port git connects to: git percent-decodes a URL before reading it, does
// not stop the host at "?" or "#", and removes brackets after any "@[" in the
// remote, not only around the host.
func parseGitTarget(remote string) (target gitTarget, ok bool) {
	decoded := remote
	if gitIsURL(remote) {
		decoded = gitURLDecode(remote)
	}

	var rest string
	separator := byte('/')
	if i := strings.Index(decoded, "://"); i >= 0 {
		switch decoded[:i] {
		case "ssh", "git+ssh", "ssh+git":
			target.transport = GitTransportSSH
		case "git":
			target.transport = GitTransportGit
		default:
			return gitTarget{}, false
		}
		rest = decoded[i+3:]
	} else {
		if gitIsLocal(decoded) {
			return gitTarget{}, false
		}
		target.transport = GitTransportSSH
		rest = decoded
		separator = ':'
	}

	// The host ends at the separator that follows the bracketed part, if
	// any (host_end without removing brackets).
	end := gitHostEnd(rest)
	sep := strings.IndexByte(rest[end:], separator)
	if sep < 0 || end+sep == len(rest) {
		// git refuses a remote with no path.
		return gitTarget{}, false
	}
	target.hostAndPort = rest[:end+sep]

	host, port := gitHostAndPort(target.hostAndPort)
	if target.transport == GitTransportSSH && port == "" {
		// get_port: a port after the first colon of what is left.
		if c := strings.IndexByte(host, ':'); c >= 0 && gitValidPort(host[c+1:]) {
			host, port = host[:c], host[c+1:]
		}
	}
	target.port = port

	if target.transport == GitTransportSSH {
		// ssh splits the destination at its last "@".
		if at := strings.LastIndexByte(host, '@'); at >= 0 {
			target.user, host = host[:at], host[at+1:]
		}
	}
	target.host = host
	return target, true
}

// gitIsURL is git's is_url: a scheme of URL characters followed by "://".
func gitIsURL(s string) bool {
	if s == "" || !isURLSchemeChar(true, s[0]) {
		return false
	}
	i := 1
	for i < len(s) && s[i] != ':' {
		if !isURLSchemeChar(false, s[i]) {
			return false
		}
		i++
	}
	return strings.HasPrefix(s[i:], "://")
}

func isURLSchemeChar(first bool, c byte) bool {
	alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
	return alnum || (!first && (c == '+' || c == '-' || c == '.'))
}

// gitURLDecode is git's url_decode: everything after the scheme has its %XX
// sequences decoded, except those that would decode to a zero byte.
func gitURLDecode(s string) string {
	colon := strings.IndexByte(s, ':')
	if colon <= 0 {
		colon = 0
	}
	var b strings.Builder
	b.WriteString(s[:colon])
	for i := colon; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil && v > 0 {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// gitIsLocal is git's url_is_local_not_ssh on a system without drive
// letters: no colon, or a slash before the first colon.
func gitIsLocal(s string) bool {
	colon := strings.IndexByte(s, ':')
	slash := strings.IndexByte(s, '/')
	return colon < 0 || (slash >= 0 && slash < colon)
}

// gitHostEnd is git's host_end without removing brackets: if the remote has
// "@[" or starts with "[", the index of the matching "]", otherwise 0.
func gitHostEnd(s string) int {
	start := 0
	if i := strings.Index(s, "@["); i >= 0 {
		start = i + 1
	}
	if start < len(s) && s[start] == '[' {
		if j := strings.IndexByte(s[start+1:], ']'); j >= 0 {
			return start + 1 + j
		}
	}
	return 0
}

// gitHostAndPort is git's get_host_and_port: it removes the brackets found
// as in gitHostEnd and splits a port after the next colon. What follows the
// closing bracket, other than a port, is dropped, as git drops it.
func gitHostAndPort(s string) (host, port string) {
	start := 0
	if i := strings.Index(s, "@["); i >= 0 {
		start = i + 1
	}
	if start < len(s) && s[start] == '[' {
		if j := strings.IndexByte(s[start+1:], ']'); j >= 0 {
			j += start + 1
			host = s[:start] + s[start+1:j]
			after := s[j+1:]
			if c := strings.IndexByte(after, ':'); c >= 0 && gitValidPort(after[c+1:]) {
				port = after[c+1:]
			}
			return host, port
		}
	}
	if c := strings.IndexByte(s, ':'); c >= 0 {
		if gitValidPort(s[c+1:]) {
			return s[:c], s[c+1:]
		}
		if c == len(s)-1 {
			return s[:c], ""
		}
	}
	return s, ""
}

// gitValidPort reports whether git takes s as a port. git's own test
// (strtol) also accepts a sign or leading spaces; those forms leave the
// colon in the host here, and a host with a colon is refused later.
func gitValidPort(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	n, err := strconv.ParseUint(s, 10, 32)
	return err == nil && n < 65536
}

// normalizePort returns port as a plain decimal number ("022" is "22"), or
// def when port is empty.
func normalizePort(port, def string) string {
	if port == "" {
		return def
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return port
	}
	return strconv.FormatUint(n, 10)
}

// urlAuthority returns the text of a URL remote between "://" and the next
// "/".
func urlAuthority(remote string) string {
	i := strings.Index(remote, "://")
	if i < 0 {
		return ""
	}
	authority := remote[i+3:]
	if j := strings.IndexByte(authority, '/'); j >= 0 {
		authority = authority[:j]
	}
	return authority
}

// withoutUserInfo replaces the user information of a URL authority, which
// may hold a password, so the authority can appear in an error.
func withoutUserInfo(authority string) string {
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		return "..." + authority[at:]
	}
	return authority
}

// authorityIsPlain reports whether a URL remote's authority (between "://"
// and the next "/") is free of anything git and Go read differently: percent
// signs, "?", "#", backslashes, brackets other than around an IPv6 host, and
// spaces or control characters. Anywhere in the remote, "@[" may only start a
// bracketed host right after the user.
func authorityIsPlain(remote string, u *url.URL) bool {
	for i := range len(remote) {
		if remote[i] <= ' ' || remote[i] == 0x7f {
			return false
		}
	}
	i := strings.Index(remote, "://")
	if i < 0 {
		return false
	}
	authority := urlAuthority(remote)
	if strings.ContainsAny(authority, "%?#\\") {
		return false
	}

	// Brackets only as "[ipv6]" or "user@[ipv6]", with at most a port after.
	host := authority
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		host = host[at+1:]
	}
	if strings.ContainsAny(authority[:len(authority)-len(host)], "[]") {
		return false
	}
	if strings.ContainsAny(host, "[]") {
		if !strings.HasPrefix(host, "[") || strings.Count(host, "[") != 1 || strings.Count(host, "]") != 1 {
			return false
		}
		if after := host[strings.IndexByte(host, ']')+1:]; after != "" && !strings.HasPrefix(after, ":") {
			return false
		}
	}
	if at := strings.Index(remote, "@["); at >= 0 && at != i+3+len(authority)-len(host)-1 {
		return false
	}
	if strings.Count(remote, "@[") > 1 {
		return false
	}

	// What Go read as the authority is this text.
	rebuilt := u.Host
	if u.User != nil {
		rebuilt = u.User.String() + "@" + rebuilt
	}
	return rebuilt == authority
}
