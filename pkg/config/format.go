package config

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/wyrd-company/gelato/pkg/ssrf"
)

// checkFormat returns what is wrong with a value that the schema allows, as
// far as the value alone can show it.
func (s Setting) checkFormat(v any) []error {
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
	case "nats.url":
		check(checkNATSURL(v.(string)))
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

// natsServers splits nats.url into the servers it names, as the NATS client
// does.
func natsServers(raw string) []string {
	var servers []string
	for _, s := range strings.Split(raw, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if !strings.Contains(s, "://") {
			s = "nats://" + s
		}
		servers = append(servers, s)
	}
	return servers
}

// checkNATSURL checks the URL of each NATS server. Its errors repeat no part
// of a URL, which may hold a password: even the port in a parse error can be
// one.
func checkNATSURL(raw string) error {
	for _, s := range natsServers(raw) {
		u, err := url.Parse(s)
		if err != nil || credentialsOutsideUser(u) || u.User == nil && strings.Contains(u.RawQuery, "@") {
			return errors.New("is not a valid server URL, such as nats://<user>:<password>@<host>:4222; check the port, and percent-encode special characters in the user name and password")
		}
		if p := u.Port(); p != "" {
			if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
				return errors.New("names a port that is not between 1 and 65535")
			}
		}
	}
	return nil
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

// CheckDataSource checks that the database driver can read the data source,
// without opening it. Its errors repeat no part of the data source, which may
// hold a password.
func CheckDataSource(driver, dataSource string) error {
	isURL := strings.HasPrefix(dataSource, "postgres://") || strings.HasPrefix(dataSource, "postgresql://")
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
