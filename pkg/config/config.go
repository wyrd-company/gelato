package config

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/wyrd-company/gelato/pkg/sshutils"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"golang.org/x/crypto/ssh"
)

var binPath = "gelato"

const (
	// StrictHostKeyCheckingAcceptNew records an unknown host key on first
	// contact and refuses a changed one afterwards.
	StrictHostKeyCheckingAcceptNew = "accept-new"
	// StrictHostKeyCheckingYes refuses any host not already in known_hosts.
	StrictHostKeyCheckingYes = "yes"
)

const (
	// EnvPrefix starts the name of the environment variable of each setting.
	EnvPrefix = "GELATO_"

	// CompatEnvPrefix starts the deprecated name of the environment variable
	// of each setting. A GELATO_ variable wins over the SOFT_SERVE_ variable
	// with the same suffix.
	CompatEnvPrefix = "SOFT_SERVE_"
)

// SSHConfig is the configuration for the SSH server.
type SSHConfig struct {
	// Enabled turns the SSH server on or off.
	Enabled bool `yaml:"enabled"`

	// ListenAddr is the address on which the SSH server listens, as `host:port`.
	ListenAddr string `yaml:"listen-addr"`

	// PublicURL is the public URL of the SSH server, which Gelato shows in clone
	// commands and help.
	PublicURL string `yaml:"public-url"`

	// KeyPath is the path to the SSH server's private host key.
	KeyPath string `yaml:"key-path"`

	// ClientKeyPath is the path to the private key Gelato uses to authenticate
	// to SSH remotes.
	ClientKeyPath string `yaml:"client-key-path"`

	// ClientStrictHostKeyChecking is the `StrictHostKeyChecking` value the
	// server's ssh client uses when it imports from, syncs or pushes to an ssh
	// remote: `accept-new` (record a host key on first contact, refuse a changed
	// one) or `yes` (only hosts already in `known_hosts`).
	ClientStrictHostKeyChecking string `yaml:"client-strict-host-key-checking"`

	// ClientAllowedHosts lists the ssh hosts repositories may be imported from,
	// mirrored from or pushed to.
	ClientAllowedHosts []string `yaml:"client-allowed-hosts"`

	// MaxTimeout is the longest a connection may last.
	MaxTimeout time.Duration `yaml:"max-timeout"`

	// IdleTimeout is how long a connection may be idle before Gelato closes it.
	IdleTimeout time.Duration `yaml:"idle-timeout"`

	// allowedHosts is ClientAllowedHosts as parsed by Validate.
	allowedHosts ssrf.AllowedHosts
}

// AllowedHosts returns the parsed ClientAllowedHosts. It is empty until
// Validate has run.
func (c *SSHConfig) AllowedHosts() ssrf.AllowedHosts {
	return c.allowedHosts
}

// GitConfig is the Git daemon configuration for the server.
type GitConfig struct {
	// Enabled turns the Git daemon on or off.
	Enabled bool `yaml:"enabled"`

	// ListenAddr is the address on which the Git daemon listens, as `host:port`.
	ListenAddr string `yaml:"listen-addr"`

	// PublicURL is the public URL of the Git daemon, which Gelato shows in clone
	// commands.
	PublicURL string `yaml:"public-url"`

	// MaxTimeout is the longest a connection may last.
	MaxTimeout time.Duration `yaml:"max-timeout"`

	// IdleTimeout is how long a connection may be idle before Gelato closes it.
	IdleTimeout time.Duration `yaml:"idle-timeout"`

	// MaxConnections is the maximum number of concurrent connections.
	MaxConnections int `yaml:"max-connections"`
}

// CORSConfig is the CORS configuration for the server.
type CORSConfig struct {
	// AllowedHeaders are the request headers a cross-origin request may use.
	AllowedHeaders []string `yaml:"allowed-headers"`

	// AllowedOrigins are the origins that may make cross-origin requests.
	AllowedOrigins []string `yaml:"allowed-origins"`

	// AllowedMethods are the methods a cross-origin request may use.
	AllowedMethods []string `yaml:"allowed-methods"`
}

// HTTPConfig is the HTTP configuration for the server.
type HTTPConfig struct {
	// Enabled turns the HTTP server on or off.
	Enabled bool `yaml:"enabled"`

	// ListenAddr is the address on which the HTTP server listens, as
	// `host:port`.
	ListenAddr string `yaml:"listen-addr"`

	// TLSKeyPath is the path to the TLS private key.
	TLSKeyPath string `yaml:"tls-key-path"`

	// TLSCertPath is the path to the TLS certificate.
	TLSCertPath string `yaml:"tls-cert-path"`

	// PublicURL is the public URL of the HTTP server, which Gelato shows in
	// clone commands and uses for Git LFS, Go imports and access tokens.
	PublicURL string `yaml:"public-url"`

	// CORS is the cross-origin configuration for the HTTP server.
	CORS CORSConfig `yaml:"cors"`
}

// StatsConfig is the configuration for the stats server.
type StatsConfig struct {
	// Enabled turns the stats server, which serves Prometheus metrics at
	// `/metrics`, on or off.
	Enabled bool `yaml:"enabled"`

	// ListenAddr is the address on which the stats server listens, as
	// `host:port`.
	ListenAddr string `yaml:"listen-addr"`
}

// LogConfig is the logger configuration.
type LogConfig struct {
	// Format is the format of the logs: `json`, `logfmt` or `text`.
	Format string `yaml:"format"`

	// TimeFormat is the format of each log entry's time, as a Go time layout
	// such as `2006-01-02 15:04:05`.
	TimeFormat string `yaml:"time-format"`

	// Path is the file Gelato appends its logs to, creating any missing parent
	// directories.
	Path string `yaml:"path"`
}

// DBConfig is the database connection configuration.
type DBConfig struct {
	// Driver is the database driver: `sqlite` or `postgres`.
	Driver string `yaml:"driver"`

	// DataSource is the database data source name: a file path with options for
	// SQLite, or a connection string for PostgreSQL.
	DataSource string `yaml:"data-source"`
}

// LFSConfig is the configuration for Git LFS.
type LFSConfig struct {
	// Enabled turns Git LFS on or off.
	Enabled bool `yaml:"enabled"`

	// SSHEnabled turns the Git LFS SSH transfer protocol on or off.
	SSHEnabled bool `yaml:"ssh-enabled"`

	// MaxObjectBytes is the largest Git LFS object, in bytes, an upload over
	// HTTP or SSH may store.
	MaxObjectBytes int64 `yaml:"max-object-bytes"`
}

// ObjectLimit returns the largest LFS object, in bytes, an upload may store:
// MaxObjectBytes, or DefaultLFSMaxObjectBytes when it is not above zero.
func (c LFSConfig) ObjectLimit() int64 {
	if c.MaxObjectBytes > 0 {
		return c.MaxObjectBytes
	}
	return DefaultLFSMaxObjectBytes
}

const (
	// DefaultLFSMaxObjectBytes is the default lfs.max-object-bytes: 1 GiB.
	DefaultLFSMaxObjectBytes int64 = 1 << 30
	// MaxPostgresLFSObjectBytes is the largest object size the postgres
	// database records.
	MaxPostgresLFSObjectBytes int64 = math.MaxInt32
)

// JobsConfig is the configuration for cron jobs.
type JobsConfig struct {
	// MirrorPull is the schedule of mirror pulls, as a cron expression such as
	// `*/10 * * * *` or a descriptor such as `@every 10m`.
	MirrorPull string `yaml:"mirror-pull"`
}

// OpenBaoConfig configures OpenBao SSH CA trust.
type OpenBaoConfig struct {
	// Enabled requires OpenBao-signed SSH certificates for SSH and NATS admin
	// authentication.
	Enabled bool `yaml:"enabled"`

	// PublicKeyURL is the full URL of the OpenBao SSH CA public key endpoint.
	PublicKeyURL string `yaml:"public-key-url"`

	// AdditionalPublicKeyURLs lists more OpenBao SSH CA public key endpoints,
	// such as `https://openbao:8200/v1/ssh/issuer/<issuer>/public_key`, whose
	// keys Gelato trusts alongside the key at `openbao.public-key-url`.
	AdditionalPublicKeyURLs []string `yaml:"additional-public-key-urls"`

	// AllowInsecureHTTP permits an `http` URL in `openbao.public-key-url` and
	// `openbao.additional-public-key-urls`.
	AllowInsecureHTTP bool `yaml:"allow-insecure-http"`

	// CACertPath is a PEM file of the certificate authorities Gelato trusts for
	// the TLS certificate of the OpenBao server, in place of the system's.
	CACertPath string `yaml:"ca-cert-path"`

	// PollInterval is how often Gelato fetches the CA public key again.
	PollInterval time.Duration `yaml:"poll-interval"`

	// RequestTimeout is the timeout of each request to OpenBao.
	RequestTimeout time.Duration `yaml:"request-timeout"`
}

// NATSConfig configures the NATS admin interface and event publishing.
type NATSConfig struct {
	// Enabled turns on NATS admin commands and repository events.
	Enabled bool `yaml:"enabled"`

	// URL is the URL of the NATS server.
	URL string `yaml:"url"`

	// Creds says where Gelato reads its NATS credentials.
	Creds NATSCredsConfig `yaml:"creds"`

	// SubjectPrefix is the first part of every subject on which Gelato receives
	// admin commands and publishes repository events.
	SubjectPrefix string `yaml:"subject-prefix"`

	// AdminQueue is the NATS queue group in which Gelato servers receive admin
	// commands, so that one server handles each command.
	AdminQueue string `yaml:"admin-queue"`

	// RequestMaxSkew is how far an admin command's timestamp may be from the
	// server's clock, in either direction.
	RequestMaxSkew time.Duration `yaml:"request-max-skew"`
}

// NATSCredsConfig says where to read the content of a NATS .creds file. At
// most one of File and Vault is set.
type NATSCredsConfig struct {
	// File is the path to a NATS `.creds` file.
	File string `yaml:"file"`

	// Vault names the OpenBao secret that holds the content of the file. It is
	// set when its Address is.
	Vault VaultConfig `yaml:"vault"`
}

// VaultConfig names a value in an OpenBao or Vault KV version 2 engine.
type VaultConfig struct {
	// Address is the `https`, `http` or `unix` URL of the server or agent.
	Address string `yaml:"address"`

	// Mount is the path where the KV version 2 engine is mounted.
	Mount string `yaml:"mount"`

	// Path is the path of the secret in the engine.
	Path string `yaml:"path"`

	// Key is the key in the secret that holds the value.
	Key string `yaml:"key"`

	// Auth says how Gelato signs in.
	Auth VaultAuthConfig `yaml:"auth"`
}

// VaultAuthConfig says how to sign in to OpenBao. With nothing set, requests
// carry no token.
type VaultAuthConfig struct {
	// Token signs in with a token.
	Token VaultTokenConfig `yaml:"token"`
}

// VaultTokenConfig says where to read an OpenBao token.
type VaultTokenConfig struct {
	// File is the path to a file that holds the token.
	File string `yaml:"file"`
}

// RemotePushConfig configures automatic pushes back to imported repository remotes.
type RemotePushConfig struct {
	// Enabled pushes each ref update to an imported repository back to the
	// repository's first remote: Gelato pushes the updated ref, or deletes it
	// there, and forces the push for a mirror.
	Enabled bool `yaml:"enabled"`

	// Timeout is the longest each remote push may take, from checking the remote
	// through waiting for a running mirror sync of the repository to the push
	// itself.
	Timeout time.Duration `yaml:"timeout"`
}

// DefaultRemoteFetchTimeout is the default remote-fetch.timeout.
const DefaultRemoteFetchTimeout = 10 * time.Minute

// DefaultOpenBaoRequestTimeout is the timeout of each request to OpenBao
// when `openbao.request-timeout` is 0.
const DefaultOpenBaoRequestTimeout = 5 * time.Second

// RemoteFetchConfig configures how Gelato fetches from other Git servers for
// repository imports and mirror syncs.
type RemoteFetchConfig struct {
	// Timeout is the longest a repository import, or a mirror sync of one
	// repository, may take, from checking the remotes, hostname lookups
	// included, to fetching Git LFS objects.
	Timeout time.Duration `yaml:"timeout"`
}

// Limit returns the longest an import or a mirror sync of one repository
// may take: Timeout, or DefaultRemoteFetchTimeout when it is not above zero.
func (c RemoteFetchConfig) Limit() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultRemoteFetchTimeout
}

// Config is the configuration for Gelato. The JSON Schema in
// docs/specifications describes each setting in full; a test holds its keys,
// types and defaults to this struct.
type Config struct {
	// Name is the name of the server, which its interfaces show.
	Name string `yaml:"name"`

	// SSH is the configuration for the SSH server.
	SSH SSHConfig `yaml:"ssh"`

	// Git is the configuration for the Git daemon.
	Git GitConfig `yaml:"git"`

	// HTTP is the configuration for the HTTP server.
	HTTP HTTPConfig `yaml:"http"`

	// Stats is the configuration for the stats server.
	Stats StatsConfig `yaml:"stats"`

	// Log is the logger configuration.
	Log LogConfig `yaml:"log"`

	// DB is the database configuration.
	DB DBConfig `yaml:"db"`

	// LFS is the configuration for Git LFS.
	LFS LFSConfig `yaml:"lfs"`

	// Jobs is the configuration for scheduled jobs.
	Jobs JobsConfig `yaml:"jobs"`

	// OpenBao configures SSH certificate trust.
	OpenBao OpenBaoConfig `yaml:"openbao"`

	// NATS configures admin requests and event publishing.
	NATS NATSConfig `yaml:"nats"`

	// RemotePush configures push-on-update behavior for imported repositories.
	RemotePush RemotePushConfig `yaml:"remote-push"`

	// RemoteFetch configures fetches from other Git servers for imports and
	// mirror syncs.
	RemoteFetch RemoteFetchConfig `yaml:"remote-fetch"`

	// InitialAdminKeys are the public keys of the server's administrators.
	InitialAdminKeys []string `yaml:"initial-admin-keys"`

	// DataPath is the directory where Gelato stores its data.
	DataPath string `yaml:"data-path"`

	// Debug turns on debug logging.
	Debug bool `yaml:"debug"`

	// Verbose adds verbose debug output while Debug is true.
	Verbose bool `yaml:"verbose"`

	// NoColor turns off colour in the terminal interface that the SSH server
	// serves.
	NoColor bool `yaml:"no-color"`

	// file is the configuration file Load read, or "" when there was none.
	file string

	// set holds the values Load read, by key, as their sources gave them.
	set map[string]value

	// addedOrigin is true when validate put the origin of http.public-url
	// in front of http.cors.allowed-origins.
	addedOrigin bool
}

// Environ returns the environment that hands this configuration to a Git hook
// process. It holds every setting and names an empty configuration file, so
// a file that changes, moves or breaks while the server runs has no effect
// until the server restarts. A hook logs to a file of its own unless log.path
// names one, because its standard error goes to whoever pushed.
func (c *Config) Environ() []string {
	envs := []string{
		fmt.Sprintf("SOFT_SERVE_BIN_PATH=%s", binPath),
	}
	if c == nil {
		return envs
	}

	envs = append(envs, envConfig+"="+os.DevNull)
	hook := *c
	if hook.Log.Path == "" {
		hook.Log.Path = filepath.Join(c.DataPath, "log", "hooks.log")
	}
	v := reflect.ValueOf(hook)
	for _, s := range settings {
		envs = append(envs, s.EnvVar()+"="+formatText(v.FieldByIndex(s.index).Interface()))
	}
	return envs
}

// IsDebug returns true if the server is running in debug mode.
func (c *Config) IsDebug() bool {
	return c != nil && c.Debug
}

// IsVerbose returns true if the server is running in verbose mode.
// Verbose mode is only enabled if debug mode is enabled.
func (c *Config) IsVerbose() bool {
	return c.IsDebug() && c.Verbose
}

// DefaultDataPath returns the path to the data directory.
// It uses GELATO_DATA_PATH or the deprecated SOFT_SERVE_DATA_PATH environment
// variable if set, otherwise it uses "data".
func DefaultDataPath() string {
	for _, name := range []string{EnvPrefix + "DATA_PATH", CompatEnvPrefix + "DATA_PATH"} {
		if dp := os.Getenv(name); dp != "" {
			return dp
		}
	}
	return "data"
}

// DefaultConfig returns the default Config. All the path values are relative
// to the data directory.
// Use Validate() to validate the config and ensure absolute paths.
func DefaultConfig() *Config {
	return &Config{
		Name:     "Gelato",
		DataPath: DefaultDataPath(),
		SSH: SSHConfig{
			Enabled:                     true,
			ListenAddr:                  ":23231",
			PublicURL:                   "ssh://localhost:23231",
			KeyPath:                     filepath.Join("ssh", "gelato_host_ed25519"),
			ClientKeyPath:               filepath.Join("ssh", "gelato_client_ed25519"),
			ClientStrictHostKeyChecking: StrictHostKeyCheckingAcceptNew,
			MaxTimeout:                  0,
			IdleTimeout:                 10 * time.Minute,
		},
		Git: GitConfig{
			Enabled:        true,
			ListenAddr:     ":9418",
			PublicURL:      "git://localhost",
			MaxTimeout:     0,
			IdleTimeout:    3 * time.Second,
			MaxConnections: 32,
		},
		HTTP: HTTPConfig{
			Enabled:    true,
			ListenAddr: ":23232",
			PublicURL:  "http://localhost:23232",
			CORS: CORSConfig{
				AllowedHeaders: []string{"Accept", "Accept-Language", "Content-Language", "Content-Type", "Origin", "X-Requested-With", "User-Agent", "Authorization", "Access-Control-Request-Method", "Access-Control-Allow-Origin"},
				AllowedMethods: []string{"GET", "HEAD", "POST", "PUT", "OPTIONS"},
				AllowedOrigins: []string{"http://localhost:23232"},
			},
		},
		Stats: StatsConfig{
			Enabled:    true,
			ListenAddr: "localhost:23233",
		},
		Log: LogConfig{
			Format:     "text",
			TimeFormat: time.DateTime,
		},
		DB: DBConfig{
			Driver: "sqlite",
			DataSource: "gelato.db" +
				"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		LFS: LFSConfig{
			Enabled:        true,
			SSHEnabled:     false,
			MaxObjectBytes: DefaultLFSMaxObjectBytes,
		},
		Jobs: JobsConfig{
			MirrorPull: "@every 10m",
		},
		OpenBao: OpenBaoConfig{
			Enabled:        false,
			PublicKeyURL:   "https://openbao:8200/v1/ssh/public_key",
			PollInterval:   time.Minute,
			RequestTimeout: DefaultOpenBaoRequestTimeout,
		},
		NATS: NATSConfig{
			Enabled:        false,
			URL:            "nats://localhost:4222",
			Creds:          NATSCredsConfig{Vault: VaultConfig{Mount: "secret", Key: "creds"}},
			SubjectPrefix:  "gelato",
			AdminQueue:     "gelato-admin",
			RequestMaxSkew: 5 * time.Minute,
		},
		RemotePush: RemotePushConfig{
			Enabled: false,
			Timeout: 5 * time.Minute,
		},
		RemoteFetch: RemoteFetchConfig{
			Timeout: DefaultRemoteFetchTimeout,
		},
	}
}

// ValidateOpenBaoURL checks that raw is an absolute https URL of an OpenBao
// endpoint, or an http one when allowInsecureHTTP is true, with a hostname
// and no user information.
func ValidateOpenBaoURL(raw string, allowInsecureHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		// The parse error repeats the URL, which may hold a password.
		return fmt.Errorf("not a valid URL")
	}
	// Redacted hides a password, should the URL hold one.
	name := u.Redacted()
	if u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("%q must be an absolute URL", name)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("%q must name a host", name)
	}
	if !validPort(u) {
		return fmt.Errorf("%q names a port that is not between 1 and 65535", name)
	}
	if u.User != nil {
		return fmt.Errorf("%q must not contain user information", name)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowInsecureHTTP {
			return fmt.Errorf("%q must use https unless openbao.allow-insecure-http is true", name)
		}
	default:
		return fmt.Errorf("%q must use https", name)
	}
	return nil
}

// problem is a setting with a wrong value.
type problem struct {
	key string
	err error

	// needs lists the other settings that make the value wrong.
	needs []string
}

func (p problem) Error() string {
	return p.key + ": " + p.err.Error()
}

// resolve returns path with a leading ~/ expanded, and resolved against the
// data path when it is relative. It leaves an empty path empty.
func (c *Config) resolve(path string) (string, error) {
	path, err := expandHome(path)
	if err != nil || path == "" || filepath.IsAbs(path) {
		return path, err
	}
	return filepath.Join(c.DataPath, path), nil
}

// expandHome replaces a leading ~/ in path with the user's home directory. It
// returns path as it is, with an error, when that directory is not known.
func expandHome(path string) (string, error) {
	rest, ok := strings.CutPrefix(path, "~/")
	if !ok {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path, fmt.Errorf("starts with ~/, but the home directory is not known: %w", err)
	}
	return filepath.Join(home, rest), nil
}

// Validate validates the configuration and reports every problem it finds.
// It updates the configuration with absolute paths.
func (c *Config) Validate() error {
	var errs []error
	for _, p := range c.validate() {
		errs = append(errs, p)
	}
	return errors.Join(errs...)
}

func (c *Config) validate() []problem {
	var problems []problem
	check := func(key string, err error, needs ...string) {
		if err != nil {
			problems = append(problems, problem{key, err, needs})
		}
	}
	fail := func(key, message string, needs ...string) {
		check(key, errors.New(message), needs...)
	}

	check("data-path", checkDataPath(c.DataPath))

	// Use absolute paths
	dp, err := expandHome(c.DataPath)
	if err == nil {
		dp, err = filepath.Abs(dp)
	}
	check("data-path", err)
	c.DataPath = dp

	c.SSH.PublicURL = strings.TrimSuffix(c.SSH.PublicURL, "/")
	c.HTTP.PublicURL = strings.TrimSuffix(c.HTTP.PublicURL, "/")

	resolve := func(key string, path *string, needs ...string) {
		resolved, err := c.resolve(*path)
		check(key, err, needs...)
		*path = resolved
	}
	resolve("ssh.key-path", &c.SSH.KeyPath)
	resolve("ssh.client-key-path", &c.SSH.ClientKeyPath)
	resolve("http.tls-key-path", &c.HTTP.TLSKeyPath)
	resolve("http.tls-cert-path", &c.HTTP.TLSCertPath)
	resolve("openbao.ca-cert-path", &c.OpenBao.CACertPath)
	resolve("log.path", &c.Log.Path)
	resolve("nats.creds.file", &c.NATS.Creds.File)
	resolve("nats.creds.vault.auth.token.file", &c.NATS.Creds.Vault.Auth.Token.File)
	if socket, ok := strings.CutPrefix(c.NATS.Creds.Vault.Address, unixScheme); ok {
		resolve("nats.creds.vault.address", &socket)
		c.NATS.Creds.Vault.Address = unixScheme + socket
	}
	check("db.data-source", CheckDataSource(c.DB.Driver, c.DB.DataSource), "db.driver")
	if strings.HasPrefix(c.DB.Driver, "sqlite") {
		resolve("db.data-source", &c.DB.DataSource, "db.driver")
	}

	switch c.SSH.ClientStrictHostKeyChecking {
	case "":
		c.SSH.ClientStrictHostKeyChecking = StrictHostKeyCheckingAcceptNew
	case StrictHostKeyCheckingAcceptNew, StrictHostKeyCheckingYes:
	default:
		// "no" and "off" would accept any host key, so the client key would
		// authenticate to whichever host answers; "ask" needs a terminal.
		check("ssh.client-strict-host-key-checking", fmt.Errorf("%q is not %q or %q",
			c.SSH.ClientStrictHostKeyChecking, StrictHostKeyCheckingAcceptNew, StrictHostKeyCheckingYes))
	}

	// Drop blank entries, then parse the list once, so a mistake is reported
	// now rather than at the first import.
	c.SSH.ClientAllowedHosts = slices.DeleteFunc(slices.Clone(c.SSH.ClientAllowedHosts), func(s string) bool {
		return strings.TrimSpace(s) == ""
	})
	allowed, err := ssrf.ParseAllowedHosts(c.SSH.ClientAllowedHosts)
	check("ssh.client-allowed-hosts", err)
	c.SSH.allowedHosts = allowed

	c.OpenBao.PublicKeyURL = strings.TrimSpace(c.OpenBao.PublicKeyURL)
	for i, u := range c.OpenBao.AdditionalPublicKeyURLs {
		c.OpenBao.AdditionalPublicKeyURLs[i] = strings.TrimSpace(u)
	}
	// Zero means the default; a request to OpenBao must not hang forever.
	if c.OpenBao.RequestTimeout == 0 {
		c.OpenBao.RequestTimeout = DefaultOpenBaoRequestTimeout
	}
	if c.OpenBao.Enabled {
		if c.OpenBao.PublicKeyURL == "" {
			fail("openbao.public-key-url", "is required when openbao.enabled is true", "openbao.enabled")
		} else {
			check("openbao.public-key-url", ValidateOpenBaoURL(c.OpenBao.PublicKeyURL, c.OpenBao.AllowInsecureHTTP), "openbao.enabled", "openbao.allow-insecure-http")
		}
		for i, u := range c.OpenBao.AdditionalPublicKeyURLs {
			// A blank entry is a mistake, not a way to empty the list; [] is.
			if u == "" {
				check("openbao.additional-public-key-urls", fmt.Errorf("entry %d is blank", i), "openbao.enabled")
			} else {
				check("openbao.additional-public-key-urls", ValidateOpenBaoURL(u, c.OpenBao.AllowInsecureHTTP), "openbao.enabled", "openbao.allow-insecure-http")
			}
		}
		if c.OpenBao.RequestTimeout < 0 {
			fail("openbao.request-timeout", "must be greater than zero", "openbao.enabled")
		}
	}
	check("jobs.mirror-pull", checkSchedule(c.Jobs.MirrorPull))
	check("nats.url", checkNATSURL(c.NATS.URL))
	check("nats.creds.vault.address", checkVaultAddress(c.NATS.Creds.Vault.Address, c.OpenBao.AllowInsecureHTTP), "openbao.allow-insecure-http")
	if c.NATS.Enabled && c.NATS.RequestMaxSkew <= 0 {
		fail("nats.request-max-skew", "must be greater than zero when nats.enabled is true", "nats.enabled")
	}
	// Zero means the default.
	if c.LFS.MaxObjectBytes == 0 {
		c.LFS.MaxObjectBytes = DefaultLFSMaxObjectBytes
	}
	if c.LFS.MaxObjectBytes < 0 {
		fail("lfs.max-object-bytes", "must be greater than zero")
	}
	if strings.HasPrefix(c.DB.Driver, "postgres") && c.LFS.MaxObjectBytes > MaxPostgresLFSObjectBytes {
		check("lfs.max-object-bytes", fmt.Errorf("must be at most %d with the postgres driver", MaxPostgresLFSObjectBytes), "db.driver")
	}
	if c.RemotePush.Enabled && c.RemotePush.Timeout <= 0 {
		fail("remote-push.timeout", "must be greater than zero when remote-push.enabled is true", "remote-push.enabled")
	}
	// Zero means the default; imports and mirror syncs always have a time
	// limit.
	if c.RemoteFetch.Timeout == 0 {
		c.RemoteFetch.Timeout = DefaultRemoteFetchTimeout
	}
	if c.RemoteFetch.Timeout < 0 {
		fail("remote-fetch.timeout", "must be greater than zero")
	}

	// Validate keys
	for i, key := range c.InitialAdminKeys {
		if _, err := expandHome(key); err != nil {
			check("initial-admin-keys", fmt.Errorf("item %d %w", i, err))
		}
	}
	pks := make([]string, 0)
	for _, key := range parseAuthKeys(c.InitialAdminKeys) {
		ak := sshutils.MarshalAuthorizedKey(key)
		pks = append(pks, ak)
	}

	c.InitialAdminKeys = pks

	if origin := publicOrigin(c.HTTP.PublicURL); !slices.Contains(c.HTTP.CORS.AllowedOrigins, origin) {
		c.HTTP.CORS.AllowedOrigins = append([]string{origin}, c.HTTP.CORS.AllowedOrigins...)
		c.addedOrigin = true
	}

	return problems
}

// parseAuthKeys parses authorized keys from either file paths or string authorized_keys.
func parseAuthKeys(aks []string) []ssh.PublicKey {
	exist := make(map[string]struct{}, 0)
	pks := make([]ssh.PublicKey, 0)
	for _, key := range aks {
		if path, err := expandHome(key); err == nil {
			if bts, err := os.ReadFile(path); err == nil {
				// key is a file
				key = strings.TrimSpace(string(bts))
			}
		}

		if pk, _, err := sshutils.ParseAuthorizedKey(key); err == nil {
			if _, ok := exist[key]; !ok {
				pks = append(pks, pk)
				exist[key] = struct{}{}
			}
		}
	}
	return pks
}

// AdminKeys returns the server admin keys.
func (c *Config) AdminKeys() []ssh.PublicKey {
	return parseAuthKeys(c.InitialAdminKeys)
}

func init() {
	if ex, err := os.Executable(); err == nil {
		binPath = filepath.ToSlash(ex)
	}
}
