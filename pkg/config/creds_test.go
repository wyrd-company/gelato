package config

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const vaultCreds = "nats: {creds: {vault: {address: \"https://openbao:8200\", path: gelato/nats}}}"

// TestCredsSources checks that each layer needs one whole source of NATS
// credentials, also when a higher layer replaces it.
func TestCredsSources(t *testing.T) {
	const incomplete = "needs nats.creds.vault.address and nats.creds.vault.path from the same source"
	for _, tt := range []struct{ name, file, env, flag, err string }{
		{name: "both", file: "nats: {creds: {file: a.creds, vault: {address: \"https://openbao\", path: p}}}", err: "cannot be set together with nats.creds.file"},
		{name: "both, replaced", file: "nats: {creds: {file: a.creds, vault: {address: \"https://openbao\", path: p}}}", flag: "--nats-creds-file=b.creds", err: "cannot be set together with nats.creds.file"},
		{name: "no path", file: "nats: {creds: {vault: {address: \"https://openbao\"}}}", err: "nats.creds.vault.address (FILE): " + incomplete},
		{name: "no address", file: "nats: {creds: {vault: {path: p}}}", err: "nats.creds.vault.path (FILE): " + incomplete},
		{name: "part from a variable", file: vaultCreds, env: "GELATO_NATS_CREDS_VAULT_PATH=other", err: "nats.creds.vault.path (GELATO_NATS_CREDS_VAULT_PATH): " + incomplete},
		{name: "default from a variable", file: vaultCreds, env: "GELATO_NATS_CREDS_VAULT_MOUNT=secret", err: "nats.creds.vault.mount (GELATO_NATS_CREDS_VAULT_MOUNT): " + incomplete},
		{name: "plain http", file: strings.Replace(vaultCreds, "https", "http", 1), err: "nats.creds.vault.address (FILE): \"http://openbao:8200\" must use https"},
		{name: "no socket", file: strings.Replace(vaultCreds, "https://openbao:8200", "unix://", 1), err: "names no socket"},
		{name: "slash", file: strings.Replace(vaultCreds, "gelato/nats", "/gelato/nats", 1), err: "nats.creds.vault.path (FILE): must not start or end with a slash"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			dir := t.TempDir()
			t.Setenv("GELATO_DATA_PATH", dir)
			file := writeFile(t, dir, FileName, tt.file+"\n")
			var args []string
			if tt.flag != "" {
				args = append(args, tt.flag)
			}
			if tt.env != "" {
				setenv(t, []string{tt.env})
			}
			wantAll(t, loadError(t, args...), strings.ReplaceAll(tt.err, "FILE", file+":1"))
		})
	}
}

// TestCredsAreReplacedWhole checks that a layer that sets credentials keeps
// nothing of those below it, and that a hook gets the same ones, by name.
func TestCredsAreReplacedWhole(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("GELATO_DATA_PATH", dir)
	writeFile(t, dir, FileName, "nats: {creds: {vault: {address: \"unix://run/bao.sock\", mount: kv, path: p, key: k, auth: {token: {file: token}}}}}\n")

	cfg := mustLoad(t)
	want := NATSCredsConfig{Vault: VaultConfig{
		Address: "unix://" + filepath.Join(dir, "run/bao.sock"), Mount: "kv", Path: "p", Key: "k",
		Auth: VaultAuthConfig{Token: VaultTokenConfig{File: filepath.Join(dir, "token")}},
	}}
	if cfg.NATS.Creds != want {
		t.Errorf("from the file: %+v, want %+v", cfg.NATS.Creds, want)
	}

	t.Setenv("GELATO_NATS_CREDS_VAULT_ADDRESS", "https://openbao:8200")
	t.Setenv("GELATO_NATS_CREDS_VAULT_PATH", "gelato/nats")
	cfg = mustLoad(t)
	want = NATSCredsConfig{Vault: VaultConfig{Address: "https://openbao:8200", Mount: "secret", Path: "gelato/nats", Key: "creds"}}
	if cfg.NATS.Creds != want {
		t.Errorf("from the environment: %+v, want %+v", cfg.NATS.Creds, want)
	}
	var b bytes.Buffer
	if err := cfg.Show(&b); err != nil {
		t.Fatal(err)
	}
	wantAll(t, b.String(), "address: https://openbao:8200 # GELATO_NATS_CREDS_VAULT_ADDRESS\n", "mount: secret # default\n")

	// The hook also inherits the server's variables, which name OpenBao.
	cfg = mustLoad(t, "--nats-creds-file=gelato.creds")
	want = NATSCredsConfig{File: filepath.Join(dir, "gelato.creds"), Vault: VaultConfig{Mount: "secret", Key: "creds"}}
	if cfg.NATS.Creds != want {
		t.Errorf("from a flag: %+v, want %+v", cfg.NATS.Creds, want)
	}
	env := cfg.Environ()
	if !slices.Contains(env, "GELATO_NATS_CREDS_FILE="+want.File) {
		t.Errorf("Environ() does not pass nats.creds.file on: %q", env)
	}
	setenv(t, env)
	hook, _, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if hook.NATS.Creds != want {
		t.Errorf("in a hook: %+v, want %+v", hook.NATS.Creds, want)
	}
}
