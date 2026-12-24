package events

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/wyrd-company/gelato/pkg/config"
)

func TestConnectNATSDoesNotRepeatTheURL(t *testing.T) {
	_, err := ConnectNATS(&config.Config{NATS: config.NATSConfig{URL: "nats://bot:s3cret@localhost:42x2"}}, "test")
	if err == nil {
		t.Fatal("ConnectNATS() accepted the URL")
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("a password in %q", err)
	}
}

const testNonce = "test-nonce"

// login is what a client signs in with.
type login struct {
	JWT string `json:"jwt"`
	Sig string `json:"sig"`

	conn net.Conn
}

// natsServer accepts clients that speak the NATS protocol. It answers the
// logins that accept allows, refuses the others, and sends each on the channel.
func natsServer(t *testing.T, accept func(login) bool) (string, <-chan login) {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() }) //nolint:errcheck
	logins := make(chan login, 100)
	serve := func(conn net.Conn) {
		defer conn.Close() //nolint:errcheck
		fmt.Fprintf(conn, "INFO {\"max_payload\":1024,\"nonce\":%q}\r\n", testNonce)
		for lines := bufio.NewScanner(conn); lines.Scan(); {
			if text, ok := strings.CutPrefix(lines.Text(), "CONNECT "); ok {
				got := login{conn: conn}
				if err := json.Unmarshal([]byte(text), &got); err != nil {
					t.Error(err)
				}
				ok := accept(got)
				logins <- got
				if !ok {
					io.WriteString(conn, "-ERR 'Authorization Violation'\r\n") //nolint:errcheck
					return
				}
			}
			if lines.Text() == "PING" {
				io.WriteString(conn, "PONG\r\n") //nolint:errcheck
			}
		}
	}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return "nats://" + l.Addr().String(), logins
}

// newCreds returns the content of a .creds file with the given JWT, and its key.
func newCreds(t *testing.T, jwt string) (string, nkeys.KeyPair) {
	t.Helper()
	key, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := key.Seed()
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("-----BEGIN NATS USER JWT-----\n%s\n------END NATS USER JWT------\n\n-----BEGIN USER NKEY SEED-----\n%s\n------END USER NKEY SEED------\n", jwt, seed), key
}

func checkLogin(t *testing.T, logins <-chan login, jwt string, key nkeys.KeyPair) login {
	t.Helper()
	for {
		select {
		case got := <-logins:
			if got.JWT != jwt {
				continue // an attempt with the credentials from before
			}
			sig, err := base64.RawURLEncoding.DecodeString(got.Sig)
			if err != nil {
				t.Fatal(err)
			}
			if err := key.Verify([]byte(testNonce), sig); err != nil {
				t.Errorf("the signature is not from the key of the credentials: %v", err)
			}
			return got
		case <-time.After(30 * time.Second):
			t.Fatalf("no login with the JWT %q", jwt)
		}
	}
}

// TestConnectNATSWithCreds signs in with credentials from each source, and
// checks that the client takes up rotated ones after the server refused the
// old ones more often than the client accepts by default.
func TestConnectNATSWithCreds(t *testing.T) {
	file := filepath.Join(t.TempDir(), "gelato.creds")
	put := func(creds string) {
		if err := os.WriteFile(file, []byte(creds), 0o600); err != nil {
			t.Error(err)
		}
	}
	bao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		creds, err := os.ReadFile(file)
		if err != nil || r.URL.Path != "/v1/secret/data/gelato/nats" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"creds": string(creds)}}}) //nolint:errcheck
	}))
	t.Cleanup(bao.Close)

	for _, tt := range []struct {
		name  string
		creds config.NATSCredsConfig
	}{
		{"file", config.NATSCredsConfig{File: file}},
		{"OpenBao", config.NATSCredsConfig{Vault: config.VaultConfig{Address: bao.URL, Mount: "secret", Path: "gelato/nats", Key: "creds"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			oldCreds, oldKey := newCreds(t, "eyJold")
			newCreds, newKey := newCreds(t, "eyJnew")
			put(oldCreds)
			refusals := -1 // the first login is accepted
			url, logins := natsServer(t, func(l login) bool {
				if l.JWT == "eyJold" {
					if refusals++; refusals == 3 {
						put(newCreds)
					}
					return refusals == 0
				}
				return true
			})
			conn, err := ConnectNATS(&config.Config{
				OpenBao: config.OpenBaoConfig{AllowInsecureHTTP: true},
				NATS:    config.NATSConfig{URL: url, Creds: tt.creds},
			}, "test")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			checkLogin(t, logins, "eyJold", oldKey).conn.Close() //nolint:errcheck
			checkLogin(t, logins, "eyJnew", newKey)
		})
	}
}

// TestConnectNATSReportsOpenBaoErrors checks that a failed request to OpenBao
// is not taken for a wrong nats.url, though both are a *url.Error.
func TestConnectNATSReportsOpenBaoErrors(t *testing.T) {
	url, _ := natsServer(t, func(login) bool { return true })
	bao := httptest.NewTLSServer(http.NotFoundHandler()) // its certificate is not trusted
	t.Cleanup(bao.Close)
	_, err := ConnectNATS(&config.Config{NATS: config.NATSConfig{URL: url, Creds: config.NATSCredsConfig{
		Vault: config.VaultConfig{Address: bao.URL, Mount: "secret", Path: "gelato/nats", Key: "creds"},
	}}}, "test")
	if err == nil || !strings.Contains(err.Error(), "OpenBao secret secret/gelato/nats") || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("ConnectNATS() error = %v, want the certificate error from OpenBao", err)
	}
}

func TestConnectNATSRefusesBadCreds(t *testing.T) {
	url, logins := natsServer(t, func(login) bool { return true })
	creds, _ := newCreds(t, "eyJold")
	_, seed, _ := strings.Cut(creds, "\n\n")
	for _, tt := range []struct{ name, creds, want string }{
		{"no file", "", "no such file"},
		{"no seed", "eyJold", "no user NKey seed"},
		{"no JWT", seed, "no user JWT"},
		{"no blocks", "eyJold\n" + strings.Split(seed, "\n")[1] + "\n", "no user JWT"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "gelato.creds")
			if tt.creds != "" {
				if err := os.WriteFile(file, []byte(tt.creds), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := ConnectNATS(&config.Config{NATS: config.NATSConfig{URL: url, Creds: config.NATSCredsConfig{File: file}}}, "test")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ConnectNATS() error = %v, want %q", err, tt.want)
			}
			if len(logins) > 0 {
				t.Error("the client signed in")
			}
		})
	}
}
