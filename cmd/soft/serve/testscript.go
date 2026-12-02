//go:build gelato_testscript

package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"github.com/wyrd-company/gelato/pkg/config"
)

func init() {
	prepareTestListeners = bindTestListeners
}

func bindTestListeners(ctx context.Context, cfg *config.Config) (listeners, func() error, error) {
	dir := os.Getenv("SOFT_SERVE_TEST_READY_DIR")
	if dir == "" {
		return nil, nil, nil
	}

	bound := make(listeners)
	ports := make(map[string]int)
	var lc net.ListenConfig
	for _, service := range []struct {
		port    string
		enabled bool
		addr    *string
	}{
		{"SSH_PORT", cfg.SSH.Enabled, &cfg.SSH.ListenAddr},
		{"GIT_PORT", cfg.Git.Enabled, &cfg.Git.ListenAddr},
		{"HTTP_PORT", cfg.HTTP.Enabled, &cfg.HTTP.ListenAddr},
		{"STATS_PORT", cfg.Stats.Enabled, &cfg.Stats.ListenAddr},
	} {
		if !service.enabled {
			continue
		}
		// Keep the socket open from allocation through serving.
		listener, err := lc.Listen(ctx, "tcp", "localhost:0")
		if err != nil {
			bound.close()
			return nil, nil, fmt.Errorf("bind test listener for %s: %w", service.port, err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		bound[service.port] = listener
		ports[service.port] = port
		*service.addr = net.JoinHostPort("localhost", strconv.Itoa(port))
	}

	cfg.SSH.PublicURL = "ssh://" + cfg.SSH.ListenAddr
	cfg.HTTP.PublicURL = "http://" + cfg.HTTP.ListenAddr
	return bound, func() error {
		data, err := json.Marshal(ports)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, fmt.Sprintf("ready-%d.json", os.Getpid()))
		if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
			return err
		}
		return os.Rename(path+".tmp", path)
	}, nil
}
