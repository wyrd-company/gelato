package certauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"strings"
	"testing"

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

	cache := NewAuthorityCache(config.OpenBaoConfig{Enabled: true})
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
	cache := NewAuthorityCache(config.OpenBaoConfig{Enabled: true})
	cache.keys = []ssh.PublicKey{cert.SignatureKey}

	identity, err := cache.VerifyCertificate(cert)
	if identity != nil || err == nil || !strings.Contains(err.Error(), "empty principal") {
		t.Fatalf("VerifyCertificate() = (%v, %v), want no identity and an empty principal error", identity, err)
	}
}
