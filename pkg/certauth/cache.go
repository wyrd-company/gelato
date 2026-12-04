package certauth

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/sshutils"
	"golang.org/x/crypto/ssh"
)

var (
	ErrDisabled          = errors.New("OpenBao certificate authentication is disabled")
	ErrNoTrustedKeys     = errors.New("no OpenBao SSH CA public keys are cached")
	ErrNotCertificate    = errors.New("public key is not an SSH certificate")
	ErrUntrustedCert     = errors.New("certificate is not signed by a trusted OpenBao CA")
	ErrInvalidCACertData = errors.New("OpenBao response did not contain an SSH public key")
)

type contextKey string

const authorityCacheContextKey contextKey = "gelato-openbao-authority-cache"

func ContextKey() interface{} {
	return authorityCacheContextKey
}

// MaxPublicKeyResponseBytes is the largest OpenBao public key response
// Gelato reads. A CA public key is well under a kilobyte.
const MaxPublicKeyResponseBytes = 64 << 10

// AuthorityCache polls and caches OpenBao SSH CA public keys.
type AuthorityCache struct {
	cfg    config.OpenBaoConfig
	client *http.Client

	mu   sync.RWMutex
	keys []ssh.PublicKey
}

// NewAuthorityCache returns a cache for the SSH CA public keys cfg names.
// When cfg is enabled it checks each public key URL, and it loads
// cfg.CACertPath, if set, as the only certificate authorities trusted for
// OpenBao's TLS certificate.
func NewAuthorityCache(cfg config.OpenBaoConfig) (*AuthorityCache, error) {
	if cfg.Enabled {
		for _, u := range publicKeyURLs(cfg) {
			if err := config.ValidateOpenBaoURL(u, cfg.AllowInsecureHTTP); err != nil {
				return nil, fmt.Errorf("OpenBao public key URL: %w", err)
			}
		}
	}

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13}
	if cfg.CACertPath != "" {
		pem, err := os.ReadFile(cfg.CACertPath)
		if err != nil {
			return nil, fmt.Errorf("read openbao ca_cert_path: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("openbao ca_cert_path %s contains no PEM certificates", cfg.CACertPath)
		}
		tlsConfig.RootCAs = pool
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig

	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = config.DefaultOpenBaoRequestTimeout
	}

	return &AuthorityCache{
		cfg: cfg,
		client: &http.Client{
			Timeout:   timeout,
			Transport: transport,
			// A redirect could lead to plain HTTP or another host. Return
			// it as the response, which Refresh refuses.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func WithAuthorityCache(ctx context.Context, cache *AuthorityCache) context.Context {
	return context.WithValue(ctx, authorityCacheContextKey, cache)
}

func AuthorityCacheFromContext(ctx context.Context) *AuthorityCache {
	cache, _ := ctx.Value(authorityCacheContextKey).(*AuthorityCache)
	return cache
}

func (c *AuthorityCache) Enabled() bool {
	return c != nil && c.cfg.Enabled
}

// Refresh fetches the keys at the public key URL and every additional public
// key URL, and trusts their union in place of the keys it held. If any URL
// fails, Refresh returns the error and keeps the keys it held.
func (c *AuthorityCache) Refresh(ctx context.Context) error {
	if c == nil || !c.cfg.Enabled {
		return ErrDisabled
	}

	var keys []ssh.PublicKey
	seen := map[string]struct{}{}
	for _, u := range publicKeyURLs(c.cfg) {
		fetched, err := c.fetch(ctx, u)
		if err != nil {
			return err
		}
		for _, key := range fetched {
			id := string(key.Marshal())
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			keys = append(keys, key)
		}
	}

	c.mu.Lock()
	previous := c.keys
	c.keys = keys
	c.mu.Unlock()

	logKeyChanges(ctx, previous, keys)
	return nil
}

func publicKeyURLs(cfg config.OpenBaoConfig) []string {
	return append([]string{cfg.PublicKeyURL}, cfg.AdditionalPublicKeyURLs...)
}

func (c *AuthorityCache) fetch(ctx context.Context, rawURL string) ([]ssh.PublicKey, error) {
	// Check again here, so a caller that skipped config.Validate cannot
	// fetch over plain HTTP.
	if err := config.ValidateOpenBaoURL(rawURL, c.cfg.AllowInsecureHTTP); err != nil {
		return nil, fmt.Errorf("OpenBao public key URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create OpenBao public key request: %w", err)
	}
	name := req.URL.Redacted()

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch OpenBao public key: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("fetch OpenBao public key from %s: unexpected status %s", name, resp.Status)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxPublicKeyResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read OpenBao public key response from %s: %w", name, err)
	}
	if len(body) > MaxPublicKeyResponseBytes {
		return nil, fmt.Errorf("OpenBao public key response from %s is larger than %d bytes", name, MaxPublicKeyResponseBytes)
	}

	keys, err := parsePublicKeys(body)
	if err != nil {
		return nil, fmt.Errorf("OpenBao public key response from %s: %w", name, err)
	}
	return keys, nil
}

// logKeyChanges logs the SHA-256 fingerprint of each key trusted now and not
// before, and of each trusted before and not now.
func logKeyChanges(ctx context.Context, previous, current []ssh.PublicKey) {
	before := fingerprints(previous)
	after := fingerprints(current)
	var added, removed []string
	for fp := range after {
		if _, ok := before[fp]; !ok {
			added = append(added, fp)
		}
	}
	for fp := range before {
		if _, ok := after[fp]; !ok {
			removed = append(removed, fp)
		}
	}
	if len(added) == 0 && len(removed) == 0 {
		return
	}
	slices.Sort(added)
	slices.Sort(removed)
	log.FromContext(ctx).WithPrefix("openbao").Info("trusted SSH CA public keys changed",
		"added", added, "removed", removed, "trusted", len(current))
}

func fingerprints(keys []ssh.PublicKey) map[string]struct{} {
	fps := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		fps[ssh.FingerprintSHA256(key)] = struct{}{}
	}
	return fps
}

func (c *AuthorityCache) Start(ctx context.Context, report func(error)) {
	if c == nil || !c.cfg.Enabled {
		return
	}

	interval := c.cfg.PollInterval
	if interval <= 0 {
		interval = time.Minute
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := c.Refresh(ctx); err != nil && report != nil {
					report(err)
				}
			}
		}
	}()
}

func (c *AuthorityCache) VerifyPublicKey(pk ssh.PublicKey) (*Identity, error) {
	cert, ok := pk.(*ssh.Certificate)
	if !ok {
		return nil, ErrNotCertificate
	}
	return c.VerifyCertificate(cert)
}

func (c *AuthorityCache) VerifyAuthorizedCertificate(authorizedKey string) (*Identity, error) {
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(authorizedKey)))
	if err != nil {
		return nil, fmt.Errorf("parse SSH certificate: %w", err)
	}
	return c.VerifyPublicKey(pk)
}

func (c *AuthorityCache) VerifyCertificate(cert *ssh.Certificate) (*Identity, error) {
	if c == nil || !c.cfg.Enabled {
		return nil, ErrDisabled
	}
	if cert == nil {
		return nil, ErrNotCertificate
	}
	if cert.CertType != ssh.UserCert {
		return nil, fmt.Errorf("ssh certificate has type %d, want user certificate", cert.CertType)
	}
	if !c.isTrustedAuthority(cert.SignatureKey) {
		return nil, ErrUntrustedCert
	}

	checker := ssh.CertChecker{
		IsUserAuthority: c.isTrustedAuthority,
	}
	principal := ""
	if len(cert.ValidPrincipals) > 0 {
		principal = cert.ValidPrincipals[0]
	}
	if err := checker.CheckCert(principal, cert); err != nil {
		return nil, err
	}

	return NewIdentity(cert), nil
}

func (c *AuthorityCache) isTrustedAuthority(key ssh.PublicKey) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, trusted := range c.keys {
		if sshutils.KeysEqual(trusted, key) {
			return true
		}
	}
	return false
}

func (c *AuthorityCache) TrustedKeys() []ssh.PublicKey {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	keys := make([]ssh.PublicKey, len(c.keys))
	copy(keys, c.keys)
	return keys
}

// parsePublicKeys reads the SSH CA public keys in an OpenBao response: one
// authorized key per line, or a JSON object holding them. Blank lines and
// lines starting with # are skipped. Any other line that is not a plain public
// key, such as a certificate or a key with options, fails the whole response.
func parsePublicKeys(body []byte) ([]ssh.PublicKey, error) {
	values, err := publicKeyValues(body)
	if err != nil {
		return nil, err
	}
	if len(values) == 0 {
		return nil, ErrInvalidCACertData
	}
	var keys []ssh.PublicKey
	for _, value := range values {
		found := len(keys)
		for i, line := range strings.Split(value.text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, _, options, _, err := ssh.ParseAuthorizedKey([]byte(line))
			if err != nil {
				return nil, fmt.Errorf("%w: line %d: %v", ErrInvalidCACertData, i+1, err)
			}
			if len(options) > 0 {
				return nil, fmt.Errorf("%w: line %d has key options", ErrInvalidCACertData, i+1)
			}
			if _, ok := key.(*ssh.Certificate); ok {
				return nil, fmt.Errorf("%w: line %d is a certificate, not a CA public key", ErrInvalidCACertData, i+1)
			}
			keys = append(keys, key)
		}
		// Every value must hold a key. A value with only comments means the
		// response is not what OpenBao serves, so it must not replace trust.
		if len(keys) == found {
			return nil, fmt.Errorf("%w: %s holds no public key", ErrInvalidCACertData, value.at)
		}
	}
	return keys, nil
}

// keyValue is a string that holds public keys, and where in the response it is.
type keyValue struct {
	at   string
	text string
}

func publicKeyValues(body []byte) ([]keyValue, error) {
	raw := strings.TrimSpace(string(body))
	if raw == "" {
		return nil, nil
	}
	if !strings.HasPrefix(raw, "{") {
		return []keyValue{{at: "the response", text: raw}}, nil
	}

	var decoded map[string]interface{}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("%w: decode JSON: %v", ErrInvalidCACertData, err)
	}
	// Decoding keeps only the last of repeated members, so a repeat could
	// hide a malformed value from the checks below. OpenBao repeats none.
	if err := rejectRepeatedMembers(json.NewDecoder(bytes.NewReader(body)), nil); err != nil {
		return nil, err
	}

	var values []keyValue
	if err := collectPublicKeys(decoded, "", &values); err != nil {
		return nil, err
	}
	return values, nil
}

// collectPublicKeys gathers the keys in an OpenBao JSON object. Members other
// than data, public_key and keys are ignored. Where present, data must be an
// object, public_key a key string, and keys a non-empty list of key strings;
// anything else there, null included, fails the whole response.
func collectPublicKeys(object map[string]interface{}, path string, values *[]keyValue) error {
	for _, member := range []string{"data", "public_key", "keys"} {
		child, ok := object[member]
		if !ok {
			continue
		}
		at := path + member
		switch member {
		case "data":
			nested, ok := child.(map[string]interface{})
			if !ok {
				return fmt.Errorf("%w: %s is %s, want an object", ErrInvalidCACertData, at, jsonKind(child))
			}
			if err := collectPublicKeys(nested, at+".", values); err != nil {
				return err
			}
		case "public_key":
			value, err := keyString(child, at)
			if err != nil {
				return err
			}
			*values = append(*values, keyValue{at: at, text: value})
		case "keys":
			list, ok := child.([]interface{})
			if !ok || len(list) == 0 {
				return fmt.Errorf("%w: %s is %s, want a non-empty list", ErrInvalidCACertData, at, jsonKind(child))
			}
			for i, item := range list {
				itemAt := fmt.Sprintf("%s[%d]", at, i)
				value, err := keyString(item, itemAt)
				if err != nil {
					return err
				}
				*values = append(*values, keyValue{at: itemAt, text: value})
			}
		}
	}
	return nil
}

// rejectRepeatedMembers reads one JSON value from dec and fails if any object
// in it, at any depth, has a member name more than once. path holds the
// segments that lead to the value, a member name or an index such as "[0]";
// they are joined only for an error, so deep nesting costs no more than the
// path itself.
func rejectRepeatedMembers(dec *json.Decoder, path []string) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("%w: decode JSON: %v", ErrInvalidCACertData, err)
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			nameTok, err := dec.Token()
			if err != nil {
				return fmt.Errorf("%w: decode JSON: %v", ErrInvalidCACertData, err)
			}
			name, _ := nameTok.(string)
			if seen[name] {
				return fmt.Errorf("%w: %s appears more than once", ErrInvalidCACertData, joinJSONPath(append(path, name)))
			}
			seen[name] = true
			if err := rejectRepeatedMembers(dec, append(path, name)); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for i := 0; dec.More(); i++ {
			if err := rejectRepeatedMembers(dec, append(path, "["+strconv.Itoa(i)+"]")); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token() // the closing delimiter
	if err != nil {
		return fmt.Errorf("%w: decode JSON: %v", ErrInvalidCACertData, err)
	}
	return nil
}

// joinJSONPath writes path segments as data.keys[1].
func joinJSONPath(path []string) string {
	var b strings.Builder
	for i, segment := range path {
		if i > 0 && !strings.HasPrefix(segment, "[") {
			b.WriteByte('.')
		}
		b.WriteString(segment)
	}
	return b.String()
}

func keyString(value interface{}, at string) (string, error) {
	s, ok := value.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("%w: %s is %s, want a public key", ErrInvalidCACertData, at, jsonKind(value))
	}
	return s, nil
}

func jsonKind(value interface{}) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		if strings.TrimSpace(v) == "" {
			return "an empty string"
		}
		return "a string"
	case []interface{}:
		if len(v) == 0 {
			return "an empty list"
		}
		return "a list"
	case map[string]interface{}:
		return "an object"
	default:
		return fmt.Sprintf("a %T", value)
	}
}
