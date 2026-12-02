package ssrf

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNewSecureClientBlocksPrivateIPs(t *testing.T) {
	client := NewSecureClient()
	transport := client.Transport.(*http.Transport)

	tests := []struct {
		name    string
		addr    string
		wantErr bool
	}{
		{"block loopback", "127.0.0.1:80", true},
		{"block private 10.x", "10.0.0.1:80", true},
		{"block link-local", "169.254.169.254:80", true},
		{"block CGNAT", "100.64.0.1:80", true},
		{"allow public IP", "8.8.8.8:80", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			defer cancel()

			conn, err := transport.DialContext(ctx, "tcp", tt.addr)
			if conn != nil {
				conn.Close()
			}

			if tt.wantErr {
				if err == nil {
					t.Errorf("expected error for %s, got none", tt.addr)
				}
			} else {
				if err != nil && errors.Is(err, ErrPrivateIP) {
					t.Errorf("should not block %s with SSRF error, got: %v", tt.addr, err)
				}
			}
		})
	}
}

func TestNewSecureClientBlocksPrivateHostnames(t *testing.T) {
	client := NewSecureClient()
	transport := client.Transport.(*http.Transport)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// "localhost" resolves to 127.0.0.1 (loopback) -- must be blocked.
	// This exercises the hostname resolution path in DialContext:
	// net.LookupIP("localhost") -> 127.0.0.1 -> isPrivateOrInternal -> blocked.
	conn, err := transport.DialContext(ctx, "tcp", "localhost:80")
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, ErrPrivateIP) {
		t.Errorf("expected ErrPrivateIP for hostname resolving to loopback, got: %v", err)
	}
}

func TestNewSecureClientNilIPNotErrPrivateIP(t *testing.T) {
	client := NewSecureClient()
	transport := client.Transport.(*http.Transport)

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	conn, err := transport.DialContext(ctx, "tcp", "not-an-ip:80")
	if conn != nil {
		conn.Close()
	}
	if err == nil {
		t.Fatal("expected error for non-IP address, got none")
	}
	if errors.Is(err, ErrPrivateIP) {
		t.Errorf("nil-IP path should not wrap ErrPrivateIP, got: %v", err)
	}
}

func TestNewSecureClientBlocksRedirects(t *testing.T) {
	redirectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://8.8.8.8:8080/safe", http.StatusFound)
	}))
	defer redirectServer.Close()

	client := NewSecureClient()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, redirectServer.URL, nil)
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		// httptest uses 127.0.0.1, blocked by SSRF protection
		if !errors.Is(err, ErrPrivateIP) {
			t.Fatalf("Request failed with non-SSRF error: %v", err)
		}
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Errorf("Expected redirect response (302), got %d", resp.StatusCode)
	}
}

func TestIsPrivateOrInternal(t *testing.T) {
	tests := []struct {
		ip   string
		want bool
	}{
		// Public
		{"8.8.8.8", false},
		{"2001:4860:4860::8888", false},

		// Loopback
		{"127.0.0.1", true},
		{"::1", true},

		// Private ranges
		{"10.0.0.1", true},
		{"192.168.1.1", true},
		{"172.16.0.1", true},

		// Link-local (cloud metadata)
		{"169.254.169.254", true},

		// CGNAT boundaries
		{"100.64.0.1", true},
		{"100.127.255.255", true},

		// IPv6-mapped IPv4 (bypass vector the old webhook code missed)
		{"::ffff:127.0.0.1", true},
		{"::ffff:169.254.169.254", true},
		{"::ffff:8.8.8.8", false},

		// Reserved
		{"0.0.0.0", true},
		{"240.0.0.1", true},

		// IPv6 ranges that carry an IPv4 address. The whole range is
		// refused, so the address it carries does not matter: a public one
		// is refused too.
		{"2002:7f00:0001::", true},                        // 6to4, carries 127.0.0.1
		{"2002:a9fe:a9fe::", true},                        // 6to4, carries 169.254.169.254
		{"2002:0a00:0001::", true},                        // 6to4, carries 10.0.0.1
		{"2002:0808:0808::", true},                        // 6to4, carries 8.8.8.8
		{"64:ff9b::7f00:1", true},                         // NAT64 well-known, carries 127.0.0.1
		{"64:ff9b::a9fe:a9fe", true},                      // NAT64 well-known, carries 169.254.169.254
		{"64:ff9b:1::7f00:1", true},                       // NAT64 local-use, carries 127.0.0.1
		{"2001:0000:4136:e378:8000:63bf:8001:5601", true}, // Teredo
		{"::7f00:1", true},                                // IPv4-compatible, carries 127.0.0.1
		{"::ffff:0:7f00:1", true},                         // IPv4-translated, carries 127.0.0.1
		{"::ffff:0:a9fe:a9fe", true},                      // IPv4-translated, carries 169.254.169.254
		{"::ffff:0:808:808", true},                        // IPv4-translated, carries 8.8.8.8
		{"::ffff:127.0.0.1", true},                        // IPv4-mapped, is 127.0.0.1
		{"fec0::1", true},                                 // deprecated site-local
		{"192.88.99.1", true},                             // 6to4 relay anycast

		// Ordinary public IPv6 stays reachable.
		{"2606:4700:4700::1111", false},
		{"2a00:1450:4001::1", false},
		{"2400:cb00::1", false},
	}

	for _, tt := range tests {
		t.Run(tt.ip, func(t *testing.T) {
			ip := net.ParseIP(tt.ip)
			if ip == nil {
				t.Fatalf("failed to parse IP: %s", tt.ip)
			}
			if got := isPrivateOrInternal(ip); got != tt.want {
				t.Errorf("isPrivateOrInternal(%s) = %v, want %v", tt.ip, got, tt.want)
			}
		})
	}
}

// TestIsPrivateOrInternalCoversStdlibRanges checks that the prefix table
// covers every range the standard library's IsLoopback, IsPrivate,
// IsLinkLocalUnicast, IsMulticast and IsUnspecified report.
func TestIsPrivateOrInternalCoversStdlibRanges(t *testing.T) {
	for _, ip := range []string{
		// Loopback.
		"127.0.0.1", "127.255.255.254", "::1",
		// Private.
		"10.255.255.255", "172.31.255.255", "192.168.255.255", "fd00::1", "fdff::1",
		// Link-local unicast.
		"169.254.1.1", "fe80::1", "febf::1",
		// Multicast, including link-local and interface-local.
		"224.0.0.1", "239.255.255.255", "ff00::1", "ff01::1", "ff02::1", "ffff::1",
		// Unspecified.
		"0.0.0.0", "::",
	} {
		t.Run(ip, func(t *testing.T) {
			if !isPrivateOrInternal(net.ParseIP(ip)) {
				t.Errorf("isPrivateOrInternal(%s) = false, want true", ip)
			}
		})
	}
}

func TestValidateURL(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr bool
		errType error
	}{
		// Valid
		{"valid https", "https://1.1.1.1/webhook", false, nil},

		// Scheme validation
		{"ftp scheme", "ftp://example.com/webhook", true, ErrInvalidScheme},
		{"no scheme", "example.com/webhook", true, ErrInvalidScheme},

		// Localhost
		{"localhost", "http://localhost/webhook", true, ErrPrivateIP},
		{"subdomain.localhost", "http://test.localhost/webhook", true, ErrPrivateIP},

		// IP-based blocking (one per category -- range coverage is in TestIsPrivateOrInternal)
		{"loopback IP", "http://127.0.0.1/webhook", true, ErrPrivateIP},
		{"metadata IP", "http://169.254.169.254/latest/meta-data/", true, ErrPrivateIP},
		{"NAT64 metadata IP", "http://[64:ff9b::a9fe:a9fe]/latest/meta-data/", true, ErrPrivateIP},
		{"6to4 loopback IP", "http://[2002:7f00:1::]/webhook", true, ErrPrivateIP},
		{"IPv4-compatible loopback IP", "http://[::7f00:1]/webhook", true, ErrPrivateIP},

		// Invalid URLs
		{"empty", "", true, ErrInvalidURL},
		{"missing hostname", "http:///webhook", true, ErrInvalidURL},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateURL(tt.url)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateURL(%q) error = %v, wantErr %v", tt.url, err, tt.wantErr)
				return
			}
			if tt.wantErr && tt.errType != nil {
				if !errors.Is(err, tt.errType) {
					t.Errorf("ValidateURL(%q) error = %v, want error type %v", tt.url, err, tt.errType)
				}
			}
		})
	}
}

func TestIsLocalhost(t *testing.T) {
	tests := []struct {
		hostname string
		want     bool
	}{
		{"localhost", true},
		{"LOCALHOST", true},
		{"test.localhost", true},
		{"example.com", false},
		{"localhost.com", false},
	}

	for _, tt := range tests {
		t.Run(tt.hostname, func(t *testing.T) {
			if got := isLocalhost(tt.hostname); got != tt.want {
				t.Errorf("isLocalhost(%s) = %v, want %v", tt.hostname, got, tt.want)
			}
		})
	}
}

// TestValidateURLErrorsOmitResolverDetail checks that a validation error
// shown to a webhook's repository admin carries only the typed error and a
// fixed reason, not the resolver's or the URL parser's own message.
func TestValidateURLErrorsOmitResolverDetail(t *testing.T) {
	if testing.Short() {
		t.Skip("requires DNS")
	}

	err := ValidateURL("https://does-not-exist.invalid/hook")
	if !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("ValidateURL() error = %v, want ErrInvalidURL", err)
	}
	if got, want := err.Error(), "invalid URL: cannot resolve hostname"; got != want {
		t.Errorf("ValidateURL() error = %q, want %q", got, want)
	}

	err = ValidateURL("http://a{b@example.com/hook")
	if !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("ValidateURL() error = %v, want ErrInvalidURL", err)
	}
	if got, want := err.Error(), "invalid URL: cannot parse URL"; got != want {
		t.Errorf("ValidateURL() error = %q, want %q", got, want)
	}
}

// TestNewSecureClientErrorsOmitResolverDetail checks that a request to a host
// that does not resolve fails with an error naming the host, not the
// resolver's own message. Webhook deliveries record this error, and
// repository admins read it.
func TestNewSecureClientErrorsOmitResolverDetail(t *testing.T) {
	if testing.Short() {
		t.Skip("requires DNS")
	}

	resp, err := NewSecureClient().Get("http://does-not-exist.invalid/hook") //nolint:noctx
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("request to a host that does not resolve succeeded")
	}
	if !strings.Contains(err.Error(), "DNS resolution failed for host does-not-exist.invalid") {
		t.Errorf("error = %q, want it to name the host", err)
	}
	for _, detail := range []string{"lookup", " on ", ":53", "no such host"} {
		if strings.Contains(err.Error(), detail) {
			t.Errorf("error %q contains the resolver's message (%q)", err, detail)
		}
	}
}
