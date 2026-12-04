package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matryer/is"
	"gopkg.in/yaml.v3"
)

func TestParseMultipleKeys(t *testing.T) {
	is := is.New(t)
	td := t.TempDir()
	is.NoErr(os.Setenv("SOFT_SERVE_INITIAL_ADMIN_KEYS", "testdata/k1.pub\nssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFxIobhwtfdwN7m1TFt9wx3PsfvcAkISGPxmbmbauST8 a@b"))
	is.NoErr(os.Setenv("SOFT_SERVE_DATA_PATH", td))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("SOFT_SERVE_INITIAL_ADMIN_KEYS"))
		is.NoErr(os.Unsetenv("SOFT_SERVE_DATA_PATH"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.Equal(cfg.InitialAdminKeys, []string{
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINMwLvyV3ouVrTysUYGoJdl5Vgn5BACKov+n9PlzfPwH",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFxIobhwtfdwN7m1TFt9wx3PsfvcAkISGPxmbmbauST8",
	})
}

func TestMergeInitAdminKeys(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("SOFT_SERVE_INITIAL_ADMIN_KEYS", "testdata/k1.pub"))
	t.Cleanup(func() { is.NoErr(os.Unsetenv("SOFT_SERVE_INITIAL_ADMIN_KEYS")) })
	cfg := &Config{
		DataPath:         t.TempDir(),
		InitialAdminKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFxIobhwtfdwN7m1TFt9wx3PsfvcAkISGPxmbmbauST8 a@b"},
	}
	is.NoErr(cfg.WriteConfig())
	is.NoErr(cfg.Parse())
	is.Equal(cfg.InitialAdminKeys, []string{
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINMwLvyV3ouVrTysUYGoJdl5Vgn5BACKov+n9PlzfPwH",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFxIobhwtfdwN7m1TFt9wx3PsfvcAkISGPxmbmbauST8",
	})
}

func TestValidateInitAdminKeys(t *testing.T) {
	is := is.New(t)
	cfg := &Config{
		DataPath: t.TempDir(),
		InitialAdminKeys: []string{
			"testdata/k1.pub",
			"abc",
			"",
		},
	}
	is.NoErr(cfg.WriteConfig())
	is.NoErr(cfg.Parse())
	is.Equal(cfg.InitialAdminKeys, []string{
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINMwLvyV3ouVrTysUYGoJdl5Vgn5BACKov+n9PlzfPwH",
	})
}

func TestCustomConfigLocation(t *testing.T) {
	is := is.New(t)
	td := t.TempDir()
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("SOFT_SERVE_CONFIG_LOCATION"))
	})

	// Test that we get data from the custom file location, and not from the data dir.
	is.NoErr(os.Setenv("SOFT_SERVE_CONFIG_LOCATION", "testdata/config.yaml"))
	is.NoErr(os.Setenv("SOFT_SERVE_DATA_PATH", td))
	cfg := DefaultConfig()
	is.NoErr(cfg.Parse())
	is.Equal(cfg.Name, "Test server name")
	// If we unset the custom location, then use the default location.
	is.NoErr(os.Unsetenv("SOFT_SERVE_CONFIG_LOCATION"))
	cfg = DefaultConfig()
	is.Equal(cfg.Name, "Gelato")
	// Test that if the custom config location doesn't exist, default to datapath config.
	is.NoErr(os.Setenv("SOFT_SERVE_CONFIG_LOCATION", "testdata/config_nonexistent.yaml"))
	cfg = DefaultConfig()
	is.Equal(cfg.Name, "Gelato")
}

func TestParseMultipleHeaders(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("SOFT_SERVE_HTTP_CORS_ALLOWED_HEADERS", "Accept,Accept-Language,User-Agent"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("SOFT_SERVE_HTTP_CORS_ALLOWED_HEADERS"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.Equal(cfg.HTTP.CORS.AllowedHeaders, []string{
		"Accept",
		"Accept-Language",
		"User-Agent",
	})
}

func TestParseMultipleOrigins(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("SOFT_SERVE_HTTP_CORS_ALLOWED_ORIGINS", "http://example.com,https://example.com"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("SOFT_SERVE_HTTP_CORS_ALLOWED_ORIGINS"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.Equal(cfg.HTTP.CORS.AllowedOrigins, []string{
		"http://localhost:23232",
		"http://example.com",
		"https://example.com",
	})
}

func TestParseMultipleMethods(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("SOFT_SERVE_HTTP_CORS_ALLOWED_METHODS", "GET,POST,PUT"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("SOFT_SERVE_HTTP_CORS_ALLOWED_METHODS"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.Equal(cfg.HTTP.CORS.AllowedMethods, []string{
		"GET",
		"POST",
		"PUT",
	})
}

func TestOpenBaoRequiresHTTPSByDefault(t *testing.T) {
	is := is.New(t)
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.OpenBao.Enabled = true
	cfg.OpenBao.PublicKeyURL = "http://openbao:8200/v1/ssh/public_key"

	is.True(cfg.Validate() != nil)

	cfg.OpenBao.AllowInsecureHTTP = true
	is.NoErr(cfg.Validate())
}

func TestOpenBaoRequiresPublicKeyURLWhenEnabled(t *testing.T) {
	is := is.New(t)
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.OpenBao.Enabled = true
	cfg.OpenBao.PublicKeyURL = ""

	is.True(cfg.Validate() != nil)
}

// TestOpenBaoDefaultURLUsesHTTPS checks that enabling OpenBao with the
// default public key URL passes validation without allow_insecure_http.
func TestOpenBaoDefaultURLUsesHTTPS(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	if got := cfg.OpenBao.PublicKeyURL; !strings.HasPrefix(got, "https://") {
		t.Fatalf("default openbao.public_key_url = %q, want an https URL", got)
	}
	cfg.OpenBao.Enabled = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() with the default URL = %v, want nil", err)
	}
	if !strings.Contains(newConfigFile(DefaultConfig()), `public_key_url: "https://openbao:8200/v1/ssh/public_key"`) {
		t.Error("the generated configuration file does not carry the https default URL")
	}
}

// TestValidateOpenBaoURLs checks the rules shared by public_key_url and each
// of additional_public_key_urls.
func TestValidateOpenBaoURLs(t *testing.T) {
	for _, tt := range []struct {
		name          string
		url           string
		allowInsecure bool
		wantErr       string
	}{
		{name: "https", url: "https://openbao:8200/v1/ssh/public_key"},
		{name: "http refused", url: "http://openbao:8200/v1/ssh/public_key", wantErr: "must use https unless allow_insecure_http"},
		{name: "http allowed", url: "http://openbao:8200/v1/ssh/public_key", allowInsecure: true},
		{name: "other scheme", url: "ftp://openbao/v1/ssh/public_key", allowInsecure: true, wantErr: "must use https"},
		{name: "relative", url: "/v1/ssh/public_key", wantErr: "must be an absolute URL"},
		{name: "empty hostname", url: "https://:8200/v1/ssh/public_key", wantErr: "must name a host"},
		{name: "user information", url: "https://bao:s3cret@openbao:8200/v1/ssh/public_key", wantErr: "must not contain user information"},
		{name: "unparseable", url: "https://open bao:8200/%zz", wantErr: "not a valid URL"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, field := range []string{"public_key_url", "additional_public_key_urls"} {
				cfg := DefaultConfig()
				cfg.DataPath = t.TempDir()
				cfg.OpenBao.Enabled = true
				cfg.OpenBao.AllowInsecureHTTP = tt.allowInsecure
				if field == "public_key_url" {
					cfg.OpenBao.PublicKeyURL = tt.url
				} else {
					cfg.OpenBao.AdditionalPublicKeyURLs = []string{"https://openbao:8200/v1/ssh/issuer/a/public_key", tt.url}
				}
				err := cfg.Validate()
				switch {
				case tt.wantErr == "" && err != nil:
					t.Errorf("%s: Validate() = %v, want nil", field, err)
				case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), field)):
					t.Errorf("%s: Validate() = %v, want an error naming %s and containing %q", field, err, field, tt.wantErr)
				case err != nil && strings.Contains(err.Error(), "s3cret"):
					t.Errorf("%s: Validate() = %v, which repeats the password", field, err)
				}
			}
		})
	}
}

// TestOpenBaoRequestTimeout checks that a zero request timeout takes the
// default and a negative one is refused while OpenBao is enabled.
func TestOpenBaoBlankAdditionalURLRefused(t *testing.T) {
	for _, list := range [][]string{{" "}, {"https://openbao:8200/v1/ssh/issuer/a/public_key", ""}} {
		cfg := DefaultConfig()
		cfg.DataPath = t.TempDir()
		cfg.OpenBao.Enabled = true
		cfg.OpenBao.AdditionalPublicKeyURLs = list
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "additional_public_key_urls: entry") || !strings.Contains(err.Error(), "is blank") {
			t.Errorf("Validate() with %q = %v, want a blank entry error", list, err)
		}
	}

	// Through the environment too: a list of one blank string must not
	// replace the list from the configuration file with nothing.
	dataPath := t.TempDir()
	t.Setenv("SOFT_SERVE_DATA_PATH", dataPath)
	t.Setenv("GELATO_DATA_PATH", dataPath)
	t.Setenv("GELATO_OPENBAO_ENABLED", "true")
	t.Setenv("GELATO_OPENBAO_ADDITIONAL_PUBLIC_KEY_URLS", `[" "]`)
	cfg := DefaultConfig()
	cfg.OpenBao.AdditionalPublicKeyURLs = []string{"https://from-file.example/k"}
	if err := cfg.ParseEnv(); err == nil || !strings.Contains(err.Error(), "is blank") {
		t.Errorf("ParseEnv() with [\" \"] = %v, want a blank entry error", err)
	}
}

func TestOpenBaoRequestTimeout(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.OpenBao.Enabled = true
	cfg.OpenBao.RequestTimeout = 0
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.OpenBao.RequestTimeout != DefaultOpenBaoRequestTimeout {
		t.Errorf("request_timeout 0 became %s, want %s", cfg.OpenBao.RequestTimeout, DefaultOpenBaoRequestTimeout)
	}

	cfg.OpenBao.RequestTimeout = -time.Second
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "request_timeout") {
		t.Errorf("Validate() with a negative request_timeout = %v, want a request_timeout error", err)
	}
}

// TestOpenBaoSettingsSurviveEnvironAndConfigFile checks that ca_cert_path,
// resolved against the data path, and additional_public_key_urls reach a
// hook process through Environ() and survive the configuration file.
func TestOpenBaoSettingsSurviveEnvironAndConfigFile(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.OpenBao.Enabled = true
	// A double quote, a backslash and U+0085, which YAML reads as a line
	// break, in the path, and a comma in a URL, must
	// survive both the configuration file and the environment.
	cfg.OpenBao.CACertPath = "certs/open\"bao\\ca\u0085.pem"
	cfg.OpenBao.AdditionalPublicKeyURLs = []string{
		" https://openbao:8200/v1/ssh/issuer/old/public_key ",
		"https://openbao:8200/v1/ssh/issuer/a,b/public_key",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cfg.DataPath, "certs/open\"bao\\ca\u0085.pem"); cfg.OpenBao.CACertPath != want {
		t.Fatalf("ca_cert_path = %q, want %q", cfg.OpenBao.CACertPath, want)
	}
	wantURLs := []string{
		"https://openbao:8200/v1/ssh/issuer/old/public_key",
		"https://openbao:8200/v1/ssh/issuer/a,b/public_key",
	}
	if !slices.Equal(cfg.OpenBao.AdditionalPublicKeyURLs, wantURLs) {
		t.Fatalf("additional_public_key_urls = %q, want %q", cfg.OpenBao.AdditionalPublicKeyURLs, wantURLs)
	}

	for _, e := range cfg.Environ() {
		if name, value, ok := strings.Cut(e, "="); ok && strings.HasPrefix(name, "SOFT_SERVE_") {
			t.Setenv(name, value)
		}
	}
	fromEnv := DefaultConfig()
	if err := fromEnv.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if fromEnv.OpenBao.CACertPath != cfg.OpenBao.CACertPath || !slices.Equal(fromEnv.OpenBao.AdditionalPublicKeyURLs, wantURLs) {
		t.Errorf("from Environ(): ca_cert_path %q, additional_public_key_urls %q; want %q, %q",
			fromEnv.OpenBao.CACertPath, fromEnv.OpenBao.AdditionalPublicKeyURLs, cfg.OpenBao.CACertPath, wantURLs)
	}

	if err := cfg.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	fromFile := &Config{DataPath: cfg.DataPath}
	if err := fromFile.ParseFile(); err != nil {
		t.Fatal(err)
	}
	if fromFile.OpenBao.CACertPath != cfg.OpenBao.CACertPath || !slices.Equal(fromFile.OpenBao.AdditionalPublicKeyURLs, wantURLs) {
		t.Errorf("from the configuration file: ca_cert_path %q, additional_public_key_urls %q; want %q, %q",
			fromFile.OpenBao.CACertPath, fromFile.OpenBao.AdditionalPublicKeyURLs, cfg.OpenBao.CACertPath, wantURLs)
	}
}

// TestGelatoOpenBaoEnvironmentVariables checks the GELATO_ names of the new
// OpenBao settings, and that the URL list is read only as a JSON array.
func TestGelatoOpenBaoEnvironmentVariables(t *testing.T) {
	dataPath := t.TempDir()
	t.Setenv("SOFT_SERVE_DATA_PATH", dataPath)
	t.Setenv("GELATO_DATA_PATH", dataPath)
	t.Setenv("GELATO_OPENBAO_CA_CERT_PATH", "certs/openbao.pem")
	t.Setenv("GELATO_OPENBAO_ADDITIONAL_PUBLIC_KEY_URLS", `["https://a.example/v1/ssh/issuer/a/public_key","https://b.example/v1/ssh/issuer/b/public_key"]`)
	cfg := DefaultConfig()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dataPath, "certs/openbao.pem"); cfg.OpenBao.CACertPath != want {
		t.Errorf("ca_cert_path = %q, want %q", cfg.OpenBao.CACertPath, want)
	}
	if got := len(cfg.OpenBao.AdditionalPublicKeyURLs); got != 2 {
		t.Errorf("additional_public_key_urls = %q, want two URLs", cfg.OpenBao.AdditionalPublicKeyURLs)
	}

	// An explicit empty list clears a list from the configuration file.
	t.Setenv("GELATO_OPENBAO_ADDITIONAL_PUBLIC_KEY_URLS", "[]")
	cfg = DefaultConfig()
	cfg.OpenBao.AdditionalPublicKeyURLs = []string{"https://from-file.example/k"}
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if len(cfg.OpenBao.AdditionalPublicKeyURLs) != 0 {
		t.Errorf("additional_public_key_urls after [] = %q, want empty", cfg.OpenBao.AdditionalPublicKeyURLs)
	}

	t.Setenv("GELATO_OPENBAO_ADDITIONAL_PUBLIC_KEY_URLS", "https://a.example/k,https://b.example/k")
	if err := DefaultConfig().ParseEnv(); err == nil || !strings.Contains(err.Error(), "JSON array") {
		t.Errorf("ParseEnv() with a comma-separated list = %v, want a JSON array error", err)
	}

	// null must not silently empty a list set in the configuration file.
	for _, value := range []string{"null", `["https://a.example/k",null]`} {
		t.Setenv("GELATO_OPENBAO_ADDITIONAL_PUBLIC_KEY_URLS", value)
		cfg = DefaultConfig()
		cfg.OpenBao.AdditionalPublicKeyURLs = []string{"https://from-file.example/k"}
		if err := cfg.ParseEnv(); err == nil || !strings.Contains(err.Error(), "null") {
			t.Errorf("ParseEnv() with %s = %v, want a null error", value, err)
		}
	}
}

func TestEnabledNATSAndRemotePushRequirePositiveDurations(t *testing.T) {
	is := is.New(t)
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.NATS.Enabled = true
	cfg.NATS.RequestMaxSkew = 0
	is.True(cfg.Validate() != nil)

	cfg.NATS.RequestMaxSkew = time.Minute
	cfg.RemotePush.Enabled = true
	cfg.RemotePush.Timeout = 0
	is.True(cfg.Validate() != nil)

	cfg.RemotePush.Timeout = time.Minute
	is.NoErr(cfg.Validate())
}

func TestRemoteFetchTimeout(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.RemoteFetch.Timeout; got != 10*time.Minute {
		t.Errorf("default remote_fetch.timeout = %s, want 10m", got)
	}

	// A configuration without the setting gets the default.
	cfg.RemoteFetch.Timeout = 0
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.RemoteFetch.Timeout; got != DefaultRemoteFetchTimeout {
		t.Errorf("remote_fetch.timeout from zero = %s, want %s", got, DefaultRemoteFetchTimeout)
	}

	cfg.RemoteFetch.Timeout = -time.Second
	if err := cfg.Validate(); err == nil {
		t.Error("Validate() with a negative remote_fetch.timeout: expected error")
	}
	// A configuration that was not validated still has a limit.
	if got := (RemoteFetchConfig{}).Limit(); got != DefaultRemoteFetchTimeout {
		t.Errorf("Limit() of an unset timeout = %s, want %s", got, DefaultRemoteFetchTimeout)
	}
	if got := (RemoteFetchConfig{Timeout: time.Second}).Limit(); got != time.Second {
		t.Errorf("Limit() of 1s = %s, want 1s", got)
	}

	t.Setenv("GELATO_REMOTE_FETCH_TIMEOUT", "90s")
	cfg = DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.RemoteFetch.Timeout; got != 90*time.Second {
		t.Errorf("remote_fetch.timeout from GELATO_REMOTE_FETCH_TIMEOUT = %s, want 1m30s", got)
	}
}

func TestValidateClientStrictHostKeyChecking(t *testing.T) {
	for _, tt := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", StrictHostKeyCheckingAcceptNew, false},
		{"accept-new", StrictHostKeyCheckingAcceptNew, false},
		{"yes", StrictHostKeyCheckingYes, false},
		// "no" and "off" accept any host key; "ask" needs a terminal.
		{"no", "", true},
		{"ask", "", true},
		{"off", "", true},
	} {
		cfg := DefaultConfig()
		cfg.DataPath = t.TempDir()
		cfg.SSH.ClientStrictHostKeyChecking = tt.in
		err := cfg.Validate()
		if tt.wantErr {
			if err == nil {
				t.Errorf("Validate() with %q: expected error", tt.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("Validate() with %q: %v", tt.in, err)
		}
		if cfg.SSH.ClientStrictHostKeyChecking != tt.want {
			t.Errorf("Validate() with %q = %q, want %q", tt.in, cfg.SSH.ClientStrictHostKeyChecking, tt.want)
		}
	}
}

func TestParseClientStrictHostKeyCheckingEnv(t *testing.T) {
	t.Setenv("GELATO_DATA_PATH", t.TempDir())
	t.Setenv("GELATO_SSH_CLIENT_STRICT_HOST_KEY_CHECKING", "yes")
	cfg := DefaultConfig()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.SSH.ClientStrictHostKeyChecking; got != StrictHostKeyCheckingYes {
		t.Errorf("ClientStrictHostKeyChecking = %q, want %q", got, StrictHostKeyCheckingYes)
	}
}

func TestValidateRejectsUnquotableDataPath(t *testing.T) {
	for _, dp := range []string{`/data/"quoted"`, "/data/line\nbreak", "/data/cr\r"} {
		cfg := DefaultConfig()
		cfg.DataPath = dp
		if err := cfg.Validate(); err == nil {
			t.Errorf("Validate() accepted data path %q", dp)
		}
	}

	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir() + "/Application Support/gelato"
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() rejected a data path with spaces: %v", err)
	}
}

func TestValidateParsesAllowedHosts(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	if len(cfg.SSH.AllowedHosts()) != 0 {
		t.Fatal("allowed hosts parsed before Validate")
	}

	cfg.SSH.ClientAllowedHosts = []string{"git.internal.example", "", "10.0.0.0/8:2222", " "}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.SSH.ClientAllowedHosts; len(got) != 2 {
		t.Errorf("blank entries kept: %q", got)
	}
	if got := cfg.SSH.AllowedHosts(); len(got) != 2 {
		t.Errorf("parsed %d entries, want 2", len(got))
	}
	if err := cfg.SSH.AllowedHosts().Match("git.internal.example", ""); err != nil {
		t.Errorf("parsed entries do not match their own host: %v", err)
	}

	cfg.SSH.ClientAllowedHosts = []string{"10.0.0.0/99"}
	if err := cfg.Validate(); err == nil {
		t.Error("Validate() accepted an invalid network")
	}
}

// TestAllowedHostsSurviveEnvironAndConfigFile checks that the allowed hosts
// reach a hook process, which reads them from the environment the server
// hands it, and survive a round trip through the written configuration file.
func TestAllowedHostsSurviveEnvironAndConfigFile(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.SSH.ClientAllowedHosts = []string{"git.internal.example", "10.0.0.0/8:2222"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}

	for _, e := range cfg.Environ() {
		if name, value, ok := strings.Cut(e, "="); ok && strings.HasPrefix(name, "SOFT_SERVE_") {
			t.Setenv(name, value)
		}
	}
	fromEnv := DefaultConfig()
	if err := fromEnv.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if got, want := fromEnv.SSH.ClientAllowedHosts, cfg.SSH.ClientAllowedHosts; !slices.Equal(got, want) {
		t.Errorf("allowed hosts from Environ() = %q, want %q", got, want)
	}

	if err := cfg.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	fromFile := &Config{DataPath: cfg.DataPath}
	if err := fromFile.ParseFile(); err != nil {
		t.Fatal(err)
	}
	if got, want := fromFile.SSH.ClientAllowedHosts, cfg.SSH.ClientAllowedHosts; !slices.Equal(got, want) {
		t.Errorf("allowed hosts from the configuration file = %q, want %q", got, want)
	}
}

// TestValidateRefusesMalformedAllowedHosts checks at configuration load that
// an allowed host written with an explicit empty port or with text after a
// closing bracket is refused, while the same host with no port loads.
func TestValidateRefusesMalformedAllowedHosts(t *testing.T) {
	for _, tt := range []struct {
		entry string
		ok    bool
	}{
		{"git.internal.example", true},
		{"git.internal.example:2222", true},
		{"[fd00::1]", true},
		{"[fd00::/8]:22", true},
		{"git.internal.example:", false},
		{"[fd00::1]:", false},
		{"[fd00::1]x", false},
		{"[fd00::/8]:22x", false},
	} {
		cfg := DefaultConfig()
		cfg.DataPath = t.TempDir()
		cfg.SSH.ClientAllowedHosts = []string{tt.entry}
		err := cfg.Validate()
		if tt.ok && err != nil {
			t.Errorf("Validate() with %q: %v, want it loaded", tt.entry, err)
		}
		if !tt.ok && err == nil {
			t.Errorf("Validate() with %q loaded, want an error", tt.entry)
		}
	}
}

// TestLFSMaxObjectBytes checks the LFS object size limit: its default, a
// value from the environment, zero (as a configuration file from before
// the setting leaves it) taken as the default, a negative value refused, and
// a value larger than the postgres database records refused with that
// driver only.
func TestLFSMaxObjectBytes(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.LFS.MaxObjectBytes; got != 1<<30 {
		t.Errorf("default = %d, want %d", got, 1<<30)
	}

	t.Setenv("GELATO_LFS_MAX_OBJECT_BYTES", "4096")
	fromEnv := DefaultConfig()
	if err := fromEnv.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if got := fromEnv.LFS.MaxObjectBytes; got != 4096 {
		t.Errorf("from the environment = %d, want 4096", got)
	}

	zero := &Config{DataPath: t.TempDir()}
	if err := zero.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := zero.LFS.MaxObjectBytes; got != DefaultLFSMaxObjectBytes {
		t.Errorf("zero became %d, want the default %d", got, DefaultLFSMaxObjectBytes)
	}

	negative := DefaultConfig()
	negative.DataPath = t.TempDir()
	negative.LFS.MaxObjectBytes = -1
	if err := negative.Validate(); err == nil {
		t.Error("Validate() accepted a negative limit")
	}

	for driver, ok := range map[string]bool{"sqlite": true, "postgres": false} {
		big := DefaultConfig()
		big.DataPath = t.TempDir()
		big.DB.Driver = driver
		big.LFS.MaxObjectBytes = MaxPostgresLFSObjectBytes + 1
		if err := big.Validate(); (err == nil) != ok {
			t.Errorf("Validate() with %s and a limit of %d: %v, want accepted %t", driver, big.LFS.MaxObjectBytes, err, ok)
		}
	}
}

// TestLFSMaxObjectBytesSurvivesEnvironAndConfigFile checks that the LFS
// object size limit reaches a hook process through the environment and
// survives a round trip through the written configuration file.
func TestLFSMaxObjectBytesSurvivesEnvironAndConfigFile(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.LFS.MaxObjectBytes = 12345
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}

	for _, e := range cfg.Environ() {
		if name, value, ok := strings.Cut(e, "="); ok && strings.HasPrefix(name, "SOFT_SERVE_") {
			t.Setenv(name, value)
		}
	}
	fromEnv := DefaultConfig()
	if err := fromEnv.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if got := fromEnv.LFS.MaxObjectBytes; got != 12345 {
		t.Errorf("limit from Environ() = %d, want 12345", got)
	}

	if err := cfg.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	fromFile := &Config{DataPath: cfg.DataPath}
	if err := fromFile.ParseFile(); err != nil {
		t.Fatal(err)
	}
	if got := fromFile.LFS.MaxObjectBytes; got != 12345 {
		t.Errorf("limit from the configuration file = %d, want 12345", got)
	}
}

func TestYAMLStringRoundTrips(t *testing.T) {
	long := strings.Repeat("a long path with spaces ", 20)
	for _, value := range []string{
		"", " leading and trailing ", `quote " and backslash \`, "tab\there",
		"line\nbreak", "crlf\r\n", "next line \u0085", "line separator \u2028", "paragraph separator \u2029",
		"bom \ufeff", "nul \x00", "# not a comment", "- not a list", "null", "true", "123", long,
	} {
		out := yamlString(value)
		if strings.Contains(out, "\n") {
			t.Errorf("yamlString(%q) = %q, want one line", value, out)
		}
		var got struct {
			K string `yaml:"k"`
		}
		if err := yaml.Unmarshal([]byte("k: "+out+"\n"), &got); err != nil {
			t.Errorf("yamlString(%q) = %q, which does not decode: %v", value, out, err)
			continue
		}
		if got.K != value {
			t.Errorf("yamlString(%q) = %q, which decodes to %q", value, out, got.K)
		}
	}
}
