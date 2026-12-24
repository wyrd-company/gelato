package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"
)

// yamlString quotes s as a YAML double-quoted scalar on one line. The YAML
// encoder escapes the characters YAML reads as line breaks, such as U+0085,
// which JSON quoting leaves as they are.
func yamlString(s string) string {
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: s}
	b, err := yaml.Marshal(node)
	if err != nil {
		panic(err) // a string node always encodes
	}
	return strings.TrimSuffix(string(b), "\n")
}

var configFileTmpl = template.Must(template.New("config").Funcs(template.FuncMap{"yamlString": yamlString, "publicOrigin": publicOrigin}).Parse(`# Gelato server configuration. The configuration reference describes each
# setting. "gelato config validate" checks this file.

# The name of the server.
# This is the name that will be displayed in the UI.
name: {{ yamlString .Name }}

# Logging configuration.
log:
  # Log format to use. Valid values are "json", "logfmt", and "text".
  format: {{ yamlString .Log.Format }}
  # Time format for the log "timestamp" field.
  # Should be described in Golang's time format.
  time-format: {{ yamlString .Log.TimeFormat }}
  # Path to the log file. Leave empty to write to stderr.
  #path: {{ yamlString .Log.Path }}

# The SSH server configuration.
ssh:
  # Enable SSH.
  enabled: {{ .SSH.Enabled }}

  # The address on which the SSH server will listen.
  listen-addr: {{ yamlString .SSH.ListenAddr }}

  # The public URL of the SSH server.
  # This is the address that will be used to clone repositories.
  public-url: {{ yamlString .SSH.PublicURL }}

  # The path to the SSH server's private key.
  key-path: {{ yamlString .SSH.KeyPath }}

  # The path to the server's client private key. This key will be used to
  # authenticate the server to make git requests to ssh remotes.
  client-key-path: {{ yamlString .SSH.ClientKeyPath }}

  # How the server's ssh client checks the host keys of ssh remotes it
  # imports from, syncs or pushes to, against <data-path>/ssh/known_hosts.
  # "accept-new" records a host key on first contact and refuses a changed
  # one. "yes" refuses any host not already in known_hosts; use it with a
  # known_hosts file you fill in yourself. The system-wide known_hosts files
  # are not read, and the client never prompts.
  client-strict-host-key-checking: {{ yamlString .SSH.ClientStrictHostKeyChecking }}

  # The ssh hosts repositories may be imported from, mirrored from or pushed
  # to. The client key above is presented to each of them, so list only hosts
  # you trust with it. Entries are hostnames, IP addresses or CIDR ranges,
  # each with an optional port (host:port, [address]:port, [network]:port).
  # A hostname entry allows remotes that name that host; an address or CIDR
  # entry allows only remotes written as an IP address inside it, never a
  # hostname, whatever the name resolves to. When the list is empty, only
  # server admins may use ssh remotes.
  client-allowed-hosts:
{{- range .SSH.ClientAllowedHosts }}
    - {{ yamlString . }}
{{- else }} []
    # - "git.internal.example"
    # - "gitlab.corp:2222"
    # - "10.0.0.0/8"
{{- end }}

  # The longest a connection can take, such as 1h.
  # A value of 0 means no limit.
  max-timeout: "{{ .SSH.MaxTimeout }}"

  # How long a connection can be idle before it is closed.
  # A value of 0 means no limit.
  idle-timeout: "{{ .SSH.IdleTimeout }}"

# The Git daemon configuration.
git:
  # Enable the Git daemon.
  enabled: {{ .Git.Enabled }}

  # The address on which the Git daemon will listen.
  listen-addr: {{ yamlString .Git.ListenAddr }}

  # The public URL of the Git daemon server.
  # This is the address that will be used to clone repositories.
  public-url: {{ yamlString .Git.PublicURL }}

  # The longest a connection can take, such as 1h.
  # A value of 0 means no limit.
  max-timeout: "{{ .Git.MaxTimeout }}"

  # How long a connection can be idle before it is closed.
  idle-timeout: "{{ .Git.IdleTimeout }}"

  # The maximum number of concurrent connections.
  max-connections: {{ .Git.MaxConnections }}

# The HTTP server configuration.
http:
  # Enable the HTTP server.
  enabled: {{ .HTTP.Enabled }}

  # The address on which the HTTP server will listen.
  listen-addr: {{ yamlString .HTTP.ListenAddr }}

  # The path to the TLS private key.
  tls-key-path: {{ yamlString .HTTP.TLSKeyPath }}

  # The path to the TLS certificate.
  tls-cert-path: {{ yamlString .HTTP.TLSCertPath }}

  # The public URL of the HTTP server.
  # This is the address that will be used to clone repositories.
  # Make sure to use https:// if you are using TLS.
  public-url: {{ yamlString .HTTP.PublicURL }}

  # The cross-origin request security options
  cors:
    # The allowed cross-origin headers
    allowed-headers:
       - "Accept"
       - "Accept-Language"
       - "Content-Language"
       - "Content-Type"
       - "Origin"
       - "X-Requested-With"
       - "User-Agent"
       - "Authorization"
       - "Access-Control-Request-Method"
       - "Access-Control-Allow-Origin"
    # The allowed cross-origin URLs
    allowed-origins:
       - {{ yamlString (publicOrigin .HTTP.PublicURL) }} # always allowed
       # - "https://example.com"
    # The allowed cross-origin methods
    allowed-methods:
       - "GET"
       - "HEAD"
       - "POST"
       - "PUT"
       - "OPTIONS"

# The stats server configuration.
stats:
  # Enable the stats server.
  enabled: {{ .Stats.Enabled }}

  # The address on which the stats server will listen.
  listen-addr: {{ yamlString .Stats.ListenAddr }}

# The database configuration.
db:
  # The database driver to use.
  # Valid values are "sqlite" and "postgres".
  driver: {{ yamlString .DB.Driver }}
  # The database data source name.
  # This is driver specific and can be a file path or connection string.
  # Make sure foreign key support is enabled when using SQLite.
  data-source: {{ yamlString .DB.DataSource }}

# Git LFS configuration.
lfs:
  # Enable Git LFS.
  enabled: {{ .LFS.Enabled }}
  # Enable Git SSH transfer.
  ssh-enabled: {{ .LFS.SSHEnabled }}
  # The largest LFS object, in bytes, an upload over HTTP or SSH may store.
  # 0 means the default, 1073741824 (1 GiB). With the postgres driver it can
  # be at most 2147483647.
  max-object-bytes: {{ .LFS.MaxObjectBytes }}

# Cron job configuration
jobs:
  mirror-pull: {{ yamlString .Jobs.MirrorPull }}

# OpenBao SSH CA trust configuration.
openbao:
  # Require OpenBao-signed SSH user certificates for SSH and NATS admin auth.
  enabled: {{ .OpenBao.Enabled }}
  # Full URL to the OpenBao SSH CA public key endpoint.
  public-key-url: {{ yamlString .OpenBao.PublicKeyURL }}
  # More SSH CA public key endpoints to trust alongside public-key-url, such
  # as another issuer's while you rotate the CA.
  additional-public-key-urls:
{{- range .OpenBao.AdditionalPublicKeyURLs }}
    - {{ yamlString . }}
{{- else }} []
    # - "https://openbao:8200/v1/ssh/issuer/<issuer>/public_key"
{{- end }}
  # Permit plaintext HTTP for the OpenBao CA endpoints. Use only for demos or
  # trusted private networks.
  allow-insecure-http: {{ .OpenBao.AllowInsecureHTTP }}
  # PEM file of the certificate authorities to trust for OpenBao's TLS
  # certificate, in place of the system's. Relative to the data path.
  ca-cert-path: {{ yamlString .OpenBao.CACertPath }}
  # How frequently Gelato refreshes the trusted CA public key.
  poll-interval: "{{ .OpenBao.PollInterval }}"
  # HTTP timeout for polling OpenBao. 0 means the default, 5s.
  request-timeout: "{{ .OpenBao.RequestTimeout }}"

# NATS admin and event configuration.
nats:
  enabled: {{ .NATS.Enabled }}
  url: {{ yamlString .NATS.URL }}
  # Where to read the content of a NATS .creds file: a file, or a secret in an
  # OpenBao KV version 2 engine. Set one of them.
  #creds:
  #  file: "/run/secrets/gelato.creds"
  #  vault:
  #    address: "https://openbao:8200"
  #    mount: "secret"
  #    path: "gelato/nats"
  #    key: "creds"
  #    auth:
  #      token:
  #        file: "/run/secrets/openbao-token"
  subject-prefix: {{ yamlString .NATS.SubjectPrefix }}
  admin-queue: {{ yamlString .NATS.AdminQueue }}
  request-max-skew: "{{ .NATS.RequestMaxSkew }}"

# Remote push-on-update configuration.
remote-push:
  # Push changed refs back to imported repository remotes from the update hook.
  enabled: {{ .RemotePush.Enabled }}
  # Maximum duration for each remote push worker.
  timeout: "{{ .RemotePush.Timeout }}"

# Fetches from other Git servers for repository imports and mirror syncs.
remote-fetch:
  # The longest an import, or a mirror sync of one repository, may take,
  # Git LFS objects included.
  timeout: "{{ .RemoteFetch.Timeout }}"

# Additional admin keys.
#initial-admin-keys:
#  - "ssh-rsa AAAAB3NzaC1yc2..."
`))

// WriteConfig writes the configuration to the file in the data path.
func (c *Config) WriteConfig() error {
	path := filepath.Join(c.DataPath, FileName)
	if err := os.MkdirAll(filepath.Dir(path), os.ModePerm); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(newConfigFile(c)), 0o644) //nolint:gosec
}

func newConfigFile(cfg *Config) string {
	var b bytes.Buffer
	configFileTmpl.Execute(&b, cfg) //nolint: errcheck
	return b.String()
}
