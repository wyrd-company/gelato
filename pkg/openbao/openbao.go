// Package openbao makes requests to the OpenBao HTTP API.
package openbao

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/wyrd-company/gelato/pkg/config"
)

// maxSecretResponseBytes is the largest response to a secret read. OpenBao
// stores at most 1 MiB in an entry by default.
const maxSecretResponseBytes = 1 << 20

// NewHTTPClient returns a client for the OpenBao server that cfg describes. It
// loads cfg.CACertPath, if set, as the only certificate authorities trusted
// for the server's TLS certificate.
func NewHTTPClient(cfg config.OpenBaoConfig) (*http.Client, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13}
	if cfg.CACertPath != "" {
		pem, err := os.ReadFile(cfg.CACertPath)
		if err != nil {
			return nil, fmt.Errorf("read openbao.ca-cert-path: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("openbao.ca-cert-path %s contains no PEM certificates", cfg.CACertPath)
		}
		tlsConfig.RootCAs = pool
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	return newClient(cfg, transport), nil
}

func newClient(cfg config.OpenBaoConfig, transport *http.Transport) *http.Client {
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = config.DefaultOpenBaoRequestTimeout
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		// A redirect could lead to plain HTTP or another host. Return it as
		// the response, which callers refuse.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ReadSecret returns the value that ref names in a KV version 2 engine. Its
// errors repeat nothing from the response, which may hold a secret.
func ReadSecret(ctx context.Context, cfg config.OpenBaoConfig, ref config.VaultConfig) (string, error) {
	name := fmt.Sprintf("OpenBao secret %s/%s", ref.Mount, ref.Path)

	var client *http.Client
	base := &url.URL{Scheme: "http", Host: "localhost"}
	if socket, ok := strings.CutPrefix(ref.Address, "unix://"); ok {
		client = newClient(cfg, &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "unix", socket)
			},
		})
	} else {
		var err error
		if err = config.ValidateOpenBaoURL(ref.Address, cfg.AllowInsecureHTTP); err != nil {
			return "", fmt.Errorf("OpenBao address: %w", err)
		}
		if base, err = url.Parse(ref.Address); err != nil {
			return "", fmt.Errorf("OpenBao address: %w", err)
		}
		if client, err = NewHTTPClient(cfg); err != nil {
			return "", err
		}
	}
	defer client.CloseIdleConnections()

	base.Path = strings.TrimSuffix(base.Path, "/") + "/v1/" + ref.Mount + "/data/" + ref.Path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", name, err)
	}
	// An OpenBao Agent can require this header.
	req.Header.Set("X-Vault-Request", "true")
	if file := ref.Auth.Token.File; file != "" {
		token, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read the OpenBao token: %w", err)
		}
		req.Header.Set("X-Vault-Token", strings.TrimSpace(string(token)))
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", name, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("read %s: unexpected status %s", name, resp.Status)
	}

	var secret struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSecretResponseBytes)).Decode(&secret); err != nil {
		return "", fmt.Errorf("read %s: %w", name, errors.New("the response is not a KV version 2 secret"))
	}
	value, _ := secret.Data.Data[ref.Key].(string)
	if value == "" {
		return "", fmt.Errorf("%s has no text under the key %q", name, ref.Key)
	}
	return value, nil
}
