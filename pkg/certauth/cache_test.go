package certauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/config"
	"golang.org/x/crypto/ssh"
)

func TestVerifyCertificate(t *testing.T) {
	_, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ssh.NewSignerFromKey(caKey)
	if err != nil {
		t.Fatal(err)
	}
	userKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := ssh.NewPublicKey(userKey)
	if err != nil {
		t.Fatal(err)
	}

	cache := newTestCache(t, config.OpenBaoConfig{Enabled: true, PublicKeyURL: "https://openbao.example/v1/ssh/public_key"})
	cache.keys = []ssh.PublicKey{ca.PublicKey()}
	for _, tt := range []struct {
		name            string
		criticalOptions map[string]string
		wantError       string
	}{
		{
			name: "explicit principal",
		},
		{
			name:            "unrestricted source-address",
			criticalOptions: map[string]string{"source-address": "0.0.0.0/0,::/0"},
			wantError:       `unsupported critical option "source-address"`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cert := &ssh.Certificate{
				Key:             publicKey,
				CertType:        ssh.UserCert,
				ValidPrincipals: []string{"user:alice"},
				ValidBefore:     ssh.CertTimeInfinity,
				Permissions: ssh.Permissions{
					CriticalOptions: tt.criticalOptions,
					Extensions:      map[string]string{"permit-pty": ""},
				},
			}
			if err := cert.SignCert(rand.Reader, ca); err != nil {
				t.Fatal(err)
			}

			identity, err := cache.VerifyCertificate(cert)
			if tt.wantError == "" {
				if err != nil || identity == nil || identity.Username() != "alice" {
					t.Fatalf("VerifyCertificate() = (%v, %v), want identity for alice", identity, err)
				}
			} else if identity != nil || err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("VerifyCertificate() = (%v, %v), want no identity and an error containing %q", identity, err, tt.wantError)
			}
		})
	}
}

func TestVerifyCertificateWithNoPrincipals(t *testing.T) {
	// OpenSSH signed this public test fixture with an empty principal list.
	// ssh.Certificate.SignCert now refuses to mint one.
	fixture, err := os.ReadFile("testdata/no-principals-cert.pub")
	if err != nil {
		t.Fatal(err)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(fixture)
	if err != nil {
		t.Fatal(err)
	}
	cert, ok := key.(*ssh.Certificate)
	if !ok || len(cert.ValidPrincipals) != 0 {
		t.Fatal("expected an SSH certificate with no principals")
	}
	cache := newTestCache(t, config.OpenBaoConfig{Enabled: true, PublicKeyURL: "https://openbao.example/v1/ssh/public_key"})
	cache.keys = []ssh.PublicKey{cert.SignatureKey}

	identity, err := cache.VerifyCertificate(cert)
	if identity != nil || err == nil || !strings.Contains(err.Error(), "empty principal") {
		t.Fatalf("VerifyCertificate() = (%v, %v), want no identity and an empty principal error", identity, err)
	}
}

func newTestCache(t *testing.T, cfg config.OpenBaoConfig) *AuthorityCache {
	t.Helper()
	cache, err := NewAuthorityCache(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return cache
}

func newTestCA(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func signTestCert(t *testing.T, ca ssh.Signer, user string) *ssh.Certificate {
	t.Helper()
	userKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(userKey)
	if err != nil {
		t.Fatal(err)
	}
	cert := &ssh.Certificate{
		Key:             pub,
		CertType:        ssh.UserCert,
		ValidPrincipals: []string{"user:" + user},
		ValidBefore:     ssh.CertTimeInfinity,
	}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	return cert
}

func authorizedKey(ca ssh.Signer) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(ca.PublicKey())))
}

// endpoint is an OpenBao public key endpoint whose answer a test changes
// between refreshes.
type endpoint struct {
	mu     sync.Mutex
	body   string
	status int
	delay  time.Duration
	hits   int
}

func (e *endpoint) set(status int, body string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status, e.body, e.delay = status, body, 0
}

func (e *endpoint) hang(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.delay = d
}

func (e *endpoint) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hits
}

func (e *endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	e.hits++
	status, body, delay := e.status, e.body, e.delay
	e.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// openbaoServer serves endpoints over TLS, as OpenBao would, and returns
// the server and a ca_cert_path that trusts its certificate.
func openbaoServer(t *testing.T, tlsConfig *tls.Config, endpoints map[string]http.Handler) (*httptest.Server, string) {
	t.Helper()
	mux := http.NewServeMux()
	for path, h := range endpoints {
		mux.Handle(path, h)
	}
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = tlsConfig
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, writeCertPEM(t, srv.Certificate().Raw)
}

func writeCertPEM(t *testing.T, der []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "openbao-ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// unrelatedCAPEM writes a self-signed certificate authority that signed
// nothing the test servers present.
func unrelatedCAPEM(t *testing.T) string {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "unrelated test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	return writeCertPEM(t, der)
}

func testContext(buf *bytes.Buffer) context.Context {
	return log.WithContext(context.Background(), log.New(buf))
}

// assertTrusts checks which of the CAs' certificates the cache accepts.
func assertTrusts(t *testing.T, cache *AuthorityCache, trusted, untrusted map[string]*ssh.Certificate) {
	t.Helper()
	for name, cert := range trusted {
		if _, err := cache.VerifyCertificate(cert); err != nil {
			t.Errorf("certificate signed by %s: VerifyCertificate() = %v, want accepted", name, err)
		}
	}
	for name, cert := range untrusted {
		if _, err := cache.VerifyCertificate(cert); !errors.Is(err, ErrUntrustedCert) {
			t.Errorf("certificate signed by %s: VerifyCertificate() = %v, want ErrUntrustedCert", name, err)
		}
	}
}

func TestRefreshTrustsCACertPath(t *testing.T) {
	ca := newTestCA(t)
	key := &endpoint{body: authorizedKey(ca) + "\n"}
	srv, caPath := openbaoServer(t, nil, map[string]http.Handler{"/v1/ssh/public_key": key})

	cache := newTestCache(t, config.OpenBaoConfig{
		Enabled:      true,
		PublicKeyURL: srv.URL + "/v1/ssh/public_key",
		CACertPath:   caPath,
	})
	if err := cache.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh() = %v, want nil", err)
	}
	assertTrusts(t, cache, map[string]*ssh.Certificate{"the served CA": signTestCert(t, ca, "alice")},
		map[string]*ssh.Certificate{"another CA": signTestCert(t, newTestCA(t), "mallory")})
}

func TestNewAuthorityCacheRefusesBadConfiguration(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, []byte("not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		cfg  config.OpenBaoConfig
		want string
	}{
		{"missing ca_cert_path", config.OpenBaoConfig{Enabled: true, PublicKeyURL: "https://openbao.example/k", CACertPath: filepath.Join(t.TempDir(), "absent.pem")}, "read openbao.ca-cert-path: "},
		{"ca_cert_path without certificates", config.OpenBaoConfig{Enabled: true, PublicKeyURL: "https://openbao.example/k", CACertPath: empty}, "openbao.ca-cert-path " + empty + " contains no PEM certificates"},
		{"http without allow_insecure_http", config.OpenBaoConfig{Enabled: true, PublicKeyURL: "http://openbao.example/k"}, "must use https"},
		{"additional http without allow_insecure_http", config.OpenBaoConfig{Enabled: true, PublicKeyURL: "https://openbao.example/k", AdditionalPublicKeyURLs: []string{"http://openbao.example/k2"}}, "must use https"},
		{"user information", config.OpenBaoConfig{Enabled: true, PublicKeyURL: "https://u:p@openbao.example/k"}, "user information"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cache, err := NewAuthorityCache(tt.cfg)
			if cache != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("NewAuthorityCache() = (%v, %v), want an error containing %q", cache, err, tt.want)
			}
		})
	}
	if _, err := NewAuthorityCache(config.OpenBaoConfig{Enabled: true, PublicKeyURL: "http://openbao.example/k", AllowInsecureHTTP: true}); err != nil {
		t.Errorf("NewAuthorityCache() with allow_insecure_http = %v, want nil", err)
	}
}

// TestRefreshChecksURLItself checks that Refresh refuses a plain HTTP URL
// that reached the cache without going through NewAuthorityCache's check.
func TestRefreshChecksURLItself(t *testing.T) {
	key := &endpoint{body: authorizedKey(newTestCA(t))}
	srv := httptest.NewServer(key)
	t.Cleanup(srv.Close)
	cache := newTestCache(t, config.OpenBaoConfig{Enabled: true, PublicKeyURL: "https://openbao.example/k"})
	cache.cfg.PublicKeyURL = srv.URL
	if err := cache.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "must use https") {
		t.Fatalf("Refresh() = %v, want an https error", err)
	}
	if key.count() != 0 {
		t.Errorf("the plain HTTP endpoint was contacted %d times, want 0", key.count())
	}
}

// TestRefreshFailuresKeepCachedKeys checks that each kind of failed fetch
// fails Refresh and leaves the keys from the last good refresh trusted.
func TestRefreshFailuresKeepCachedKeys(t *testing.T) {
	ca1 := newTestCA(t)
	good := authorizedKey(ca1) + "\n"
	redirectTarget := &endpoint{body: authorizedKey(newTestCA(t))}
	httpTarget := httptest.NewServer(redirectTarget)
	t.Cleanup(httpTarget.Close)
	httpsTarget, _ := openbaoServer(t, nil, map[string]http.Handler{"/": redirectTarget})

	padding := MaxPublicKeyResponseBytes - len(good) - 1
	atLimit := good + "#" + strings.Repeat("x", padding-1) + "\n"
	if len(atLimit) != MaxPublicKeyResponseBytes {
		t.Fatalf("test body is %d bytes, want %d", len(atLimit), MaxPublicKeyResponseBytes)
	}

	type step struct {
		name     string
		apply    func(e *endpoint)
		want     string
		location string // the Location header, for a redirect
	}
	steps := []step{
		{name: "500", apply: func(e *endpoint) { e.set(http.StatusInternalServerError, good) }, want: "unexpected status 500"},
		{name: "timeout", apply: func(e *endpoint) { e.set(http.StatusOK, good); e.hang(5 * time.Second) }, want: "Client.Timeout"},
		{name: "oversized", apply: func(e *endpoint) { e.set(http.StatusOK, atLimit+"x") }, want: "larger than 65536 bytes"},
		{name: "malformed trailing line", apply: func(e *endpoint) { e.set(http.StatusOK, good+"ssh-ed25519 AAAAnot-base64\n") }, want: "line 2"},
		{name: "empty", apply: func(e *endpoint) { e.set(http.StatusOK, "") }, want: ErrInvalidCACertData.Error()},
		{name: "JSON with a replacement key and a null entry", apply: func(e *endpoint) {
			e.set(http.StatusOK, `{"data":{"keys":["`+authorizedKey(newTestCA(t))+`",null]}}`)
		}, want: "data.keys[1] is null"},
		{name: "JSON with a replacement key and a comment-only entry", apply: func(e *endpoint) {
			e.set(http.StatusOK, `{"data":{"keys":["`+authorizedKey(newTestCA(t))+`","# rotated"]}}`)
		}, want: "data.keys[1] holds no public key"},
		{name: "JSON with a repeated public_key hiding a null", apply: func(e *endpoint) {
			e.set(http.StatusOK, `{"data":{"public_key":null,"public_key":"`+authorizedKey(newTestCA(t))+`"}}`)
		}, want: "data.public_key appears more than once"},
	}
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, target := range []string{httpTarget.URL, httpsTarget.URL} {
			steps = append(steps, step{
				name:     fmt.Sprintf("%d redirect to %s", code, target),
				apply:    func(e *endpoint) { e.set(code, "") },
				want:     fmt.Sprintf("unexpected status %d", code),
				location: target + "/v1/ssh/public_key",
			})
		}
	}

	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			key := &endpoint{body: good}
			mux := map[string]http.Handler{"/v1/ssh/public_key": key}
			if s.location != "" {
				mux["/v1/ssh/public_key"] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", s.location)
					key.ServeHTTP(w, r)
				})
			}
			srv, caPath := openbaoServer(t, nil, mux)
			cache := newTestCache(t, config.OpenBaoConfig{
				Enabled:        true,
				PublicKeyURL:   srv.URL + "/v1/ssh/public_key",
				CACertPath:     caPath,
				RequestTimeout: 200 * time.Millisecond,
			})
			if err := cache.Refresh(context.Background()); err != nil {
				t.Fatalf("first Refresh() = %v, want nil", err)
			}

			before := redirectTarget.count()
			s.apply(key)
			err := cache.Refresh(context.Background())
			if err == nil || !strings.Contains(err.Error(), s.want) {
				t.Fatalf("Refresh() = %v, want an error containing %q", err, s.want)
			}
			if got := redirectTarget.count(); got != before {
				t.Errorf("the redirect target was contacted %d times, want 0", got-before)
			}
			if keys := cache.TrustedKeys(); len(keys) != 1 || ssh.FingerprintSHA256(keys[0]) != ssh.FingerprintSHA256(ca1.PublicKey()) {
				t.Errorf("trusted keys after the failed Refresh = %d keys, want CA1 alone", len(keys))
			}
			assertTrusts(t, cache, map[string]*ssh.Certificate{"CA1": signTestCert(t, ca1, "alice")}, nil)
		})
	}

	t.Run("response at the limit", func(t *testing.T) {
		key := &endpoint{body: atLimit}
		srv, caPath := openbaoServer(t, nil, map[string]http.Handler{"/v1/ssh/public_key": key})
		cache := newTestCache(t, config.OpenBaoConfig{Enabled: true, PublicKeyURL: srv.URL + "/v1/ssh/public_key", CACertPath: caPath})
		if err := cache.Refresh(context.Background()); err != nil {
			t.Fatalf("Refresh() of a %d-byte response = %v, want nil", len(atLimit), err)
		}
	})
}

// TestRefreshRefusesUntrustedTLS checks that a server certificate from an
// untrusted authority, or for another hostname, fails Refresh and keeps the
// cached keys.
func TestRefreshRefusesUntrustedTLS(t *testing.T) {
	ca1 := newTestCA(t)
	key := &endpoint{body: authorizedKey(ca1)}
	srv, caPath := openbaoServer(t, nil, map[string]http.Handler{"/v1/ssh/public_key": key})
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	for _, tt := range []struct {
		name   string
		url    string
		caPath string
		want   string
	}{
		{"system roots", srv.URL + "/v1/ssh/public_key", "", "certificate signed by unknown authority"},
		{"unrelated ca_cert_path", srv.URL + "/v1/ssh/public_key", unrelatedCAPEM(t), "certificate signed by unknown authority"},
		// The test certificate names 127.0.0.1, ::1 and example.com.
		{"hostname mismatch", fmt.Sprintf("https://localhost:%d/v1/ssh/public_key", port), caPath, "not localhost"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cache := newTestCache(t, config.OpenBaoConfig{Enabled: true, PublicKeyURL: tt.url, CACertPath: tt.caPath})
			cache.keys = []ssh.PublicKey{ca1.PublicKey()}
			before := key.count()
			err := cache.Refresh(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Refresh() = %v, want an error containing %q", err, tt.want)
			}
			if key.count() != before {
				t.Error("the endpoint answered a request over an unverified connection")
			}
			assertTrusts(t, cache, map[string]*ssh.Certificate{"CA1": signTestCert(t, ca1, "alice")}, nil)
		})
	}
}

func TestRefreshRequiresTLS13(t *testing.T) {
	ca := newTestCA(t)
	for _, tt := range []struct {
		name    string
		tls     *tls.Config
		wantErr string
	}{
		{"TLS 1.2 only", &tls.Config{MaxVersion: tls.VersionTLS12}, "protocol version"},
		{"TLS 1.3", &tls.Config{MinVersion: tls.VersionTLS13}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, caPath := openbaoServer(t, tt.tls, map[string]http.Handler{"/v1/ssh/public_key": &endpoint{body: authorizedKey(ca)}})
			cache := newTestCache(t, config.OpenBaoConfig{Enabled: true, PublicKeyURL: srv.URL + "/v1/ssh/public_key", CACertPath: caPath})
			err := cache.Refresh(context.Background())
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Refresh() = %v, want nil", err)
				}
				assertTrusts(t, cache, map[string]*ssh.Certificate{"the served CA": signTestCert(t, ca, "alice")}, nil)
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Refresh() = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

// TestCARotation walks a rotation from CA1 to CA2: an overlap while both are
// trusted, the cutover of OpenBao's default issuer, and the removal of CA1.
func TestCARotation(t *testing.T) {
	ca1, ca2 := newTestCA(t), newTestCA(t)
	defaultKey := &endpoint{body: authorizedKey(ca1)}
	issuer1 := &endpoint{body: authorizedKey(ca1)}
	issuer2 := &endpoint{body: authorizedKey(ca2)}
	srv, caPath := openbaoServer(t, nil, map[string]http.Handler{
		"/v1/ssh/public_key":            defaultKey,
		"/v1/ssh/issuer/ca1/public_key": issuer1,
		"/v1/ssh/issuer/ca2/public_key": issuer2,
	})
	var logs bytes.Buffer
	ctx := testContext(&logs)
	cert1 := signTestCert(t, ca1, "alice")
	fp1, fp2 := ssh.FingerprintSHA256(ca1.PublicKey()), ssh.FingerprintSHA256(ca2.PublicKey())

	t.Run("overlap", func(t *testing.T) {
		cache := newTestCache(t, config.OpenBaoConfig{
			Enabled:                 true,
			PublicKeyURL:            srv.URL + "/v1/ssh/public_key",
			AdditionalPublicKeyURLs: []string{srv.URL + "/v1/ssh/issuer/ca2/public_key"},
			CACertPath:              caPath,
		})
		if err := cache.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		assertTrusts(t, cache, map[string]*ssh.Certificate{"CA1": cert1, "CA2": signTestCert(t, ca2, "bob")}, nil)
	})

	// Gelato lists CA1's issuer while OpenBao's default issuer moves to CA2.
	cache := newTestCache(t, config.OpenBaoConfig{
		Enabled:                 true,
		PublicKeyURL:            srv.URL + "/v1/ssh/public_key",
		AdditionalPublicKeyURLs: []string{srv.URL + "/v1/ssh/issuer/ca1/public_key"},
		CACertPath:              caPath,
	})
	if err := cache.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(cache.TrustedKeys()); got != 1 {
		t.Fatalf("CA1 served at two URLs gave %d trusted keys, want 1", got)
	}

	t.Run("default issuer cutover", func(t *testing.T) {
		defaultKey.set(http.StatusOK, authorizedKey(ca2))
		logs.Reset()
		if err := cache.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		assertTrusts(t, cache, map[string]*ssh.Certificate{"CA1, before the cutover": cert1, "CA2": signTestCert(t, ca2, "bob")}, nil)
		if out := logs.String(); !strings.Contains(out, "added") || !strings.Contains(out, fp2) || strings.Contains(out, fp1) {
			t.Errorf("log after the cutover = %q, want CA2's fingerprint %s added and nothing about CA1", out, fp2)
		}
	})

	t.Run("partial outage", func(t *testing.T) {
		before := fingerprintSet(cache.TrustedKeys())
		ca3 := newTestCA(t)
		for _, fail := range []struct {
			name  string
			apply func()
		}{
			{"500", func() { issuer1.set(http.StatusInternalServerError, "") }},
			{"timeout", func() { issuer1.set(http.StatusOK, authorizedKey(ca1)); issuer1.hang(10 * time.Second) }},
		} {
			// The endpoint that still answers now serves a key not trusted
			// before, which a partial update would add.
			defaultKey.set(http.StatusOK, authorizedKey(ca3))
			fail.apply()
			cache.client.Timeout = 200 * time.Millisecond
			if err := cache.Refresh(ctx); err == nil {
				t.Fatalf("%s: Refresh() = nil, want an error", fail.name)
			}
			if after := fingerprintSet(cache.TrustedKeys()); !maps.Equal(after, before) {
				t.Errorf("%s: trusted keys after the failed Refresh = %v, want %v", fail.name, after, before)
			}
			assertTrusts(t, cache, map[string]*ssh.Certificate{"CA1": cert1, "CA2": signTestCert(t, ca2, "bob")},
				map[string]*ssh.Certificate{"CA3": signTestCert(t, ca3, "mallory")})
		}
		defaultKey.set(http.StatusOK, authorizedKey(ca2))
		issuer1.set(http.StatusOK, authorizedKey(ca1))
	})

	t.Run("remove CA1", func(t *testing.T) {
		// Gelato reads its configuration at start; this stands in for a
		// restart with CA1's issuer taken out of additional_public_key_urls.
		cache.cfg.AdditionalPublicKeyURLs = nil
		logs.Reset()
		if err := cache.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		assertTrusts(t, cache, map[string]*ssh.Certificate{"CA2": signTestCert(t, ca2, "bob")}, map[string]*ssh.Certificate{"CA1": cert1})
		out := logs.String()
		if !strings.Contains(out, "removed") || !strings.Contains(out, fp1) || strings.Contains(out, fp2) {
			t.Errorf("log after removing CA1 = %q, want CA1's fingerprint %s removed and nothing about CA2", out, fp1)
		}
	})
}

func TestParsePublicKeys(t *testing.T) {
	ca1, ca2 := newTestCA(t), newTestCA(t)
	k1, k2 := authorizedKey(ca1), authorizedKey(ca2)
	cert := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signTestCert(t, ca1, "alice"))))
	jsonString := func(v string) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	fp1, fp2 := ssh.FingerprintSHA256(ca1.PublicKey()), ssh.FingerprintSHA256(ca2.PublicKey())

	for _, tt := range []struct {
		name    string
		body    string
		want    []string // fingerprints, in order
		wantErr string
	}{
		{"one key", k1 + "\n", []string{fp1}, ""},
		{"newline-separated keys", k1 + "\n\n# next issuer\n" + k2 + "\n", []string{fp1, fp2}, ""},
		{"OpenBao JSON", `{"request_id":"x","data":{"public_key":` + jsonString(k1+"\n"+k2) + `},"warnings":null}`, []string{fp1, fp2}, ""},
		{"JSON key list", `{"data":{"keys":[` + jsonString(k1) + `,` + jsonString(k2) + `]}}`, []string{fp1, fp2}, ""},
		{"malformed trailing line", k1 + "\n" + k2 + "\nnot a key\n", nil, "line 3"},
		{"certificate", k1 + "\n" + cert + "\n", nil, "is a certificate"},
		{"key options", `cert-authority ` + k1 + "\n", nil, "key options"},
		{"corrupted JSON entry", `{"data":{"keys":[` + jsonString(k1) + `,` + jsonString("ssh-ed25519 AAAA") + `]}}`, nil, ErrInvalidCACertData.Error()},
		{"JSON null in key list", `{"data":{"keys":[` + jsonString(k1) + `,null]}}`, nil, "data.keys[1] is null"},
		{"JSON empty string in key list", `{"data":{"keys":[` + jsonString(k1) + `,""]}}`, nil, "data.keys[1] is an empty string"},
		{"JSON object in key list", `{"data":{"keys":[` + jsonString(k1) + `,{"key":` + jsonString(k2) + `}]}}`, nil, "data.keys[1] is an object"},
		{"JSON comment-only entry in key list", `{"data":{"keys":[` + jsonString(k1) + `,` + jsonString("# no key here") + `]}}`, nil, "data.keys[1] holds no public key"},
		{"JSON comment-only public_key", `{"data":{"public_key":` + jsonString("# no key\n\n") + `}}`, nil, "data.public_key holds no public key"},
		{"comments only", "# no key\n", nil, "the response holds no public key"},
		{"JSON repeated public_key hiding null", `{"data":{"public_key":null,"public_key":` + jsonString(k2) + `}}`, nil, "data.public_key appears more than once"},
		{"JSON repeated keys", `{"data":{"keys":[` + jsonString(k1) + `],"keys":[` + jsonString(k2) + `]}}`, nil, "data.keys appears more than once"},
		{"JSON repeated data", `{"data":{"public_key":null},"data":{"public_key":` + jsonString(k2) + `}}`, nil, "data appears more than once"},
		{"JSON repeated member in another object", `{"warnings":[{"a":1,"a":2}],"data":{"public_key":` + jsonString(k1) + `}}`, nil, "warnings[0].a appears more than once"},
		{"JSON deep nesting elsewhere", `{"warnings":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `,"data":{"public_key":` + jsonString(k1) + `}}`, []string{fp1}, ""},
		{"JSON repeated member deep in a list", `{"warnings":[[{"x":{"a":1,"a":2}}]],"data":{"public_key":` + jsonString(k1) + `}}`, nil, "warnings[0][0].x.a appears more than once"},
		{"JSON empty key list", `{"data":{"keys":[]}}`, nil, "data.keys is an empty list"},
		{"JSON null public_key", `{"data":{"public_key":null}}`, nil, "data.public_key is null"},
		{"JSON null data", `{"data":null}`, nil, "data is null"},
		{"JSON number", `{"data":{"public_key":42}}`, nil, "data.public_key is a float64"},
		{"invalid JSON", `{"data":`, nil, "decode JSON"},
		{"JSON without keys", `{"data":{}}`, nil, ErrInvalidCACertData.Error()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			keys, err := parsePublicKeys([]byte(tt.body))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("parsePublicKeys() = %v, want %d keys", err, len(tt.want))
				}
				got := make([]string, len(keys))
				for i, key := range keys {
					got[i] = ssh.FingerprintSHA256(key)
				}
				if !slices.Equal(got, tt.want) {
					t.Fatalf("parsePublicKeys() keys = %q, want %q", got, tt.want)
				}
				return
			}
			if keys != nil || !errors.Is(err, ErrInvalidCACertData) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("parsePublicKeys() = (%d keys, %v), want ErrInvalidCACertData containing %q", len(keys), err, tt.wantErr)
			}
		})
	}
}

func fingerprintSet(keys []ssh.PublicKey) map[string]bool {
	set := make(map[string]bool, len(keys))
	for _, key := range keys {
		set[ssh.FingerprintSHA256(key)] = true
	}
	return set
}
