package config

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/wyrd-company/gelato/docs/specifications"
)

// loadError loads the configuration and returns its error, which must exist.
func loadError(t *testing.T, args ...string) string {
	t.Helper()
	_, _, err := Load(parseFlags(t, args...))
	if err == nil {
		t.Fatal("Load() accepted the settings")
	}
	return err.Error()
}

func wantNone(t *testing.T, text string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(text, u) {
			t.Errorf("%q in:\n%s", u, text)
		}
	}
}

// TestInvalidConnectionStringsAreNotRepeated checks that a connection string
// that cannot work is refused offline, by an error that repeats no part of
// its password.
func TestInvalidConnectionStringsAreNotRepeated(t *testing.T) {
	for _, tt := range []struct{ name, driver, dataSource, natsURL, key string }{
		{name: "nats port", natsURL: "nats://bot:s3cret@nats:42x2", key: "nats.url"},
		{name: "nats port range", natsURL: "nats://bot:s3cret@nats:70000", key: "nats.url"},
		{name: "nats second server", natsURL: "nats://ok:4222, bot:s3cret@nats:42x2", key: "nats.url"},
		{name: "nats slash in password", natsURL: "nats://bot:s3cret/x@nats:4222", key: "nats.url"},
		{name: "nats slash in numeric password", natsURL: "nats://bot:123/s3cret@nats:4222", key: "nats.url"},
		{name: "nats slash in token", natsURL: "nats://s3cret/x@nats:4222", key: "nats.url"},
		{name: "nats bad escape", natsURL: "nats://bot:s3cret%zz@nats:4222", key: "nats.url"},
		{name: "postgres port", driver: "postgres", dataSource: "postgres://gelato:s3cret@db:54x2/gelato", key: "db.data-source"},
		{name: "postgres slash in password", driver: "postgres", dataSource: "postgres://gelato:123/s3cret@db/gelato", key: "db.data-source"},
		{name: "postgres space in password", driver: "postgres", dataSource: "host=db password=a s3cret user=gelato", key: "db.data-source"},
		{name: "postgres string for sqlite", driver: "sqlite", dataSource: "postgres://gelato:s3cret@db/gelato", key: "db.data-source"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("GELATO_DATA_PATH", t.TempDir())
			if tt.driver != "" {
				t.Setenv("GELATO_DB_DRIVER", tt.driver)
				t.Setenv("GELATO_DB_DATA_SOURCE", tt.dataSource)
			} else {
				t.Setenv("GELATO_NATS_URL", tt.natsURL)
			}
			err := loadError(t)
			wantAll(t, err, tt.key+" (GELATO_")
			wantNone(t, err, "s3cret", "123")
		})
	}

	for _, natsURL := range []string{"", "nats", "nats://bot:s3cret@nats:4222", "nats://t0ken@nats", "a:4222,tls://b:4222", "wss://nats/path"} {
		if err := checkNATSURL(natsURL); err != nil {
			t.Errorf("checkNATSURL(%q) = %v", natsURL, err)
		}
	}
	for _, dataSource := range []string{"postgres://gelato:s3%2Fcret@db/gelato?sslmode=disable", "host=db password='a b' dbname=gelato"} {
		if err := CheckDataSource("postgres", dataSource); err != nil {
			t.Errorf("CheckDataSource(%q) = %v", dataSource, err)
		}
	}
	if got, want := (NATSConfig{URL: "nats://bot:s3cret@a:4222, t0ken@b"}).Servers(), "nats://a:4222,nats://b"; got != want {
		t.Errorf("Servers() = %q, want %q", got, want)
	}
}

// TestEmptyListVariable checks that a list variable that is left out keeps
// the file's list, one that is empty is an error, and [] empties the list.
func TestEmptyListVariable(t *testing.T) {
	for _, s := range settings {
		if _, isList := s.Schema.Default.([]any); !isList {
			continue
		}
		t.Run(s.Key, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("GELATO_DATA_PATH", t.TempDir())
			for _, text := range []string{"", " ", s.Schema.LegacySeparator} {
				t.Setenv(s.EnvVar(), text)
				wantAll(t, loadError(t), s.Key+" ("+s.EnvVar()+"): want a JSON array")
			}
			t.Setenv(s.EnvVar(), "[]")
			mustLoad(t)
		})
	}
}

// TestFileValuesHaveTheTypesOfTheSchema checks that a file's values are not
// converted from another YAML type.
func TestFileValuesHaveTheTypesOfTheSchema(t *testing.T) {
	for _, tt := range []struct{ file, err string }{
		{"git: {max-connections: \"32\"}", `git.max-connections (FILE): want a whole number, got "32"`},
		{"git: {max-connections: 3.5}", `want a whole number, got "3.5"`},
		{"git: {max-connections: 99999999999999999999}", "want a whole number"},
		{"ssh: {client-allowed-hosts: [123]}", "ssh.client-allowed-hosts (FILE): want a list of strings: item 0: want a string; put 123 in quotes"},
		{"ssh: {client-allowed-hosts: [a.example, ~]}", "item 1: want a string"},
		{"ssh: {client-allowed-hosts: a.example}", "want a list of strings"},
		{"name: 123", "name (FILE): want a string; put 123 in quotes"},
		{"name: true", "put true in quotes"},
		{"name: [a]", "want a single value"},
		{"db: {data-source: 123}", "db.data-source (FILE): want a string; put the value in quotes"},
		{"ssh: {enabled: \"true\"}", `want true or false, got "true"`},
		{"ssh: {enabled: 1}", `want true or false, got "1"`},
		{"ssh: {idle-timeout: \"600\"}", `want a duration such as 90s, 5m or 1h30m, got "600"`},
		{"ssh: {idle-timeout: -1}", `want a duration such as 90s, 5m or 1h30m, got "-1"`},
		{"openbao: {poll-interval: 60}", `want a duration such as 90s, 5m or 1h30m, got "60"`},
		{"ssh: {idle-timeout: 1.5}", `got "1.5"`},
		{"ssh: {enabled: null}", "ssh.enabled (FILE): has no value"},
		{"ssh: {enabled: }", "ssh.enabled (FILE): has no value"},
		{"ssh: {enabled: !!null x}", "ssh.enabled (FILE): has no value"},
		{"name: ~", "name (FILE): has no value"},
		{"git: {max-connections: null}", "git.max-connections (FILE): has no value"},
		{"ssh: {idle-timeout: null}", "ssh.idle-timeout (FILE): has no value"},
		{"initial-admin-keys:", "initial-admin-keys (FILE): has no value"},
		{"http: {tls-key-path: null}", "http.tls-key-path (FILE): has no value"},
		{"ssh: null", `FILE: "ssh": has no value`},
		{"ssh:", `FILE: "ssh": has no value`},
		{"http: {cors: ~}", `FILE: "http.cors": has no value`},
		{"null", "has no value"},
	} {
		t.Run(tt.file, func(t *testing.T) {
			clearEnv(t)
			dir := t.TempDir()
			t.Setenv("GELATO_DATA_PATH", dir)
			file := writeFile(t, dir, FileName, tt.file+"\n")
			wantAll(t, loadError(t), strings.ReplaceAll(tt.err, "FILE", file+":1"))
			if err := ValidateYAML([]byte(tt.file)); err == nil {
				t.Error("ValidateYAML() accepted the file")
			}
		})
	}

	for _, file := range []string{
		"git: {max-connections: 32.0}",
		"ssh: {idle-timeout: 0, max-timeout: \"0\"}",
		"log: {time-format: 2006-01-02}",
		"name: \"123\"",
		"# name: x",
		"---",
	} {
		if err := ValidateYAML([]byte(file)); err != nil {
			t.Errorf("ValidateYAML(%q) = %v", file, err)
		}
	}
}

// TestFormatsAreCheckedInEachSource checks that a higher source does not hide
// a value that can never work.
func TestFormatsAreCheckedInEachSource(t *testing.T) {
	for _, tt := range []struct{ file, env, flag, err string }{
		{file: "ssh: {idle-timeout: 999999999999h}", flag: "--ssh-idle-timeout=5m", err: "ssh.idle-timeout (FILE): want a shorter duration"},
		{file: "ssh: {client-allowed-hosts: [\"10.0.0.0/33\", ok.example, \"10.0.0.0/34\"]}", flag: "--ssh-client-allowed-hosts=[]", err: "10.0.0.0/33|10.0.0.0/34"},
		{file: "data-path: 'a\"b'", flag: "--data-path=DIR", err: "data-path (FILE): must not contain double quotes"},
		{file: "openbao: {public-key-url: not a url}", flag: "--openbao-public-key-url=https://openbao/k", err: "openbao.public-key-url (FILE): "},
		{file: "openbao: {additional-public-key-urls: [\"\"]}", flag: "--openbao-additional-public-key-urls=[]", err: "openbao.additional-public-key-urls (FILE): entry 0 is blank"},
		{file: "openbao: {public-key-url: \"https://openbao:99999/k\"}", flag: "--openbao-public-key-url=https://openbao/k", err: "openbao.public-key-url (FILE): \"https://openbao:99999/k\" names a port"},
		{file: "openbao: {additional-public-key-urls: [\"https://openbao:82x0/k\"]}", flag: "--openbao-additional-public-key-urls=[]", err: "openbao.additional-public-key-urls (FILE): not a valid URL"},
		{file: "http: {public-url: \"https://git.example.org:443x\"}", flag: "--http-public-url=https://git.example.org", err: "http.public-url (FILE): want a URL such as https://"},
		{file: "http: {public-url: https//git.example.org}", env: "GELATO_HTTP_PUBLIC_URL=https://git.example.org", err: "http.public-url (FILE): want a URL such as https://"},
		{file: "ssh: {public-url: \"ssh://git.example.org:22x\"}", flag: "--ssh-public-url=ssh://git.example.org", err: "ssh.public-url (FILE): want a URL such as ssh://"},
		{file: "git: {public-url: \"git://git.example.org:94x8\"}", flag: "--git-public-url=git://git.example.org", err: "git.public-url (FILE): want a URL such as git://"},
		{file: "http: {cors: {allowed-origins: [\"*\", https//app.example.org]}}", flag: "--http-cors-allowed-origins=[]", err: "http.cors.allowed-origins (FILE): entry 1 is not an origin"},
		{file: "http: {cors: {allowed-origins: [\"https://app.example.org/\"]}}", flag: "--http-cors-allowed-origins=[\"https://app.example.org\"]", err: "http.cors.allowed-origins (FILE): entry 0 is not an origin"},
		{file: "nats: {url: \"nats://nats:42x2\"}", env: "GELATO_NATS_URL=nats://nats:4222", err: "nats.url (FILE): is not a valid server URL"},
		{file: "nats: {url: \"nats://a, ws://b\"}", env: "GELATO_NATS_URL=nats://nats:4222", err: "nats.url (FILE): mixes WebSocket servers"},
		{file: "db: {driver: postgres, data-source: \"postgres://db:54x2/gelato\"}", env: "GELATO_DB_DATA_SOURCE=postgres://db/gelato", err: "db.data-source (FILE): is not a valid PostgreSQL connection string"},
		{file: "db: {driver: postgres, data-source: \"host=db password=a b user=gelato\"}", env: "GELATO_DB_DATA_SOURCE=postgres://db/gelato", err: "db.data-source (FILE): is not a valid PostgreSQL connection string"},
		{file: "jobs: {mirror-pull: every day}", flag: "--jobs-mirror-pull=@daily", err: "jobs.mirror-pull (FILE): want a cron expression"},
		{file: "ssh: {listen-addr: bad-address}", flag: "--ssh-listen-addr=:23231", err: "ssh.listen-addr (FILE): want host:port"},
		{file: "git: {listen-addr: bad-address}", flag: "--git-listen-addr=:9418", err: "git.listen-addr (FILE): want host:port"},
		{file: "http: {listen-addr: bad-address}", flag: "--http-listen-addr=:23232", err: "http.listen-addr (FILE): want host:port"},
		{file: "stats: {listen-addr: bad-address}", env: "GELATO_STATS_LISTEN_ADDR=:23233", err: "stats.listen-addr (FILE): want host:port"},
		{file: "db: {data-source: \"postgres://db:54x2/gelato\"}", env: "GELATO_DB_DATA_SOURCE=gelato.db", err: "db.data-source (FILE): is not a valid PostgreSQL connection string"},
	} {
		t.Run(tt.file, func(t *testing.T) {
			clearEnv(t)
			dir := t.TempDir()
			t.Setenv("GELATO_DATA_PATH", dir)
			file := writeFile(t, dir, FileName, tt.file+"\n")
			var args []string
			if tt.flag != "" {
				args = append(args, strings.ReplaceAll(tt.flag, "DIR", dir))
			}
			if tt.env != "" {
				setenv(t, []string{tt.env})
			}
			err := loadError(t, args...)
			wantAll(t, err, strings.Split(strings.ReplaceAll(tt.err, "FILE", file+":1"), "|")...)
			if strings.Contains(err, "(--") || strings.Contains(err, "(GELATO_") {
				t.Errorf("the valid source is blamed too:\n%s", err)
			}
		})
	}
}

// TestPostgresDataSourceIsCheckedInItsSource checks that a source that chooses
// postgres needs a PostgreSQL connection string, whatever replaces it.
func TestPostgresDataSourceIsCheckedInItsSource(t *testing.T) {
	for _, dataSource := range []string{"db.example.org", "gelato.db"} {
		for _, tt := range []struct {
			name      string
			env, args []string
		}{
			{name: "alone"},
			{name: "data source from env", env: []string{"GELATO_DB_DATA_SOURCE=postgres://gelato@db.example.org/gelato"}},
			{name: "driver from flag", args: []string{"--db-driver=sqlite"}},
			{name: "both replaced", env: []string{"GELATO_DB_DATA_SOURCE=other.db"}, args: []string{"--db-driver=sqlite"}},
		} {
			t.Run(dataSource+"/"+tt.name, func(t *testing.T) {
				clearEnv(t)
				dir := t.TempDir()
				t.Setenv("GELATO_DATA_PATH", dir)
				file := writeFile(t, dir, FileName, "db: {driver: postgres, data-source: "+dataSource+"}\n")
				setenv(t, tt.env)
				err := loadError(t, tt.args...)
				wantAll(t, err, "db.data-source ("+file+":1): is not a valid PostgreSQL connection string")
				if n := strings.Count(err, "db.data-source ("); n != 1 {
					t.Errorf("db.data-source is reported %d times, want once:\n%s", n, err)
				}
			})
		}
	}
}

// TestDriverIsCheckedInTheResult checks that a data source for another driver
// is no mistake in a source that does not set the driver.
func TestDriverIsCheckedInTheResult(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	writeFile(t, dir, FileName, "db: {data-source: gelato.db}\n")
	t.Setenv("GELATO_DB_DRIVER", "postgres")
	t.Setenv("GELATO_DB_DATA_SOURCE", "postgres://db/gelato")
	mustLoad(t)
}

// TestSQLiteFileNamedLikeAKeyword checks that a file name that looks like a
// PostgreSQL keyword and value is refused only for PostgreSQL.
func TestSQLiteFileNamedLikeAKeyword(t *testing.T) {
	const name = "port=blue.sqlite"
	for _, file := range []string{
		"db: {data-source: " + name + "}",
		"db: {driver: sqlite, data-source: " + name + "}",
	} {
		clearEnv(t)
		dir := t.TempDir()
		t.Setenv("GELATO_DATA_PATH", dir)
		writeFile(t, dir, FileName, file+"\n")
		if got, want := mustLoad(t).DB.DataSource, filepath.Join(dir, name); got != want {
			t.Errorf("%s: data source %q, want %q", file, got, want)
		}
		t.Setenv("GELATO_DB_DRIVER", "postgres")
		wantAll(t, loadError(t), "db.data-source ("+filepath.Join(dir, FileName)+":1): is not a valid PostgreSQL connection string")
	}
}

// TestListenAddresses checks which addresses are refused before a server
// tries to listen on them.
func TestListenAddresses(t *testing.T) {
	for _, addr := range []string{":23231", ":0", "localhost:23231", "0.0.0.0:80", "[::]:80", "[::1]:80", "[fe80::1%eth0]:80", "git_server.example:65535", ":http"} {
		if err := checkListenAddr(addr); err != nil {
			t.Errorf("checkListenAddr(%q) = %v", addr, err)
		}
	}
	for addr, want := range map[string]string{
		"":                       "want host:port",
		"bad-address":            "want host:port",
		"23231":                  "want host:port",
		"localhost:":             "want host:port",
		"::1:80":                 "want host:port",
		"[::1]":                  "want host:port",
		"[::1:80":                "want host:port",
		"[::zz]:80":              "want host:port",
		"bad host:80":            "want host:port",
		"http://localhost:23232": "want host:port",
		":65536":                 "want a port",
		":-1":                    "want a port",
		":no-such-service":       "want a port",
	} {
		if err := checkListenAddr(addr); err == nil {
			t.Errorf("checkListenAddr(%q) accepted the address", addr)
		} else {
			wantAll(t, err.Error(), want, strconv.Quote(addr))
		}
	}
}

// TestPublicURLs checks that a public URL that clients cannot use is refused
// by itself, from each kind of source, and that no error repeats a password.
func TestPublicURLs(t *testing.T) {
	urls := map[string]struct{ valid, invalid []string }{
		"ssh.public-url": {
			valid:   []string{"", "ssh://localhost:23231", "ssh://git@git.example.org", "ssh://[::1]:22/"},
			invalid: []string{"git.example.org", "git@git.example.org:", "https://git.example.org", "ssh//git.example.org", "ssh://:23231", "ssh://git.example.org:s3cret"},
		},
		"git.public-url": {
			valid:   []string{"", "git://localhost", "git://git.example.org:9418"},
			invalid: []string{"git.example.org", "https://git.example.org", "git:git.example.org", "git://git.example.org:0"},
		},
		"http.public-url": {
			valid:   []string{"", "http://localhost:23232", "https://git.example.org/", "https://example.org/git", "http://[::1]:23232/@org", "HTTPS://git.example.org", "https://bot:s3cret@git.example.org"},
			invalid: []string{" ", "/git", "git.example.org", "localhost:23232", "https//git.example.org", "https:git.example.org", "https:///git", "https://:443", "https://git example.org", "https://git.example.org:443x", "https://git.example.org:65536", "ssh://git.example.org", "https://bot:s3cret/x@git.example.org"},
		},
	}
	for key, tt := range urls {
		s := settings[slices.IndexFunc(settings, func(s Setting) bool { return s.Key == key })]
		section, _, _ := strings.Cut(key, ".")
		// load gives the URL in one kind of source.
		load := func(t *testing.T, kind, raw string) error {
			clearEnv(t)
			dir := t.TempDir()
			t.Setenv("GELATO_DATA_PATH", dir)
			var args []string
			switch kind {
			case "file":
				writeFile(t, dir, FileName, section+": {public-url: "+strconv.Quote(raw)+"}\n")
			case "variable":
				t.Setenv(s.EnvVar(), raw)
			case "flag":
				args = []string{"--" + s.Flag() + "=" + raw}
			}
			_, _, err := Load(parseFlags(t, args...))
			return err
		}
		for _, kind := range []string{"file", "variable", "flag"} {
			for _, raw := range tt.valid {
				if err := load(t, kind, raw); err != nil {
					t.Errorf("%s in the %s: %q is refused: %v", key, kind, raw, err)
				}
			}
			for _, raw := range tt.invalid {
				err := load(t, kind, raw)
				if err == nil {
					t.Errorf("%s in the %s: %q is accepted", key, kind, raw)
					continue
				}
				wantAll(t, err.Error(), key+" (", "want a URL such as ")
				wantNone(t, err.Error(), "s3cret")
			}
		}
	}
}

// TestAllowedOrigins checks that an entry that is not written as a browser
// writes its Origin header, and so can match none, is refused.
func TestAllowedOrigins(t *testing.T) {
	for _, origin := range []string{"*", "null", "", "https://app.example.org", "http://localhost:3000", "http://[::1]:3000", "app://localhost"} {
		if err := checkOrigin(origin); err != nil {
			t.Errorf("checkOrigin(%q) = %v", origin, err)
		}
	}
	for _, origin := range []string{
		"app.example.org", "localhost:3000", "https//app.example.org", "https://:443", "https://app.example.org:443x", "https://app.example.org:65536",
		"https://app.example.org/", "https://app.example.org/app", "https://app.example.org?", "https://app.example.org?a=b", "https://app.example.org#", "https://app.example.org#a", "https://bot:s3cret@app.example.org",
		"https://App.example.org", "HTTPS://app.example.org", "https://app.example.org:443", "http://app.example.org:80", "https://app.example.org:",
	} {
		if err := checkOrigin(origin); err == nil {
			t.Errorf("checkOrigin(%q) accepted the origin", origin)
		} else {
			wantNone(t, err.Error(), "s3cret")
		}
	}
}

// TestPublicOriginIsAllowed checks that the server allows the origin of its
// public URL, whatever else the URL holds, and that a hook and a new
// configuration file accept what the server hands them.
func TestPublicOriginIsAllowed(t *testing.T) {
	for publicURL, want := range map[string]string{
		"":                               "",
		"https://git.example.org":        "https://git.example.org",
		"https://git.example.org/gelato": "https://git.example.org",
		"https://git.example.org/a/?b#c": "https://git.example.org",
		"https://Git.example.org:443/":   "https://git.example.org",
		"http://git.example.org:443":     "http://git.example.org:443",
		"http://[::1]:80/gelato":         "http://[::1]",
		"http://[fe80::1%25eth0]:3000":   "http://[fe80::1%25eth0]:3000",
		"https://bücher.example/gelato":  "https://b%C3%BCcher.example",
	} {
		t.Run(publicURL, func(t *testing.T) {
			clearEnv(t)
			dir := t.TempDir()
			cfg := mustLoad(t, "--data-path", dir, "--http-public-url="+publicURL, "--http-cors-allowed-origins=[]")
			if got := cfg.HTTP.CORS.AllowedOrigins; !slices.Equal(got, []string{want}) {
				t.Errorf("allowed origins = %q, want %q", got, want)
			}
			if err := ValidateYAML([]byte(newConfigFile(cfg))); err != nil {
				t.Errorf("the new configuration file is not valid: %v", err)
			}
			setenv(t, cfg.Environ())
			if hook := mustLoad(t); !slices.Equal(hook.HTTP.CORS.AllowedOrigins, []string{want}) {
				t.Errorf("a hook's allowed origins = %q, want %q", hook.HTTP.CORS.AllowedOrigins, want)
			}
		})
	}
}

// TestMirrorPullSchedule checks that a schedule the scheduler cannot read is
// refused by itself.
func TestMirrorPullSchedule(t *testing.T) {
	clearEnv(t)
	t.Setenv("GELATO_DATA_PATH", t.TempDir())
	for _, spec := range []string{"soon", " ", "* * * *", "61 * * * *", "@every", "@every 10", "TZ=UTC", "CRON_TZ=UTC", "TZ=Nowhere/City 0 3 * * *"} {
		t.Setenv("GELATO_JOBS_MIRROR_PULL", spec)
		wantAll(t, loadError(t), "jobs.mirror-pull (GELATO_JOBS_MIRROR_PULL): want a cron expression")
	}
	for _, spec := range []string{"", "*/10 * * * *", "@every 10m", "@daily", "TZ=UTC 0 3 * * *"} {
		t.Setenv("GELATO_JOBS_MIRROR_PULL", spec)
		mustLoad(t)
	}
}

// TestNATSServerLists checks the server lists that are refused, and that the
// NATS client can use the others.
func TestNATSServerLists(t *testing.T) {
	for _, tt := range []struct{ url, err string }{
		{"nats://bot:s3cret@a:4222,ws://bot:s3cret@b:8080", "mixes WebSocket servers"},
		{"wss://a,tls://b", "mixes WebSocket servers"},
		{"a:4222,WS://b", "mixes WebSocket servers"},
		{"nats://", "names no host"},
		{"nats://:4222", "names no host"},
		{"nats://bot:s3cret@", "names no host"},
		{"nats://a, nats://bot:s3cret@:4222", "names no host"},
	} {
		err := checkNATSURL(tt.url)
		if err == nil {
			t.Errorf("checkNATSURL(%q) accepted the servers", tt.url)
			continue
		}
		wantAll(t, err.Error(), tt.err)
		wantNone(t, err.Error(), "s3cret")
	}

	for _, servers := range []string{"nats://a,tls://b,c:4222", "ws://a,wss://b", "WSS://a,b:8080", "[::1]:4222"} {
		if err := checkNATSURL(servers); err != nil {
			t.Errorf("checkNATSURL(%q) = %v", servers, err)
		}
		_, err := nats.Connect(servers, nats.SetCustomDialer(noDialer{}))
		if !errors.Is(err, errNoDial) && !errors.Is(err, nats.ErrNoServers) {
			t.Errorf("the client refuses %q before it dials: %v", servers, err)
		}
	}
	if got, want := (NATSConfig{URL: "ws://a, b:8080"}).Servers(), "ws://a,ws://b:8080"; got != want {
		t.Errorf("Servers() = %q, want %q", got, want)
	}
}

var errNoDial = errors.New("no connection in a test")

type noDialer struct{}

func (noDialer) Dial(string, string) (net.Conn, error) { return nil, errNoDial }

// TestIndependentErrorsAreReportedTogether checks that a mistake in one place
// hides only the errors that depend on it.
func TestIndependentErrorsAreReportedTogether(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	writeFile(t, dir, FileName, `unknown: 1
nats:
  enabled: true
  request-max-skew: 0s
remote-push:
  enabled: true
  timeout: 0s
`)
	err := loadError(t, "--ssh-enabled=perhaps", "--git-max-connections=many", "--ssh-client-allowed-hosts=a,b")
	wantAll(t, err,
		`unknown key "unknown"`,
		"nats.request-max-skew ("+filepath.Join(dir, FileName)+":4): must be greater than zero",
		"remote-push.timeout ("+filepath.Join(dir, FileName)+":7): must be greater than zero",
		`ssh.enabled (--ssh-enabled): want true or false, got "perhaps"`,
		`git.max-connections (--git-max-connections): want a whole number, got "many"`,
		"ssh.client-allowed-hosts (--ssh-client-allowed-hosts): want a JSON array",
	)

	// Whether these two are wrong depends on a value that is not known.
	err = loadError(t, "--nats-enabled=perhaps", "--remote-push-timeout=soon")
	wantNone(t, err, "nats.request-max-skew", "remote-push.timeout ("+dir)
	wantAll(t, err, "nats.enabled (--nats-enabled)", "remote-push.timeout (--remote-push-timeout)")

	// Nothing is known of the settings in a file that cannot be read.
	t.Setenv("GELATO_NATS_ENABLED", "true")
	writeFile(t, dir, FileName, "nats: [\n")
	err = loadError(t, "--nats-request-max-skew=0")
	wantAll(t, err, FileName+": yaml", "nats.request-max-skew (--nats-request-max-skew)")
	wantNone(t, loadError(t), "request-max-skew")
}

// TestEnvironIgnoresTheFile checks that a hook keeps the settings of the
// running server when the server's file is renamed or broken.
func TestEnvironIgnoresTheFile(t *testing.T) {
	for _, named := range []bool{true, false} {
		clearEnv(t)
		dir := t.TempDir()
		t.Setenv("GELATO_DATA_PATH", dir)
		file := writeFile(t, dir, FileName, "name: running\nssh:\n  client-allowed-hosts: [git.example]\n")
		var args []string
		if named {
			args = []string{"--config", file}
		}
		cfg := mustLoad(t, args...)
		setenv(t, cfg.Environ())

		if err := os.Rename(file, file+".old"); err != nil {
			t.Fatal(err)
		}
		hook := mustLoad(t)
		hook.Log.Path = ""
		sameSettings(t, hook, cfg)
		writeFile(t, dir, FileName, "broken: [\n")
		hook = mustLoad(t)
		hook.Log.Path = ""
		sameSettings(t, hook, cfg)
		// A remote push worker starts from the hook.
		if !slices.Contains(hook.Environ(), "GELATO_CONFIG="+os.DevNull) {
			t.Error("the hook does not pass the empty file on")
		}
	}
}

// TestLegacyValues checks the values that Gelato 0.2.0 read and the schema
// does not have.
func TestLegacyValues(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	writeFile(t, dir, "config.yaml", `log:
  format: ""
ssh:
  client_strict_host_key_checking: ""
  enabled: no
  idle_timeout: 0x5a
http:
  tls_key_path:
  tls_cert_path: # none
`)
	cfg, warnings, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.TLSKeyPath != "" || cfg.HTTP.TLSCertPath != "" {
		t.Errorf("got %+v", cfg.HTTP)
	}
	if cfg.Log.Format != "text" || cfg.SSH.ClientStrictHostKeyChecking != "accept-new" || cfg.SSH.Enabled || cfg.SSH.IdleTimeout != 90*time.Second {
		t.Errorf("got %+v %+v", cfg.Log, cfg.SSH)
	}
	wantAll(t, strings.Join(warnings, "\n"),
		`config.yaml:2: "" in log.format is deprecated; use text`,
		`config.yaml:4: "" in ssh.client-strict-host-key-checking is deprecated; use accept-new`,
		`config.yaml:5: "no" in ssh.enabled is deprecated; use false`,
		"config.yaml:6: a number of seconds in ssh.idle-timeout is deprecated; use 90s",
		`config.yaml:8: no value in http.tls-key-path is deprecated; use ""`,
		`config.yaml:9: no value in http.tls-cert-path is deprecated; use ""`,
	)

	t.Setenv("GELATO_LOG_FORMAT", "JSON")
	cfg, warnings, err = Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Log.Format != "json" {
		t.Errorf("log.format = %q", cfg.Log.Format)
	}
	wantAll(t, strings.Join(warnings, "\n"), `GELATO_LOG_FORMAT="JSON" is a deprecated way to write log.format; use json`)

	// An empty variable was ignored before, so it must not weaken the file.
	t.Setenv("GELATO_LOG_FORMAT", "")
	t.Setenv("GELATO_SSH_CLIENT_STRICT_HOST_KEY_CHECKING", "")
	wantAll(t, loadError(t, "--log-format=JSON"),
		"log.format (GELATO_LOG_FORMAT): want one of",
		"log.format (--log-format): want one of",
		"ssh.client-strict-host-key-checking (GELATO_SSH_CLIENT_STRICT_HOST_KEY_CHECKING): want one of",
	)
}

// TestNoColorVariable checks that NO_COLOR wins over every source when it is
// set, also to nothing.
func TestNoColorVariable(t *testing.T) {
	clearEnv(t)
	t.Setenv("GELATO_DATA_PATH", t.TempDir())
	t.Setenv("GELATO_NO_COLOR", "false")
	if mustLoad(t).NoColor {
		t.Error("no-color is true without NO_COLOR")
	}
	for _, text := range []string{"", "1", "0"} {
		t.Setenv("NO_COLOR", text)
		cfg := mustLoad(t, "--no-color=false")
		if !cfg.NoColor {
			t.Errorf("NO_COLOR=%q: no-color is false", text)
		}
		wantAll(t, show(t, cfg), "no-color: true # NO_COLOR\n")
	}
}

func show(t *testing.T, cfg *Config) string {
	t.Helper()
	var b bytes.Buffer
	if err := cfg.Show(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestShowPrintsTheValuesInEffect checks that the output holds what the
// server uses, and gives the same settings when it is read as a file.
func TestShowPrintsTheValuesInEffect(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	file := writeFile(t, dir, FileName, `http:
  public-url: https://example.test/
  tls-key-path: tls/key.pem
  cors:
    allowed-origins: []
ssh:
  idle-timeout: 90m
initial-admin-keys: [testdata/k1.pub, nonsense]
lfs:
  max-object-bytes: 0
`)
	cfg := mustLoad(t)
	out := show(t, cfg)
	wantAll(t, out,
		"  public-url: https://example.test # "+file+":2\n",
		"  tls-key-path: "+filepath.Join(dir, "tls/key.pem")+" # "+file+":3\n",
		"    allowed-origins: # "+file+":5\n      - https://example.test # http.public-url\n",
		"  key-path: "+filepath.Join(dir, "ssh/gelato_host_ed25519")+" # default\n",
		"  idle-timeout: 1h30m # "+file+":7\n",
		"initial-admin-keys: # "+file+":8\n  - "+keyA+"\n",
		"  max-object-bytes: 1073741824 # "+file+":10\n",
	)
	sameSettings(t, mustLoad(t, "--config", writeFile(t, dir, "shown.yml", out)), cfg)
}

// TestShowHidesOnlyCredentials checks that an @ outside the user information
// of a URL does not hide the URL.
func TestShowHidesOnlyCredentials(t *testing.T) {
	for _, text := range []string{
		"http://localhost:23232/@org",
		"http://localhost:23232/org?owner=a@b",
		"http://localhost:23232/org#a@b",
		"http://[::1]:23232/@org",
		"ssh://git@localhost:23231",
		"plain:text@host",
	} {
		if mayHoldPassword(text) {
			t.Errorf("%q is hidden", text)
		}
	}
	for _, text := range []string{
		"https://bot:s3cret@git.example",
		"https://bot:s3cret@git.example/@org",
		"https://:s3cret@git.example",
		"https://bot:s3cret/x@git.example",
		"https://bot:s3cret?x@git.example",
		"https://bot:s3cret%zz@git.example",
		"https://a.example,https://bot:s3cret@b.example",
		"see/https://bot:s3cret@git.example",
	} {
		if !mayHoldPassword(text) {
			t.Errorf("%q is shown", text)
		}
	}

	clearEnv(t)
	t.Setenv("GELATO_DATA_PATH", t.TempDir())
	t.Setenv("GELATO_NATS_URL", "nats://localhost:4222")
	wantAll(t, show(t, mustLoad(t, "--http-public-url=http://localhost:23232/@org")),
		"  public-url: http://localhost:23232/@org # --http-public-url\n",
		"    allowed-origins: # default\n      - http://localhost:23232\n",
		"  url: <redacted> # GELATO_NATS_URL\n",
	)
}

// TestSchemaKeywordsAreDocumented checks that the specification describes
// each keyword that the schema adds to JSON Schema, and no other.
func TestSchemaKeywordsAreDocumented(t *testing.T) {
	spec, err := os.ReadFile("../../docs/specifications/configuration.yml")
	if err != nil {
		t.Fatal(err)
	}
	keywords := func(pattern string, text []byte) []string {
		var found []string
		for _, m := range regexp.MustCompile(pattern).FindAllSubmatch(text, -1) {
			found = append(found, string(m[1]))
		}
		slices.Sort(found)
		return slices.Compact(found)
	}
	used := keywords(`"(x-[a-z-]+)":`, specifications.ConfigurationSchema)
	documented := keywords("(?m)^ *- `(x-[a-z-]+)`: ", spec)
	if len(used) == 0 || !slices.Equal(used, documented) {
		t.Errorf("the schema uses %q, and configuration.yml describes %q", used, documented)
	}
}

// TestExplicitEmptyFile checks that an empty path does not count as no path.
func TestExplicitEmptyFile(t *testing.T) {
	clearEnv(t)
	t.Setenv("GELATO_DATA_PATH", t.TempDir())
	const want = "want the path of the configuration file, got an empty value"
	for _, args := range [][]string{{"--config="}, {"--config", ""}, {"-c", ""}} {
		wantAll(t, loadError(t, args...), "--config: "+want)
	}
	t.Setenv("GELATO_CONFIG", "")
	wantAll(t, loadError(t), "GELATO_CONFIG: "+want)
	if got := mustLoad(t, "--config", "testdata/config.yml").Name; got != "Test server name" {
		t.Errorf("name = %q, want the one in the file that --config names", got)
	}
}
