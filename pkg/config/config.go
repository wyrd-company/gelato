package config

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/wyrd-company/gelato/pkg/sshutils"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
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
	// EnvPrefix starts the name of each Gelato environment variable.
	EnvPrefix = "GELATO_"

	// CompatEnvPrefix starts the name of each environment variable Gelato
	// reads for compatibility with Soft Serve. A GELATO_ variable wins over
	// the SOFT_SERVE_ variable with the same suffix.
	CompatEnvPrefix = "SOFT_SERVE_"
)

// EnvVar is an environment variable that Gelato reads outside the
// configuration file, named without its GELATO_ or SOFT_SERVE_ prefix.
type EnvVar string

const (
	// EnvConfigLocation is the path of the configuration file to read. When no
	// file exists at that path, Gelato reads `config.yaml` in the data path.
	EnvConfigLocation EnvVar = "CONFIG_LOCATION"

	// EnvDebug turns on debug logging when set to true.
	EnvDebug EnvVar = "DEBUG"

	// EnvVerbose adds verbose debug output when set to true. It applies only
	// while debug logging is on.
	EnvVerbose EnvVar = "VERBOSE"

	// EnvNoColor turns off colour in the terminal interface that the SSH
	// server serves, when set to true.
	EnvNoColor EnvVar = "NO_COLOR"
)

// Getenv returns the value of the GELATO_ variable for v, or else of its
// SOFT_SERVE_ variable. It returns "" when neither is set or both are empty.
func Getenv(v EnvVar) string {
	return firstEnv(EnvPrefix+string(v), CompatEnvPrefix+string(v))
}

// SSHConfig is the configuration for the SSH server.
type SSHConfig struct {
	// Enabled turns the SSH server on or off.
	Enabled bool `env:"ENABLED" yaml:"enabled"`

	// ListenAddr is the address on which the SSH server listens, as
	// `host:port`.
	ListenAddr string `env:"LISTEN_ADDR" yaml:"listen_addr"`

	// PublicURL is the public URL of the SSH server, which Gelato shows in
	// clone commands and help.
	PublicURL string `env:"PUBLIC_URL" yaml:"public_url"`

	// KeyPath is the path to the SSH server's private host key. Gelato
	// creates the key when the file does not exist. A relative path is
	// resolved against the data path.
	KeyPath string `env:"KEY_PATH" yaml:"key_path"`

	// ClientKeyPath is the path to the private key Gelato uses to
	// authenticate to SSH remotes. Gelato creates the key when the file does
	// not exist. A relative path is resolved against the data path.
	ClientKeyPath string `env:"CLIENT_KEY_PATH" yaml:"client_key_path"`

	// ClientStrictHostKeyChecking is the `StrictHostKeyChecking` value the
	// server's ssh client uses when it imports from, syncs or pushes to an
	// ssh remote: `accept-new` (record a host key on first contact, refuse a
	// changed one) or `yes` (only hosts already in `known_hosts`).
	ClientStrictHostKeyChecking string `env:"CLIENT_STRICT_HOST_KEY_CHECKING" yaml:"client_strict_host_key_checking"`

	// ClientAllowedHosts lists the ssh hosts repositories may be imported
	// from, mirrored from or pushed to. The server's client key is presented
	// to each of them. Entries are hostnames, IP addresses or CIDR ranges,
	// each with an optional port. A hostname entry allows remotes that name
	// that host; an address or CIDR entry allows only remotes written as an
	// IP address inside it. When the list is set, it applies to everyone,
	// server admins included.
	//
	// When the list is empty, only a server admin may import from an ssh
	// remote. Mirror syncs and remote pushes then use a repository's stored
	// ssh remotes with its owner's current access: they run when the owner
	// is a server admin, and when the repository has no owning user, as a
	// repository created by a user signed in with a certificate has. Other
	// repositories' syncs and pushes to ssh remotes are skipped.
	ClientAllowedHosts []string `env:"CLIENT_ALLOWED_HOSTS" yaml:"client_allowed_hosts"`

	// MaxTimeout is the maximum number of seconds a connection may last. 0
	// means no limit.
	MaxTimeout int `env:"MAX_TIMEOUT" yaml:"max_timeout"`

	// IdleTimeout is the number of seconds a connection may be idle before
	// Gelato closes it. 0 means no limit.
	IdleTimeout int `env:"IDLE_TIMEOUT" yaml:"idle_timeout"`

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
	Enabled bool `env:"ENABLED" yaml:"enabled"`

	// ListenAddr is the address on which the Git daemon listens, as
	// `host:port`.
	ListenAddr string `env:"LISTEN_ADDR" yaml:"listen_addr"`

	// PublicURL is the public URL of the Git daemon, which Gelato shows in
	// clone commands.
	PublicURL string `env:"PUBLIC_URL" yaml:"public_url"`

	// MaxTimeout is the maximum number of seconds a connection may last. 0
	// means no limit.
	MaxTimeout int `env:"MAX_TIMEOUT" yaml:"max_timeout"`

	// IdleTimeout is the number of seconds a connection may be idle before
	// Gelato closes it.
	IdleTimeout int `env:"IDLE_TIMEOUT" yaml:"idle_timeout"`

	// MaxConnections is the maximum number of concurrent connections.
	MaxConnections int `env:"MAX_CONNECTIONS" yaml:"max_connections"`
}

// CORSConfig is the CORS configuration for the server.
type CORSConfig struct {
	// AllowedHeaders are the request headers a cross-origin request may use.
	AllowedHeaders []string `env:"ALLOWED_HEADERS" yaml:"allowed_headers"`

	// AllowedOrigins are the origins that may make cross-origin requests.
	// Gelato always allows `http.public_url` as well.
	AllowedOrigins []string `env:"ALLOWED_ORIGINS" yaml:"allowed_origins"`

	// AllowedMethods are the methods a cross-origin request may use.
	AllowedMethods []string `env:"ALLOWED_METHODS" yaml:"allowed_methods"`
}

// HTTPConfig is the HTTP configuration for the server.
type HTTPConfig struct {
	// Enabled turns the HTTP server on or off.
	Enabled bool `env:"ENABLED" yaml:"enabled"`

	// ListenAddr is the address on which the HTTP server listens, as
	// `host:port`.
	ListenAddr string `env:"LISTEN_ADDR" yaml:"listen_addr"`

	// TLSKeyPath is the path to the TLS private key. The HTTP server serves
	// TLS when this and `http.tls_cert_path` are set. A relative path is
	// resolved against the data path.
	TLSKeyPath string `env:"TLS_KEY_PATH" yaml:"tls_key_path"`

	// TLSCertPath is the path to the TLS certificate. A relative path is
	// resolved against the data path.
	TLSCertPath string `env:"TLS_CERT_PATH" yaml:"tls_cert_path"`

	// PublicURL is the public URL of the HTTP server, which Gelato shows in
	// clone commands and uses for Git LFS, Go imports and access tokens. Use
	// `https://` when the server is behind TLS.
	PublicURL string `env:"PUBLIC_URL" yaml:"public_url"`

	// CORS is the cross-origin configuration for the HTTP server.
	CORS CORSConfig `envPrefix:"CORS_" yaml:"cors"`
}

// StatsConfig is the configuration for the stats server.
type StatsConfig struct {
	// Enabled turns the stats server, which serves Prometheus metrics at
	// `/metrics`, on or off.
	Enabled bool `env:"ENABLED" yaml:"enabled"`

	// ListenAddr is the address on which the stats server listens, as
	// `host:port`.
	ListenAddr string `env:"LISTEN_ADDR" yaml:"listen_addr"`
}

// LogConfig is the logger configuration.
type LogConfig struct {
	// Format is the format of the logs: `json`, `logfmt` or `text`.
	Format string `env:"FORMAT" yaml:"format"`

	// TimeFormat is the format of each log entry's time, as a Go time layout
	// such as `2006-01-02 15:04:05`.
	TimeFormat string `env:"TIME_FORMAT" yaml:"time_format"`

	// Path is the file Gelato appends its logs to, creating any missing
	// parent directories. When it is empty, Gelato writes its logs to
	// standard error.
	Path string `env:"PATH" yaml:"path"`
}

// DBConfig is the database connection configuration.
type DBConfig struct {
	// Driver is the database driver: `sqlite` or `postgres`.
	Driver string `env:"DRIVER" yaml:"driver"`

	// DataSource is the database data source name: a file path with options
	// for SQLite, or a connection string for PostgreSQL. A relative SQLite
	// path is resolved against the data path. Keep foreign keys turned on for
	// SQLite. SQLite write transactions acquire the write lock at the start
	// and use the configured busy timeout. Gelato treats an unset or deferred
	// SQLite transaction lock mode as immediate.
	DataSource string `env:"DATA_SOURCE" yaml:"data_source"`
}

// LFSConfig is the configuration for Git LFS.
type LFSConfig struct {
	// Enabled turns Git LFS on or off.
	Enabled bool `env:"ENABLED" yaml:"enabled"`

	// SSHEnabled turns the Git LFS SSH transfer protocol on or off. It
	// applies only while `lfs.enabled` is true.
	SSHEnabled bool `env:"SSH_ENABLED" yaml:"ssh_enabled"`

	// MaxObjectBytes is the largest Git LFS object, in bytes, an upload over
	// HTTP or SSH may store. A larger upload is refused, but an object already
	// stored is still acknowledged. Imports and mirror syncs are not limited
	// by it. `0` means the default, 1073741824 (1 GiB). With the `postgres`
	// driver it can be at most 2147483647.
	MaxObjectBytes int64 `env:"MAX_OBJECT_BYTES" yaml:"max_object_bytes"`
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
	// DefaultLFSMaxObjectBytes is the default lfs.max_object_bytes: 1 GiB.
	DefaultLFSMaxObjectBytes int64 = 1 << 30
	// MaxPostgresLFSObjectBytes is the largest object size the postgres
	// database records.
	MaxPostgresLFSObjectBytes int64 = math.MaxInt32
)

// JobsConfig is the configuration for cron jobs.
type JobsConfig struct {
	// MirrorPull is the schedule of mirror pulls, as a cron expression such
	// as `*/10 * * * *` or a descriptor such as `@every 10m`.
	MirrorPull string `env:"MIRROR_PULL" yaml:"mirror_pull"`
}

// JSONList is a list of strings whose environment variable holds a JSON
// array, such as `["a","b"]`, so an item may contain any character. `[]` is
// an empty list. In a configuration file it is a YAML sequence.
type JSONList []string

// UnmarshalText reads a JSON array of strings. It refuses null, as the
// whole value or as an item, so a mistake cannot silently empty the list.
func (l *JSONList) UnmarshalText(text []byte) error {
	const want = `want a JSON array of strings, such as ["a","b"]`
	var items *[]*string
	if err := json.Unmarshal(text, &items); err != nil {
		return fmt.Errorf("%s: %w", want, err)
	}
	if items == nil {
		return fmt.Errorf("%s, not null; [] is an empty list", want)
	}
	list := make([]string, len(*items))
	for i, item := range *items {
		if item == nil {
			return fmt.Errorf("%s: item %d is null", want, i)
		}
		list[i] = *item
	}
	*l = list
	return nil
}

// String returns the list as a JSON array.
func (l JSONList) String() string {
	if l == nil {
		return "[]"
	}
	b, _ := json.Marshal([]string(l)) //nolint:errchkjson // strings always marshal
	return string(b)
}

// OpenBaoConfig configures OpenBao SSH CA trust.
type OpenBaoConfig struct {
	// Enabled requires OpenBao-signed SSH certificates for SSH and NATS admin
	// authentication. While it is true, Gelato refuses plain SSH public keys
	// and keyboard-interactive login, and the SSH commands that manage users,
	// keys and tokens are not available.
	Enabled bool `env:"ENABLED" yaml:"enabled"`

	// PublicKeyURL is the full URL of the OpenBao SSH CA public key endpoint.
	// It is required while `openbao.enabled` is true, and must use `https`
	// unless `openbao.allow_insecure_http` is true.
	PublicKeyURL string `env:"PUBLIC_KEY_URL" yaml:"public_key_url"`

	// AdditionalPublicKeyURLs lists more OpenBao SSH CA public key endpoints,
	// such as `https://openbao:8200/v1/ssh/issuer/<issuer>/public_key`, whose
	// keys Gelato trusts alongside the key at `openbao.public_key_url`. Use it
	// to keep trusting a CA's certificates while you rotate to another. Each
	// URL follows the same rules as `openbao.public_key_url`.
	AdditionalPublicKeyURLs JSONList `env:"ADDITIONAL_PUBLIC_KEY_URLS" yaml:"additional_public_key_urls"`

	// AllowInsecureHTTP permits an `http` URL in `openbao.public_key_url` and
	// `openbao.additional_public_key_urls`. Use it only for a local demo or a
	// trusted private network.
	AllowInsecureHTTP bool `env:"ALLOW_INSECURE_HTTP" yaml:"allow_insecure_http"`

	// CACertPath is a PEM file of the certificate authorities Gelato trusts
	// for the TLS certificate of the OpenBao server, in place of the system's.
	// Set it when OpenBao's certificate comes from a private certificate
	// authority. A relative path is resolved against the data path.
	CACertPath string `env:"CA_CERT_PATH" yaml:"ca_cert_path"`

	// PollInterval is how often Gelato fetches the CA public key again.
	PollInterval time.Duration `env:"POLL_INTERVAL" yaml:"poll_interval"`

	// RequestTimeout is the timeout of each request to OpenBao. 0 means the
	// default, 5s.
	RequestTimeout time.Duration `env:"REQUEST_TIMEOUT" yaml:"request_timeout"`
}

// NATSConfig configures the NATS admin interface and event publishing.
type NATSConfig struct {
	// Enabled turns on NATS admin commands and repository events.
	Enabled bool `env:"ENABLED" yaml:"enabled"`

	// URL is the URL of the NATS server.
	URL string `env:"URL" yaml:"url"`

	// SubjectPrefix is the first part of every subject on which Gelato
	// receives admin commands and publishes repository events.
	SubjectPrefix string `env:"SUBJECT_PREFIX" yaml:"subject_prefix"`

	// AdminQueue is the NATS queue group in which Gelato servers receive
	// admin commands, so that one server handles each command. Each server
	// in the group needs its own data path and database: one server uses a
	// data path at a time.
	AdminQueue string `env:"ADMIN_QUEUE" yaml:"admin_queue"`

	// RequestMaxSkew is how far an admin command's timestamp may be from the
	// server's clock, in either direction. Gelato also refuses a repeated
	// `requestId` within this time. It must be greater than zero while
	// `nats.enabled` is true.
	RequestMaxSkew time.Duration `env:"REQUEST_MAX_SKEW" yaml:"request_max_skew"`
}

// RemotePushConfig configures automatic pushes back to imported repository remotes.
type RemotePushConfig struct {
	// Enabled pushes each ref update to an imported repository back to the
	// repository's first remote: Gelato pushes the updated ref, or deletes
	// it there, and forces the push for a mirror.
	Enabled bool `env:"ENABLED" yaml:"enabled"`

	// Timeout is the longest each remote push may take, from checking the
	// remote through waiting for a running mirror sync of the repository to
	// the push itself. Gelato stops a push that takes longer. It must be greater than zero while
	// `remote_push.enabled` is true.
	Timeout time.Duration `env:"TIMEOUT" yaml:"timeout"`
}

// DefaultRemoteFetchTimeout is the default remote_fetch.timeout.
const DefaultRemoteFetchTimeout = 10 * time.Minute

// DefaultOpenBaoRequestTimeout is the timeout of each request to OpenBao
// when `openbao.request_timeout` is 0.
const DefaultOpenBaoRequestTimeout = 5 * time.Second

// RemoteFetchConfig configures how Gelato fetches from other Git servers for
// repository imports and mirror syncs.
type RemoteFetchConfig struct {
	// Timeout is the longest a repository import, or a mirror sync of one
	// repository, may take, from checking the remotes, hostname lookups
	// included, to fetching Git LFS objects. Gelato stops one that takes
	// longer and removes what a stopped import created. Zero means
	// the default, 10 minutes.
	Timeout time.Duration `env:"TIMEOUT" yaml:"timeout"`
}

// Limit returns the longest an import or a mirror sync of one repository
// may take: Timeout, or DefaultRemoteFetchTimeout when it is not above zero.
func (c RemoteFetchConfig) Limit() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultRemoteFetchTimeout
}

// Config is the configuration for Gelato.
type Config struct {
	// Name is the name of the server, which its interfaces show.
	Name string `env:"NAME" yaml:"name"`

	// SSH is the configuration for the SSH server.
	SSH SSHConfig `envPrefix:"SSH_" yaml:"ssh"`

	// Git is the configuration for the Git daemon.
	Git GitConfig `envPrefix:"GIT_" yaml:"git"`

	// HTTP is the configuration for the HTTP server.
	HTTP HTTPConfig `envPrefix:"HTTP_" yaml:"http"`

	// Stats is the configuration for the stats server.
	Stats StatsConfig `envPrefix:"STATS_" yaml:"stats"`

	// Log is the logger configuration.
	Log LogConfig `envPrefix:"LOG_" yaml:"log"`

	// DB is the database configuration.
	DB DBConfig `envPrefix:"DB_" yaml:"db"`

	// LFS is the configuration for Git LFS.
	LFS LFSConfig `envPrefix:"LFS_" yaml:"lfs"`

	// Jobs is the configuration for scheduled jobs.
	Jobs JobsConfig `envPrefix:"JOBS_" yaml:"jobs"`

	// OpenBao configures SSH certificate trust.
	OpenBao OpenBaoConfig `envPrefix:"OPENBAO_" yaml:"openbao"`

	// NATS configures admin requests and event publishing.
	NATS NATSConfig `envPrefix:"NATS_" yaml:"nats"`

	// RemotePush configures push-on-update behavior for imported repositories.
	RemotePush RemotePushConfig `envPrefix:"REMOTE_PUSH_" yaml:"remote_push"`

	// RemoteFetch configures fetches from other Git servers for imports and
	// mirror syncs.
	RemoteFetch RemoteFetchConfig `envPrefix:"REMOTE_FETCH_" yaml:"remote_fetch"`

	// InitialAdminKeys are the public keys of the server's administrators.
	// Each entry is an SSH public key in authorized_keys format, or the path
	// of a file that holds one. Gelato ignores entries it cannot read as a key.
	InitialAdminKeys []string `env:"INITIAL_ADMIN_KEYS" envSeparator:"\n" yaml:"initial_admin_keys"`

	// DataPath is the directory where Gelato stores its data. A relative path
	// is resolved against the working directory. One server uses a data path,
	// with its database, at a time: a server started on a data path another
	// running server holds stops with an error naming it.
	DataPath string `env:"DATA_PATH" yaml:"-"`
}

// Environ returns the config as a list of environment variables.
func (c *Config) Environ() []string {
	envs := []string{
		fmt.Sprintf("SOFT_SERVE_BIN_PATH=%s", binPath),
	}
	if c == nil {
		return envs
	}

	// TODO: do this dynamically
	envs = append(envs, []string{
		fmt.Sprintf("SOFT_SERVE_CONFIG_LOCATION=%s", c.ConfigPath()),
		fmt.Sprintf("SOFT_SERVE_DATA_PATH=%s", c.DataPath),
		fmt.Sprintf("SOFT_SERVE_NAME=%s", c.Name),
		fmt.Sprintf("SOFT_SERVE_INITIAL_ADMIN_KEYS=%s", strings.Join(c.InitialAdminKeys, "\n")),
		fmt.Sprintf("SOFT_SERVE_SSH_ENABLED=%t", c.SSH.Enabled),
		fmt.Sprintf("SOFT_SERVE_SSH_LISTEN_ADDR=%s", c.SSH.ListenAddr),
		fmt.Sprintf("SOFT_SERVE_SSH_PUBLIC_URL=%s", c.SSH.PublicURL),
		fmt.Sprintf("SOFT_SERVE_SSH_KEY_PATH=%s", c.SSH.KeyPath),
		fmt.Sprintf("SOFT_SERVE_SSH_CLIENT_KEY_PATH=%s", c.SSH.ClientKeyPath),
		fmt.Sprintf("SOFT_SERVE_SSH_CLIENT_STRICT_HOST_KEY_CHECKING=%s", c.SSH.ClientStrictHostKeyChecking),
		fmt.Sprintf("SOFT_SERVE_SSH_CLIENT_ALLOWED_HOSTS=%s", strings.Join(c.SSH.ClientAllowedHosts, ",")),
		fmt.Sprintf("SOFT_SERVE_SSH_MAX_TIMEOUT=%d", c.SSH.MaxTimeout),
		fmt.Sprintf("SOFT_SERVE_SSH_IDLE_TIMEOUT=%d", c.SSH.IdleTimeout),
		fmt.Sprintf("SOFT_SERVE_GIT_ENABLED=%t", c.Git.Enabled),
		fmt.Sprintf("SOFT_SERVE_GIT_LISTEN_ADDR=%s", c.Git.ListenAddr),
		fmt.Sprintf("SOFT_SERVE_GIT_PUBLIC_URL=%s", c.Git.PublicURL),
		fmt.Sprintf("SOFT_SERVE_GIT_MAX_TIMEOUT=%d", c.Git.MaxTimeout),
		fmt.Sprintf("SOFT_SERVE_GIT_IDLE_TIMEOUT=%d", c.Git.IdleTimeout),
		fmt.Sprintf("SOFT_SERVE_GIT_MAX_CONNECTIONS=%d", c.Git.MaxConnections),
		fmt.Sprintf("SOFT_SERVE_HTTP_ENABLED=%t", c.HTTP.Enabled),
		fmt.Sprintf("SOFT_SERVE_HTTP_LISTEN_ADDR=%s", c.HTTP.ListenAddr),
		fmt.Sprintf("SOFT_SERVE_HTTP_TLS_KEY_PATH=%s", c.HTTP.TLSKeyPath),
		fmt.Sprintf("SOFT_SERVE_HTTP_TLS_CERT_PATH=%s", c.HTTP.TLSCertPath),
		fmt.Sprintf("SOFT_SERVE_HTTP_PUBLIC_URL=%s", c.HTTP.PublicURL),
		fmt.Sprintf("SOFT_SERVE_HTTP_CORS_ALLOWED_HEADERS=%s", strings.Join(c.HTTP.CORS.AllowedHeaders, ",")),
		fmt.Sprintf("SOFT_SERVE_HTTP_CORS_ALLOWED_ORIGINS=%s", strings.Join(c.HTTP.CORS.AllowedOrigins, ",")),
		fmt.Sprintf("SOFT_SERVE_HTTP_CORS_ALLOWED_METHODS=%s", strings.Join(c.HTTP.CORS.AllowedMethods, ",")),
		fmt.Sprintf("SOFT_SERVE_STATS_ENABLED=%t", c.Stats.Enabled),
		fmt.Sprintf("SOFT_SERVE_STATS_LISTEN_ADDR=%s", c.Stats.ListenAddr),
		fmt.Sprintf("SOFT_SERVE_LOG_FORMAT=%s", c.Log.Format),
		fmt.Sprintf("SOFT_SERVE_LOG_TIME_FORMAT=%s", c.Log.TimeFormat),
		fmt.Sprintf("SOFT_SERVE_DB_DRIVER=%s", c.DB.Driver),
		fmt.Sprintf("SOFT_SERVE_DB_DATA_SOURCE=%s", c.DB.DataSource),
		fmt.Sprintf("SOFT_SERVE_LFS_ENABLED=%t", c.LFS.Enabled),
		fmt.Sprintf("SOFT_SERVE_LFS_SSH_ENABLED=%t", c.LFS.SSHEnabled),
		fmt.Sprintf("SOFT_SERVE_LFS_MAX_OBJECT_BYTES=%d", c.LFS.MaxObjectBytes),
		fmt.Sprintf("SOFT_SERVE_JOBS_MIRROR_PULL=%s", c.Jobs.MirrorPull),
		fmt.Sprintf("SOFT_SERVE_OPENBAO_ENABLED=%t", c.OpenBao.Enabled),
		fmt.Sprintf("SOFT_SERVE_OPENBAO_PUBLIC_KEY_URL=%s", c.OpenBao.PublicKeyURL),
		fmt.Sprintf("SOFT_SERVE_OPENBAO_ADDITIONAL_PUBLIC_KEY_URLS=%s", c.OpenBao.AdditionalPublicKeyURLs),
		fmt.Sprintf("SOFT_SERVE_OPENBAO_ALLOW_INSECURE_HTTP=%t", c.OpenBao.AllowInsecureHTTP),
		fmt.Sprintf("SOFT_SERVE_OPENBAO_CA_CERT_PATH=%s", c.OpenBao.CACertPath),
		fmt.Sprintf("SOFT_SERVE_OPENBAO_POLL_INTERVAL=%s", c.OpenBao.PollInterval),
		fmt.Sprintf("SOFT_SERVE_OPENBAO_REQUEST_TIMEOUT=%s", c.OpenBao.RequestTimeout),
		fmt.Sprintf("SOFT_SERVE_NATS_ENABLED=%t", c.NATS.Enabled),
		fmt.Sprintf("SOFT_SERVE_NATS_URL=%s", c.NATS.URL),
		fmt.Sprintf("SOFT_SERVE_NATS_SUBJECT_PREFIX=%s", c.NATS.SubjectPrefix),
		fmt.Sprintf("SOFT_SERVE_NATS_ADMIN_QUEUE=%s", c.NATS.AdminQueue),
		fmt.Sprintf("SOFT_SERVE_NATS_REQUEST_MAX_SKEW=%s", c.NATS.RequestMaxSkew),
		fmt.Sprintf("SOFT_SERVE_REMOTE_PUSH_ENABLED=%t", c.RemotePush.Enabled),
		fmt.Sprintf("SOFT_SERVE_REMOTE_PUSH_TIMEOUT=%s", c.RemotePush.Timeout),
		fmt.Sprintf("SOFT_SERVE_REMOTE_FETCH_TIMEOUT=%s", c.RemoteFetch.Timeout),
	}...)

	return envs
}

// IsDebug returns true if the server is running in debug mode.
func IsDebug() bool {
	debug, _ := strconv.ParseBool(Getenv(EnvDebug))
	return debug
}

// IsVerbose returns true if the server is running in verbose mode.
// Verbose mode is only enabled if debug mode is enabled.
func IsVerbose() bool {
	verbose, _ := strconv.ParseBool(Getenv(EnvVerbose))
	return IsDebug() && verbose
}

// parseFile parses the given file as a configuration file.
// The file must be in YAML format.
func parseFile(cfg *Config, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}

	defer f.Close() //nolint: errcheck
	if err := yaml.NewDecoder(f).Decode(cfg); err != nil {
		return fmt.Errorf("decode config: %w", err)
	}

	return cfg.Validate()
}

// ParseFile parses the config from the default file path.
// This also calls Validate() on the config.
func (c *Config) ParseFile() error {
	return parseFile(c, c.ConfigPath())
}

// parseEnv parses the environment variables as a configuration file.
func parseEnv(cfg *Config) error {
	// Merge initial admin keys from both config file and environment variables.
	initialAdminKeys := append([]string{}, cfg.InitialAdminKeys...)

	// Preserve upstream Soft Serve variables as a compatibility layer, then let
	// Gelato variables override them.
	if err := env.ParseWithOptions(cfg, env.Options{
		Prefix: CompatEnvPrefix,
	}); err != nil {
		return fmt.Errorf("parse environment variables: %w", err)
	}
	if err := env.ParseWithOptions(cfg, env.Options{
		Prefix: EnvPrefix,
	}); err != nil {
		return fmt.Errorf("parse Gelato environment variables: %w", err)
	}

	// Merge initial admin keys from environment variables.
	if initialAdminKeysEnv := firstEnv("GELATO_INITIAL_ADMIN_KEYS", "SOFT_SERVE_INITIAL_ADMIN_KEYS"); initialAdminKeysEnv != "" {
		cfg.InitialAdminKeys = append(cfg.InitialAdminKeys, initialAdminKeys...)
	}

	return cfg.Validate()
}

// ParseEnv parses the config from the environment variables.
// This also calls Validate() on the config.
func (c *Config) ParseEnv() error {
	return parseEnv(c)
}

// Parse parses the config from the default file path and environment variables.
// This also calls Validate() on the config.
func (c *Config) Parse() error {
	if err := c.ParseFile(); err != nil {
		return err
	}

	return c.ParseEnv()
}

// writeConfig writes the configuration to the given file.
func writeConfig(cfg *Config, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), os.ModePerm); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(newConfigFile(cfg)), 0o644) //nolint: errcheck, gosec
}

// WriteConfig writes the configuration to the default file.
func (c *Config) WriteConfig() error {
	return writeConfig(c, c.ConfigPath())
}

// DefaultDataPath returns the path to the data directory.
// It uses GELATO_DATA_PATH or the compatible SOFT_SERVE_DATA_PATH environment
// variable if set, otherwise it uses "data".
func DefaultDataPath() string {
	dp := firstEnv("GELATO_DATA_PATH", "SOFT_SERVE_DATA_PATH")
	if dp == "" {
		dp = "data"
	}

	return dp
}

// ConfigPath returns the path to the config file.
func (c *Config) ConfigPath() string { //nolint:revive
	// If we have a custom config location set, then use that.
	if path := Getenv(EnvConfigLocation); exist(path) {
		return path
	}

	// Otherwise, look in the data path.
	return filepath.Join(c.DataPath, "config.yaml")
}

func exist(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Exist returns true if the config file exists.
func (c *Config) Exist() bool {
	return exist(c.ConfigPath())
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
			IdleTimeout:                 10 * 60, // 10 minutes
		},
		Git: GitConfig{
			Enabled:        true,
			ListenAddr:     ":9418",
			PublicURL:      "git://localhost",
			MaxTimeout:     0,
			IdleTimeout:    3,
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
	if u.User != nil {
		return fmt.Errorf("%q must not contain user information", name)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowInsecureHTTP {
			return fmt.Errorf("%q must use https unless allow_insecure_http is true", name)
		}
	default:
		return fmt.Errorf("%q must use https", name)
	}
	return nil
}

// Validate validates the configuration.
// It updates the configuration with absolute paths.
func (c *Config) Validate() error {
	// The data path reaches ssh inside a double-quoted option value, where
	// nothing escapes a double quote or a line break.
	if strings.ContainsAny(c.DataPath, "\"\n\r") {
		return fmt.Errorf("data path must not contain double quotes or line breaks: %q", c.DataPath)
	}

	// Use absolute paths
	if !filepath.IsAbs(c.DataPath) {
		dp, err := filepath.Abs(c.DataPath)
		if err != nil {
			return err
		}
		c.DataPath = dp
	}

	c.SSH.PublicURL = strings.TrimSuffix(c.SSH.PublicURL, "/")
	c.HTTP.PublicURL = strings.TrimSuffix(c.HTTP.PublicURL, "/")

	if c.SSH.KeyPath != "" && !filepath.IsAbs(c.SSH.KeyPath) {
		c.SSH.KeyPath = filepath.Join(c.DataPath, c.SSH.KeyPath)
	}

	if c.SSH.ClientKeyPath != "" && !filepath.IsAbs(c.SSH.ClientKeyPath) {
		c.SSH.ClientKeyPath = filepath.Join(c.DataPath, c.SSH.ClientKeyPath)
	}

	switch c.SSH.ClientStrictHostKeyChecking {
	case "":
		c.SSH.ClientStrictHostKeyChecking = StrictHostKeyCheckingAcceptNew
	case StrictHostKeyCheckingAcceptNew, StrictHostKeyCheckingYes:
	default:
		// "no" and "off" would accept any host key, so the client key would
		// authenticate to whichever host answers; "ask" needs a terminal.
		return fmt.Errorf("ssh.client_strict_host_key_checking: %q is not %q or %q",
			c.SSH.ClientStrictHostKeyChecking, StrictHostKeyCheckingAcceptNew, StrictHostKeyCheckingYes)
	}

	// Drop blank entries, so an empty environment variable is not read as
	// one empty entry, then parse the list once, so a mistake is reported
	// now rather than at the first import.
	c.SSH.ClientAllowedHosts = slices.DeleteFunc(slices.Clone(c.SSH.ClientAllowedHosts), func(s string) bool {
		return strings.TrimSpace(s) == ""
	})
	allowed, err := ssrf.ParseAllowedHosts(c.SSH.ClientAllowedHosts)
	if err != nil {
		return fmt.Errorf("ssh.client_allowed_hosts: %w", err)
	}
	c.SSH.allowedHosts = allowed

	if c.HTTP.TLSKeyPath != "" && !filepath.IsAbs(c.HTTP.TLSKeyPath) {
		c.HTTP.TLSKeyPath = filepath.Join(c.DataPath, c.HTTP.TLSKeyPath)
	}

	if c.HTTP.TLSCertPath != "" && !filepath.IsAbs(c.HTTP.TLSCertPath) {
		c.HTTP.TLSCertPath = filepath.Join(c.DataPath, c.HTTP.TLSCertPath)
	}

	if strings.HasPrefix(c.DB.Driver, "sqlite") && !filepath.IsAbs(c.DB.DataSource) {
		c.DB.DataSource = filepath.Join(c.DataPath, c.DB.DataSource)
	}

	c.OpenBao.PublicKeyURL = strings.TrimSpace(c.OpenBao.PublicKeyURL)
	// Drop blank entries, so an empty environment variable is not read as
	// one empty URL.
	additional := make([]string, 0, len(c.OpenBao.AdditionalPublicKeyURLs))
	for _, u := range c.OpenBao.AdditionalPublicKeyURLs {
		if u = strings.TrimSpace(u); u != "" {
			additional = append(additional, u)
		}
	}
	c.OpenBao.AdditionalPublicKeyURLs = additional
	if c.OpenBao.CACertPath != "" && !filepath.IsAbs(c.OpenBao.CACertPath) {
		c.OpenBao.CACertPath = filepath.Join(c.DataPath, c.OpenBao.CACertPath)
	}
	// A configuration file from before this setting was checked may leave it
	// at zero, which would let a request to OpenBao hang forever.
	if c.OpenBao.RequestTimeout == 0 {
		c.OpenBao.RequestTimeout = DefaultOpenBaoRequestTimeout
	}
	if c.OpenBao.Enabled {
		if c.OpenBao.PublicKeyURL == "" {
			return fmt.Errorf("openbao public_key_url is required when openbao is enabled")
		}
		if err := ValidateOpenBaoURL(c.OpenBao.PublicKeyURL, c.OpenBao.AllowInsecureHTTP); err != nil {
			return fmt.Errorf("openbao public_key_url: %w", err)
		}
		for _, u := range c.OpenBao.AdditionalPublicKeyURLs {
			if err := ValidateOpenBaoURL(u, c.OpenBao.AllowInsecureHTTP); err != nil {
				return fmt.Errorf("openbao additional_public_key_urls: %w", err)
			}
		}
		if c.OpenBao.RequestTimeout < 0 {
			return fmt.Errorf("openbao request_timeout must be greater than zero")
		}
	}
	if c.NATS.Enabled && c.NATS.RequestMaxSkew <= 0 {
		return fmt.Errorf("nats request_max_skew must be greater than zero")
	}
	// A configuration file from before this setting leaves it at zero.
	if c.LFS.MaxObjectBytes == 0 {
		c.LFS.MaxObjectBytes = DefaultLFSMaxObjectBytes
	}
	if c.LFS.MaxObjectBytes < 0 {
		return fmt.Errorf("lfs.max_object_bytes must be greater than zero")
	}
	if strings.HasPrefix(c.DB.Driver, "postgres") && c.LFS.MaxObjectBytes > MaxPostgresLFSObjectBytes {
		return fmt.Errorf("lfs.max_object_bytes must be at most %d with the postgres driver", MaxPostgresLFSObjectBytes)
	}
	if c.RemotePush.Enabled && c.RemotePush.Timeout <= 0 {
		return fmt.Errorf("remote_push timeout must be greater than zero")
	}
	// Imports and mirror syncs always have a time limit; a configuration
	// file from before this setting leaves it at zero.
	if c.RemoteFetch.Timeout == 0 {
		c.RemoteFetch.Timeout = DefaultRemoteFetchTimeout
	}
	if c.RemoteFetch.Timeout < 0 {
		return fmt.Errorf("remote_fetch.timeout must be greater than zero")
	}

	// Validate keys
	pks := make([]string, 0)
	for _, key := range parseAuthKeys(c.InitialAdminKeys) {
		ak := sshutils.MarshalAuthorizedKey(key)
		pks = append(pks, ak)
	}

	c.InitialAdminKeys = pks

	c.HTTP.CORS.AllowedOrigins = append([]string{c.HTTP.PublicURL}, c.HTTP.CORS.AllowedOrigins...)

	return nil
}

// parseAuthKeys parses authorized keys from either file paths or string authorized_keys.
func parseAuthKeys(aks []string) []ssh.PublicKey {
	exist := make(map[string]struct{}, 0)
	pks := make([]ssh.PublicKey, 0)
	for _, key := range aks {
		if bts, err := os.ReadFile(key); err == nil {
			// key is a file
			key = strings.TrimSpace(string(bts))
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

func firstEnv(names ...string) string {
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return ""
}
