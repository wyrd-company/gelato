package config

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/robfig/cron/v3"
	"github.com/wyrd-company/gelato/pkg/ssrf"
)

// checkFormat returns what is wrong with a value that the schema allows, as
// far as its own source can show it. source holds every setting in that
// source, by key.
func (s Setting) checkFormat(v any, source map[string]value) []error {
	var errs []error
	check := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	if s.Type == durationType {
		if _, err := time.ParseDuration(v.(string)); err != nil {
			check(fmt.Errorf("want a shorter duration, got %q", v))
		}
	}
	switch s.Key {
	case "data-path":
		check(checkDataPath(v.(string)))
	case "ssh.listen-addr", "git.listen-addr", "http.listen-addr", "stats.listen-addr":
		check(checkListenAddr(v.(string)))
	case "ssh.public-url":
		check(checkPublicURL(v.(string), "ssh://git.example.org", "ssh"))
	case "git.public-url":
		check(checkPublicURL(v.(string), "git://git.example.org", "git"))
	case "http.public-url":
		check(checkPublicURL(v.(string), "https://git.example.org", "http", "https"))
	case "http.cors.allowed-origins":
		for i, origin := range v.([]string) {
			if err := checkOrigin(origin); err != nil {
				check(fmt.Errorf("entry %d %w", i, err))
			}
		}
	case "ssh.client-allowed-hosts":
		for _, host := range v.([]string) {
			// Blank entries are dropped.
			if strings.TrimSpace(host) != "" {
				_, err := ssrf.ParseAllowedHosts([]string{host})
				check(err)
			}
		}
	case "openbao.public-key-url":
		// Whether http is allowed depends on another setting.
		if u := strings.TrimSpace(v.(string)); u != "" {
			check(ValidateOpenBaoURL(u, true))
		}
	case "openbao.additional-public-key-urls":
		for i, u := range v.([]string) {
			if u = strings.TrimSpace(u); u == "" {
				check(fmt.Errorf("entry %d is blank", i))
			} else {
				check(ValidateOpenBaoURL(u, true))
			}
		}
	case "db.data-source":
		// Any value but a PostgreSQL URL, such as port=blue.sqlite, can name a
		// SQLite file, so a source has to choose postgres to rule that out.
		dataSource := v.(string)
		if source["db.driver"].v == "postgres" || isPostgresURL(dataSource) {
			check(CheckDataSource("postgres", dataSource))
		}
	case "jobs.mirror-pull":
		check(checkSchedule(v.(string)))
	case "nats.url":
		check(checkNATSURL(v.(string)))
	case "nats.creds.vault.address":
		// Whether http is allowed depends on another setting.
		check(checkVaultAddress(v.(string), true))
	case "nats.creds.vault.mount", "nats.creds.vault.path":
		if p := v.(string); p != strings.Trim(p, "/") {
			check(fmt.Errorf("must not start or end with a slash, got %q", p))
		}
	}
	return errs
}

// checkDataPath refuses what the data path cannot hold: it reaches ssh inside
// a double-quoted option value, where nothing escapes a double quote or a
// line break.
func checkDataPath(path string) error {
	if strings.ContainsAny(path, "\"\n\r") {
		return fmt.Errorf("must not contain double quotes or line breaks: %q", path)
	}
	return nil
}

// hostName matches a host name, or no host, which means every address.
var hostName = regexp.MustCompile(`^[A-Za-z0-9._-]*$`)

// checkListenAddr checks that a server can listen on an address of this form.
// It does not look up the host or try the port.
func checkListenAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err == nil && !hostName.MatchString(host) {
		_, err = netip.ParseAddr(host)
	}
	if err != nil || port == "" {
		return fmt.Errorf("want host:port, such as localhost:8080 or :8080, got %q", addr)
	}
	// The port can also be the name of a service, such as http.
	if _, err := net.DefaultResolver.LookupPort(context.Background(), "tcp", port); err != nil {
		return fmt.Errorf("want a port between 0 and 65535, got %q", addr)
	}
	return nil
}

// validPort tells whether a client can connect to the port of a URL, if the
// URL names one.
func validPort(u *url.URL) bool {
	p := u.Port()
	if p == "" {
		return true
	}
	n, err := strconv.ParseUint(p, 10, 16)
	return err == nil && n != 0
}

// checkPublicURL checks that clients can reach a server at a URL of this form,
// with one of the schemes. An empty one names no public address. Its error
// does not repeat the URL, which may hold a password.
func checkPublicURL(raw, example string, schemes ...string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || !slices.Contains(schemes, u.Scheme) || u.Hostname() == "" || !validPort(u) {
		return fmt.Errorf("want a URL such as %s, with a port between 1 and 65535 if it names one", example)
	}
	return nil
}

// checkOrigin checks an origin that may make cross-origin requests. A blank
// one matches nothing. Its error does not repeat the origin, which may be a
// URL that holds a password.
func checkOrigin(origin string) error {
	if origin == "" || origin == "*" || origin == "null" {
		return nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Hostname() == "" || !validPort(u) || origin != serializeOrigin(u) {
		return errors.New("is not an origin such as https://app.example.org, or *; write a lower-case scheme and host, and a port only if it is not the default, with nothing after them, not even a slash")
	}
	return nil
}

// serializeOrigin returns the origin of a URL as a browser writes it in an
// Origin header, which the server compares with each allowed origin as text.
func serializeOrigin(u *url.URL) string {
	host, port := strings.ToLower(u.Host), u.Port()
	if port == "" || u.Scheme == "http" && port == "80" || u.Scheme == "https" && port == "443" {
		host = strings.TrimSuffix(host, ":"+port)
	}
	return (&url.URL{Scheme: u.Scheme, Host: host}).String()
}

// publicOrigin returns the origin of http.public-url, or "", which matches no
// request, when that names none.
func publicOrigin(publicURL string) string {
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return ""
	}
	return serializeOrigin(u)
}

// checkSchedule checks the schedule of a job. An empty one means the default.
func checkSchedule(spec string) error {
	if spec == "" {
		return nil
	}
	// The parser panics on a time zone with nothing after it.
	zoneOnly := (strings.HasPrefix(spec, "TZ=") || strings.HasPrefix(spec, "CRON_TZ=")) && !strings.Contains(spec, " ")
	if !zoneOnly {
		if _, err := cron.ParseStandard(spec); err == nil {
			return nil
		}
	}
	return fmt.Errorf("want a cron expression such as */10 * * * *, or a descriptor such as @every 10m, got %q", spec)
}

// natsServers splits nats.url into the servers it names, as the NATS client
// does. A server without a scheme takes the transport of the first server.
func natsServers(raw string) []string {
	var servers []string
	scheme := "nats"
	for _, s := range strings.Split(raw, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if !strings.Contains(s, "://") {
			s = scheme + "://" + s
		}
		if len(servers) == 0 && isWebSocket(s) {
			scheme = "ws"
		}
		servers = append(servers, s)
	}
	return servers
}

func isWebSocket(server string) bool {
	scheme, _, _ := strings.Cut(strings.ToLower(server), "://")
	return scheme == "ws" || scheme == "wss"
}

// checkNATSURL checks the URL of each NATS server, and that the client can
// use them together. Its errors repeat no part of a URL, which may hold a
// password: even the port in a parse error can be one.
func checkNATSURL(raw string) error {
	servers := natsServers(raw)
	for _, s := range servers {
		u, err := url.Parse(s)
		if err != nil || credentialsOutsideUser(u) || u.User == nil && strings.Contains(u.RawQuery, "@") {
			return errors.New("is not a valid server URL, such as nats://<user>:<password>@<host>:4222; check the port, and percent-encode special characters in the user name and password")
		}
		if u.Hostname() == "" {
			return errors.New("holds a server URL that names no host")
		}
		if isWebSocket(s) != isWebSocket(servers[0]) {
			return errors.New("mixes WebSocket servers (ws, wss) with other servers; the servers must all be one or the other")
		}
		if !validPort(u) {
			return errors.New("names a port that is not between 1 and 65535")
		}
	}
	return nil
}

// unixScheme starts an address that is the path of a Unix socket.
const unixScheme = "unix://"

// checkVaultAddress checks the address of an OpenBao server, which is empty
// when none is set.
func checkVaultAddress(address string, allowInsecureHTTP bool) error {
	if address == "" {
		return nil
	}
	if socket, ok := strings.CutPrefix(address, unixScheme); ok {
		if socket == "" {
			return errors.New("names no socket; want an address such as unix:///run/openbao/bao.sock")
		}
		return nil
	}
	return ValidateOpenBaoURL(address, allowInsecureHTTP)
}

// credentialsOutsideUser tells a URL whose password holds a character such as
// a slash, which ends the host. Go then reads the user name as the host.
func credentialsOutsideUser(u *url.URL) bool {
	return u.User == nil && strings.Contains(u.Path+u.Fragment, "@")
}

// Servers returns the addresses of the NATS servers without credentials, for
// the log.
func (c NATSConfig) Servers() string {
	var hosts []string
	for _, s := range natsServers(c.URL) {
		if u, err := url.Parse(s); err == nil {
			hosts = append(hosts, u.Scheme+"://"+u.Host)
		}
	}
	return strings.Join(hosts, ",")
}

func isPostgresURL(dataSource string) bool {
	return strings.HasPrefix(dataSource, "postgres://") || strings.HasPrefix(dataSource, "postgresql://")
}

// CheckDataSource checks that the database driver can read the data source,
// without opening it. Its errors repeat no part of the data source, which may
// hold a password.
func CheckDataSource(driver, dataSource string) error {
	isURL := isPostgresURL(dataSource)
	if driver != "postgres" {
		if isURL {
			return errors.New("is a PostgreSQL connection string, which needs db.driver to be postgres")
		}
		return nil
	}
	_, err := pq.NewConfig(dataSource)
	if err == nil && isURL {
		var u *url.URL
		if u, err = url.Parse(dataSource); err == nil && credentialsOutsideUser(u) {
			err = errors.New("no user")
		}
	}
	if err != nil {
		return errors.New("is not a valid PostgreSQL connection string; check the port, quote a value with spaces, and percent-encode special characters in a URL's user name and password")
	}
	return nil
}
