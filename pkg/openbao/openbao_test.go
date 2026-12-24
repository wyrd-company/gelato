package openbao

import (
	"context"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/config"
)

func write(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadSecretOverTLS(t *testing.T) {
	const body = `{"data": {"data": {"creds": "the creds", "number": 1}, "metadata": {"version": 1}}}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("X-Vault-Token") != "t0ken":
			http.Error(w, "s3cret detail", http.StatusForbidden)
		case r.URL.Path == "/v1/team/kv/data/gelato/nats":
			io.WriteString(w, body) //nolint:errcheck
		case r.URL.Path == "/v1/team/kv/data/moved":
			http.Redirect(w, r, "/v1/team/kv/data/gelato/nats", http.StatusTemporaryRedirect)
		case r.URL.Path == "/v1/team/kv/data/page":
			io.WriteString(w, "s3cret page") //nolint:errcheck
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	ca := write(t, "ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	trusted := config.OpenBaoConfig{CACertPath: ca}
	ref := func(path, key, token string) config.VaultConfig {
		return config.VaultConfig{
			Address: srv.URL, Mount: "team/kv", Path: path, Key: key,
			Auth: config.VaultAuthConfig{Token: config.VaultTokenConfig{File: write(t, "token", token)}},
		}
	}

	got, err := ReadSecret(context.Background(), trusted, ref("gelato/nats", "creds", "t0ken\n"))
	if err != nil || got != "the creds" {
		t.Fatalf("ReadSecret() = (%q, %v)", got, err)
	}

	for _, tt := range []struct {
		name string
		cfg  config.OpenBaoConfig
		ref  config.VaultConfig
		want string
	}{
		{"untrusted server", config.OpenBaoConfig{}, ref("gelato/nats", "creds", "t0ken"), "certificate"},
		{"wrong token", trusted, ref("gelato/nats", "creds", "other"), "403 Forbidden"},
		{"no secret", trusted, ref("absent", "creds", "t0ken"), "404 Not Found"},
		{"no key", trusted, ref("gelato/nats", "absent", "t0ken"), `no text under the key "absent"`},
		{"not text", trusted, ref("gelato/nats", "number", "t0ken"), `no text under the key "number"`},
		{"redirect", trusted, ref("moved", "creds", "t0ken"), "307 Temporary Redirect"},
		{"not JSON", trusted, ref("page", "creds", "t0ken"), "not a KV version 2 secret"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ReadSecret(context.Background(), tt.cfg, tt.ref)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ReadSecret() error = %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("the response is repeated in %q", err)
			}
		})
	}
}

// TestReadSecretOverSocket checks that a socket needs neither a token nor the
// TLS settings, and that the request does not go to a proxy.
func TestReadSecretOverSocket(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	dir, err := os.MkdirTemp("", "bao") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) }) //nolint:errcheck
	socket := filepath.Join(dir, "bao.sock")
	l, err := new(net.ListenConfig).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { //nolint:gosec
		if _, ok := r.Header["X-Vault-Token"]; ok || r.RequestURI != "/v1/secret/data/gelato/nats" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		io.WriteString(w, `{"data": {"data": {"creds": "the creds"}}}`) //nolint:errcheck
	})}
	go srv.Serve(l)                   //nolint:errcheck
	t.Cleanup(func() { srv.Close() }) //nolint:errcheck

	got, err := ReadSecret(context.Background(), config.OpenBaoConfig{CACertPath: filepath.Join(dir, "absent.pem")},
		config.VaultConfig{Address: "unix://" + socket, Mount: "secret", Path: "gelato/nats", Key: "creds"})
	if err != nil || got != "the creds" {
		t.Fatalf("ReadSecret() = (%q, %v)", got, err)
	}
}
