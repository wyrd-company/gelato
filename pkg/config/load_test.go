package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"gopkg.in/yaml.v3"
)

const (
	keyA = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINMwLvyV3ouVrTysUYGoJdl5Vgn5BACKov+n9PlzfPwH"
	keyB = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFxIobhwtfdwN7m1TFt9wx3PsfvcAkISGPxmbmbauST8"
)

// clearEnv removes the variables Gelato reads until the test ends.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name == envNoColor || strings.HasPrefix(name, EnvPrefix) || strings.HasPrefix(name, CompatEnvPrefix) {
			t.Setenv(name, "") // restores the variable at the end
			os.Unsetenv(name)  //nolint:errcheck
		}
	}
}

func setenv(t *testing.T, env []string) {
	t.Helper()
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		t.Setenv(name, value)
	}
}

func parseFlags(t *testing.T, args ...string) *Flags {
	t.Helper()
	var f Flags
	set := pflag.NewFlagSet("gelato", pflag.ContinueOnError)
	f.Register(set)
	if err := set.Parse(args); err != nil {
		t.Fatal(err)
	}
	return &f
}

func mustLoad(t *testing.T, args ...string) *Config {
	t.Helper()
	cfg, _, err := Load(parseFlags(t, args...))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// writeFile writes a configuration file and returns its path.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// sameSettings fails when a setting differs between got and want.
func sameSettings(t *testing.T, got, want *Config) {
	t.Helper()
	g, w := reflect.ValueOf(got).Elem(), reflect.ValueOf(want).Elem()
	for _, s := range settings {
		if g, w := formatText(g.FieldByIndex(s.index).Interface()), formatText(w.FieldByIndex(s.index).Interface()); g != w {
			t.Errorf("%s = %s, want %s", s.Key, g, w)
		}
	}
}

// wantAll fails unless text contains each of want.
func wantAll(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("no %q in:\n%s", w, text)
		}
	}
}

// TestSchemaMatchesConfig checks that the schema gives each setting the type
// and default that Config has. The package does not load when their keys
// differ.
func TestSchemaMatchesConfig(t *testing.T) {
	clearEnv(t)
	defaults := reflect.ValueOf(DefaultConfig()).Elem()
	for _, s := range settings {
		want := defaults.FieldByIndex(s.index).Interface()
		v, _, err := s.parseText(s.DefaultText(), false)
		if err != nil {
			t.Errorf("%s: the default in the schema: %v", s.Key, err)
			continue
		}
		got := reflect.New(reflect.TypeFor[Config]()).Interface().(*Config)
		if err := s.assign(got, v); err != nil {
			t.Errorf("%s: %v", s.Key, err)
			continue
		}
		field := reflect.ValueOf(got).Elem().FieldByIndex(s.index).Interface()
		if formatText(field) != formatText(want) {
			t.Errorf("%s: the default is %v in the schema and %v in DefaultConfig", s.Key, field, want)
		}
		l := newLayer()
		l.values[s.Key] = value{v, "schema"}
		l.check()
		if len(l.errs) > 0 {
			t.Errorf("%s: the schema refuses its own default: %v", s.Key, l.errs)
		}
	}
}

// TestPrecedence sets one setting in every source, and takes the sources
// away from the highest precedence down.
func TestPrecedence(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	file := writeFile(t, dir, FileName, "name: file\n")
	t.Setenv("SOFT_SERVE_NAME", "compat")
	t.Setenv("GELATO_NAME", "env")

	if got := mustLoad(t, "--name", "flag").Name; got != "flag" {
		t.Errorf("name = %q, want the flag's", got)
	}
	if got := mustLoad(t).Name; got != "env" {
		t.Errorf("name = %q, want GELATO_NAME's", got)
	}
	os.Unsetenv("GELATO_NAME") //nolint:errcheck
	if got := mustLoad(t).Name; got != "compat" {
		t.Errorf("name = %q, want SOFT_SERVE_NAME's", got)
	}
	os.Unsetenv("SOFT_SERVE_NAME") //nolint:errcheck
	if got := mustLoad(t).Name; got != "file" {
		t.Errorf("name = %q, want the file's", got)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if got := mustLoad(t).Name; got != "Gelato" {
		t.Errorf("name = %q, want the default", got)
	}
}

// TestExplicitZeroValuesOverride checks that false, 0, "" and [] replace a
// value from a lower source, and that a source left out does not.
func TestExplicitZeroValuesOverride(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	writeFile(t, dir, FileName, `
ssh:
  enabled: true
  idle-timeout: 5m
  client-allowed-hosts: [git.example]
git:
  max-connections: 7
log:
  path: /tmp/gelato.log
`)
	check := func(source string, cfg *Config) {
		t.Helper()
		if cfg.SSH.Enabled || cfg.SSH.IdleTimeout != 0 || len(cfg.SSH.ClientAllowedHosts) != 0 || cfg.Git.MaxConnections != 0 || cfg.Log.Path != "" {
			t.Errorf("%s: zero values did not replace the file's: %+v %+v %+v", source, cfg.SSH, cfg.Git, cfg.Log)
		}
	}
	check("flags", mustLoad(t, "--ssh-enabled=false", "--ssh-idle-timeout=0", "--ssh-client-allowed-hosts=[]", "--git-max-connections=0", "--log-path="))

	cfg := mustLoad(t)
	if !cfg.SSH.Enabled || cfg.SSH.IdleTimeout != 5*time.Minute || len(cfg.SSH.ClientAllowedHosts) != 1 || cfg.Git.MaxConnections != 7 || cfg.Log.Path != "/tmp/gelato.log" {
		t.Errorf("sources left out changed the file's values: %+v %+v %+v", cfg.SSH, cfg.Git, cfg.Log)
	}

	setenv(t, []string{"GELATO_SSH_ENABLED=false", "GELATO_SSH_IDLE_TIMEOUT=0", "GELATO_SSH_CLIENT_ALLOWED_HOSTS=[]", "GELATO_GIT_MAX_CONNECTIONS=0", "GELATO_LOG_PATH="})
	check("environment", mustLoad(t))
}

// TestExplicitFileMustExist checks that a file named by a flag or a variable
// is read instead of the one in the data path, and must exist.
func TestExplicitFileMustExist(t *testing.T) {
	for _, source := range []string{"--config", "-c", "GELATO_CONFIG", "GELATO_CONFIG_LOCATION", "SOFT_SERVE_CONFIG_LOCATION"} {
		t.Run(source, func(t *testing.T) {
			clearEnv(t)
			dir := t.TempDir()
			t.Setenv("GELATO_DATA_PATH", dir)
			writeFile(t, dir, FileName, "name: data path\n")
			name := func(path string) []string {
				if strings.HasPrefix(source, "-") {
					return []string{source, path}
				}
				t.Setenv(source, path)
				return nil
			}

			cfg, warnings, err := Load(parseFlags(t, name("testdata/config.yml")...))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Name != "Test server name" || !filepath.IsAbs(cfg.File()) {
				t.Errorf("read name %q from %q", cfg.Name, cfg.File())
			}
			if deprecated := strings.HasSuffix(source, "LOCATION"); deprecated != (len(warnings) == 1) {
				t.Errorf("warnings = %q", warnings)
			} else if deprecated {
				wantAll(t, warnings[0], source, "GELATO_CONFIG ")
			}

			_, _, err = Load(parseFlags(t, name(filepath.Join(dir, "missing.yml"))...))
			if err == nil {
				t.Fatal("Load() accepted a missing file")
			}
			wantAll(t, err.Error(), "missing.yml", "no such file")
		})
	}
}

func TestFlagWinsOverConfigVariable(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	t.Setenv("GELATO_CONFIG", filepath.Join(dir, "missing.yml"))
	if got := mustLoad(t, "--config", "testdata/config.yml").Name; got != "Test server name" {
		t.Errorf("name = %q, want the one in the file that --config names", got)
	}
}

// TestLegacyFile loads the config.yaml that Gelato 0.2.0 wrote, and checks
// that it gives the defaults, with a warning that names each replacement.
func TestLegacyFile(t *testing.T) {
	clearEnv(t)
	data, err := os.ReadFile("testdata/legacy-config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	want := mustLoad(t)
	writeFile(t, dir, "config.yaml", string(data))

	cfg, warnings, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	sameSettings(t, cfg, want)
	all := strings.Join(warnings, "\n")
	wantAll(t, all,
		"config.yaml is deprecated; rename it to config.yml",
		"ssh.listen_addr is deprecated; use ssh.listen-addr",
		"http.cors.allowed_headers is deprecated; use http.cors.allowed-headers",
		"remote_push is deprecated; use remote-push",
		"a number of seconds in ssh.idle-timeout is deprecated; use 600s",
	)
	var old yaml.Node
	if err := yaml.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	// Two warnings are about a number of seconds, and two about no value.
	if n := strings.Count(all, "is deprecated; use ") - 4; n != countUnderscoreKeys(old.Content[0]) {
		t.Errorf("%d warnings for %d keys with underscores:\n%s", n, countUnderscoreKeys(old.Content[0]), all)
	}

	// config.yml wins, and the old file is not ignored in silence.
	writeFile(t, dir, FileName, "name: new\n")
	cfg, warnings, err = Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Name != "new" || len(warnings) != 1 || !strings.Contains(warnings[0], "config.yaml is not read") {
		t.Errorf("with both files: name %q, warnings %q", cfg.Name, warnings)
	}
}

func countUnderscoreKeys(node *yaml.Node) int {
	var n int
	for i := 0; node.Kind == yaml.MappingNode && i < len(node.Content); i += 2 {
		if strings.Contains(node.Content[i].Value, "_") {
			n++
		}
		n += countUnderscoreKeys(node.Content[i+1])
	}
	return n
}

// TestCompatVariables checks that each SOFT_SERVE_ variable still works, with
// a warning that names its replacement.
func TestCompatVariables(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	setenv(t, []string{
		"SOFT_SERVE_DATA_PATH=" + dir,
		"SOFT_SERVE_SSH_IDLE_TIMEOUT=90",
		"SOFT_SERVE_HTTP_CORS_ALLOWED_METHODS=GET,POST",
		"SOFT_SERVE_LOG_PATH=", // empty counts as not set
		"SOFT_SERVE_REPO_NAME=x",
	})
	writeFile(t, dir, FileName, "log:\n  path: /tmp/gelato.log\n")
	cfg, warnings, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataPath != dir || cfg.SSH.IdleTimeout != 90*time.Second || !slices.Equal(cfg.HTTP.CORS.AllowedMethods, []string{"GET", "POST"}) || cfg.Log.Path != "/tmp/gelato.log" {
		t.Errorf("got %+v", cfg)
	}
	all := strings.Join(warnings, "\n")
	wantAll(t, all, "SOFT_SERVE_DATA_PATH is deprecated; use GELATO_DATA_PATH", "use GELATO_SSH_IDLE_TIMEOUT", "use 90s", "use GELATO_HTTP_CORS_ALLOWED_METHODS", `use ["GET","POST"]`)
	if len(warnings) != 5 {
		t.Errorf("%d warnings, want 5:\n%s", len(warnings), all)
	}
}

// TestListEncoding checks the JSON and the deprecated form of a list, whose
// first item can also start with a bracket.
func TestListEncoding(t *testing.T) {
	for _, tt := range []struct {
		text       string
		want       []string
		deprecated bool
		err        string
	}{
		{text: `["a.example","10.0.0.0/8:22"]`, want: []string{"a.example", "10.0.0.0/8:22"}},
		{text: `[]`, want: []string{}},
		{text: `a.example,b.example:22`, want: []string{"a.example", "b.example:22"}, deprecated: true},
		{text: `[::1/128]:22,b.example`, want: []string{"[::1/128]:22", "b.example"}, deprecated: true},
		{text: `["a.example"`, err: "want a JSON array"},
		{text: `null`, err: "not null"},
		{text: `[null]`, err: "item 0 is null"},
	} {
		t.Run(tt.text, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("GELATO_DATA_PATH", t.TempDir())
			t.Setenv("GELATO_SSH_CLIENT_ALLOWED_HOSTS", tt.text)
			cfg, warnings, err := Load(nil)
			if tt.err != "" {
				if err == nil {
					t.Fatal("Load() accepted the list")
				}
				wantAll(t, err.Error(), tt.err, "GELATO_SSH_CLIENT_ALLOWED_HOSTS")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.SSH.ClientAllowedHosts, tt.want) {
				t.Errorf("got %q, want %q", cfg.SSH.ClientAllowedHosts, tt.want)
			}
			if tt.deprecated != (len(warnings) == 1) {
				t.Errorf("warnings = %q", warnings)
			}
		})
	}

	clearEnv(t)
	if _, _, err := Load(parseFlags(t, "--ssh-client-allowed-hosts=a.example,b.example")); err == nil {
		t.Error("a flag accepted a list with commas")
	}
}

// TestLoadReportsEveryProblem checks that one run names each mistake with
// its key, its source and what was expected, also when a higher source sets
// the same key.
func TestLoadReportsEveryProblem(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	writeFile(t, dir, FileName, `name: ok
auth_token: x
ssh:
  listen-addr: ":1"
  listen_addr: ":2"
  port: 22
  max-timeout: soon
git:
  max-connections: many
log:
  format: xml
stats: true
`)
	t.Setenv("GELATO_GIT_MAX_CONNECTIONS", "3")
	t.Setenv("GELATO_NATS_ENABLED", "maybe")
	t.Setenv("GELATO_DB_DATA_SOURCE", "")
	_, _, err := Load(nil)
	if err == nil {
		t.Fatal("Load() accepted the file")
	}
	file := filepath.Join(dir, FileName)
	wantAll(t, err.Error(),
		file+`:2: unknown key "auth_token"`,
		file+`:5: ssh.listen-addr is set twice`,
		file+`:6: unknown key "ssh.port"`,
		"ssh.max-timeout ("+file+`:7): want a duration such as 90s, 5m or 1h30m, got "soon"`,
		"git.max-connections ("+file+`:9): want a whole number, got "many"`,
		"log.format ("+file+`:11): want one of json, logfmt, text, got "xml"`,
		file+`:12: want keys and values in "stats"`,
		`nats.enabled (GELATO_NATS_ENABLED): want true or false, got "maybe"`,
		"db.data-source (GELATO_DB_DATA_SOURCE): must not be empty",
	)
}

// TestLoadNamesTheSourceOfAnInvalidCombination checks the errors found in
// the settings in effect.
func TestLoadNamesTheSourceOfAnInvalidCombination(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	writeFile(t, dir, FileName, "openbao:\n  enabled: true\n  public-key-url: http://openbao/k\n")
	t.Setenv("GELATO_NATS_ENABLED", "true")
	_, _, err := Load(parseFlags(t, "--nats-request-max-skew=0"))
	if err == nil {
		t.Fatal("Load() accepted the settings")
	}
	wantAll(t, err.Error(), "openbao.public-key-url ("+filepath.Join(dir, FileName)+":3): ", "must use https", "nats.request-max-skew (--nats-request-max-skew): must be greater than zero")

	// A higher source repairs the combination.
	mustLoad(t, "--openbao-allow-insecure-http")
}

// TestAdminKeyPaths checks that a key file is found in the home directory and
// in the working directory.
func TestAdminKeyPaths(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	writeFile(t, home, "admin.pub", keyB+"\n")
	writeFile(t, dir, FileName, "initial-admin-keys: [~/admin.pub, testdata/k1.pub]\n")
	if got := mustLoad(t).InitialAdminKeys; !slices.Equal(got, []string{keyB, keyA}) {
		t.Errorf("admin keys = %q, want the ones in ~/admin.pub and testdata/k1.pub", got)
	}
}

func TestDataPathInFile(t *testing.T) {
	clearEnv(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := writeFile(t, dir, "gelato.yml", "data-path: store\nssh:\n  key-path: keys/host\n")
	cfg := mustLoad(t, "--config", file)
	if want := filepath.Join(dir, "store"); cfg.DataPath != want || cfg.SSH.KeyPath != filepath.Join(want, "keys/host") {
		t.Errorf("data path %q, key path %q; want them in %q", cfg.DataPath, cfg.SSH.KeyPath, want)
	}
	other := t.TempDir()
	if got := mustLoad(t, "--config", file, "--data-path", other).DataPath; got != other {
		t.Errorf("data path %q, want the flag's %q", got, other)
	}
}

func TestHomeInPaths(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := mustLoad(t, "--data-path=~/gelato", "--ssh-key-path=~/key")
	if cfg.DataPath != filepath.Join(home, "gelato") || cfg.SSH.KeyPath != filepath.Join(home, "key") {
		t.Errorf("data path %q, key path %q; want them in %q", cfg.DataPath, cfg.SSH.KeyPath, home)
	}
}

// TestUnknownHomeIsReported checks that a path that needs the home directory
// is refused when that directory is not known, and no other path is.
func TestUnknownHomeIsReported(t *testing.T) {
	clearEnv(t)
	t.Setenv("HOME", "")
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	mustLoad(t, "--log-path=/tmp/~/gelato.log", "--ssh-key-path=key")

	const problem = "starts with ~/, but the home directory is not known: "
	for _, key := range []string{"data-path", "ssh.key-path", "ssh.client-key-path", "http.tls-key-path", "http.tls-cert-path", "openbao.ca-cert-path", "log.path"} {
		s, _ := findSetting(key)
		err := loadError(t, "--"+s.Flag()+"=~/x")
		wantAll(t, err, key+" (--"+s.Flag()+"): "+problem)
		if strings.Count(err, problem) != 1 {
			t.Errorf("%s is reported more than once:\n%s", key, err)
		}
	}
	wantAll(t, loadError(t, "--config=~/config.yml"), "--config: "+problem)
	wantAll(t, loadError(t, "--data-path=~/gelato", "--log-path=~/gelato.log"), "data-path (--data-path): "+problem, "log.path (--log-path): "+problem)

	// A higher source that needs no home directory settles the matter.
	file := writeFile(t, dir, "gelato.yml", "data-path: ~/gelato\ninitial-admin-keys: [testdata/k1.pub, ~/admin.pub]\ndb: {data-source: ~/gelato.db}\n")
	t.Setenv("GELATO_CONFIG", file)
	os.Unsetenv("GELATO_DATA_PATH") //nolint:errcheck
	wantAll(t, loadError(t),
		"data-path ("+file+":1): "+problem,
		"initial-admin-keys ("+file+":2): item 1 "+problem,
		"db.data-source ("+file+":3): "+problem,
	)
	t.Setenv("GELATO_DB_DATA_SOURCE", "gelato.db")
	mustLoad(t, "--data-path", dir, "--initial-admin-keys=[]")
}

// TestAdminKeysReplaceTheFile checks that a higher source replaces the admin
// keys in the file, and says so when a deprecated file holds them, because
// earlier versions combined the two.
func TestAdminKeysReplaceTheFile(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	t.Setenv("GELATO_INITIAL_ADMIN_KEYS", `["testdata/k1.pub"]`)
	for _, tt := range []struct {
		key  string
		warn bool
	}{{"initial_admin_keys", true}, {"initial-admin-keys", false}} {
		writeFile(t, dir, FileName, fmt.Sprintf("%s:\n  - %s\n", tt.key, keyB))
		cfg, warnings, err := Load(nil)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(cfg.InitialAdminKeys, []string{keyA}) {
			t.Errorf("%s: admin keys = %q, want only the environment's", tt.key, cfg.InitialAdminKeys)
		}
		if got := strings.Contains(strings.Join(warnings, "\n"), "replaces the list"); got != tt.warn {
			t.Errorf("%s: warnings = %q", tt.key, warnings)
		}
	}
}

// TestEnvironGivesHooksTheSameConfiguration checks that a hook, which gets
// flags and files only through the environment, ends up with the server's
// settings and warns about nothing.
func TestEnvironGivesHooksTheSameConfiguration(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	cfg := mustLoad(t, "--data-path", dir, "--name=a,b", `--initial-admin-keys=["`+keyA+`","`+keyB+`"]`, "--ssh-max-timeout=90m", "--verbose", "--http-public-url=https://git.example/")
	setenv(t, cfg.Environ())
	hook, warnings, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) > 0 {
		t.Errorf("warnings = %q", warnings)
	}
	if want := filepath.Join(dir, "log", "hooks.log"); hook.Log.Path != want {
		t.Errorf("hook log = %q, want %q", hook.Log.Path, want)
	}
	hook.Log.Path = ""
	sameSettings(t, hook, cfg)
	if setenv(t, []string{"GELATO_LOG_PATH=/tmp/x.log"}); !slices.Contains(mustLoad(t).Environ(), "GELATO_LOG_PATH=/tmp/x.log") {
		t.Error("Environ() does not pass log.path on")
	}
}

// TestShow checks that the output names each source, hides passwords and is
// itself a valid configuration file once the hidden data source is filled in.
func TestShow(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	file := writeFile(t, dir, FileName, "db:\n  driver: postgres\n  data-source: postgres://gelato:s3cret@db/gelato\nssh:\n  client-allowed-hosts: [git.example]\n")
	t.Setenv("GELATO_NATS_URL", "nats://bot:s3cret@nats:4222")
	cfg := mustLoad(t, "--http-public-url=https://bao:s3cret@git.example", "--name=x")
	var b bytes.Buffer
	if err := cfg.Show(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	wantAll(t, out,
		"name: x # --name\n",
		"  data-source: <redacted> # "+file+":3\n",
		"  url: <redacted> # GELATO_NATS_URL\n",
		"  public-url: <redacted> # --http-public-url\n",
		"      - <redacted> # http.public-url\n",
		"  client-allowed-hosts: # "+file+":5\n",
		"  idle-timeout: 10m # default\n",
	)
	if strings.Contains(out, "s3cret") {
		t.Errorf("a password in:\n%s", out)
	}
	filled := strings.NewReplacer(
		"data-source: <redacted>", "data-source: postgres://db/gelato",
		"public-url: <redacted>", "public-url: https://git.example",
		"- <redacted>", "- https://git.example",
	).Replace(out)
	if err := ValidateYAML([]byte(filled)); err != nil {
		t.Errorf("the output is not a valid configuration file: %v\n%s", err, out)
	}
}

func TestSecretsHaveNoFlag(t *testing.T) {
	set := pflag.NewFlagSet("gelato", pflag.ContinueOnError)
	new(Flags).Register(set)
	for _, name := range []string{"db-data-source", "nats-url"} {
		if set.Lookup(name) != nil {
			t.Errorf("--%s exists; a command line can be read by other users", name)
		}
	}
	if set.Lookup("ssh-listen-addr") == nil {
		t.Error("no --ssh-listen-addr")
	}
}

// TestGeneratedFileIsValid checks that the file `gelato serve` writes
// matches the schema and changes no default.
func TestGeneratedFileIsValid(t *testing.T) {
	clearEnv(t)
	text := newConfigFile(DefaultConfig())
	if err := ValidateYAML([]byte(text)); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	want := mustLoad(t)
	writeFile(t, dir, FileName, text)
	sameSettings(t, mustLoad(t), want)
}

func TestValidateYAMLRefusesDeprecatedNames(t *testing.T) {
	if err := ValidateYAML([]byte("ssh:\n  listen_addr: ':22'\n")); err == nil {
		t.Error("ValidateYAML() accepted a deprecated key")
	}
}
