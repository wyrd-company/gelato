package serve

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"

	"charm.land/log/v2"

	"charm.land/ssh"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/cron"
	"github.com/wyrd-company/gelato/pkg/daemon"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/jobs"
	"github.com/wyrd-company/gelato/pkg/lfsobject"
	"github.com/wyrd-company/gelato/pkg/natsadmin"
	sshsrv "github.com/wyrd-company/gelato/pkg/ssh"
	"github.com/wyrd-company/gelato/pkg/stats"
	"github.com/wyrd-company/gelato/pkg/web"
	"golang.org/x/sync/errgroup"
)

// Server is the Gelato server.
type Server struct {
	SSHServer   *sshsrv.SSHServer
	GitDaemon   *daemon.GitDaemon
	HTTPServer  *web.HTTPServer
	StatsServer *stats.StatsServer
	NATSServer  *natsadmin.Server
	CertLoader  *CertReloader
	Cron        *cron.Scheduler
	Config      *config.Config
	Backend     *backend.Backend
	DB          *db.DB

	logger *log.Logger
	ctx    context.Context
}

// NewServer returns a new *Server configured to serve Gelato. The SSH
// server key-pair will be created if none exists.
// It expects a context with *backend.Backend, *db.DB, *log.Logger, and
// *config.Config attached.
func NewServer(ctx context.Context) (*Server, error) {
	var err error
	cfg := config.FromContext(ctx)
	be := backend.FromContext(ctx)
	db := db.FromContext(ctx)
	logger := log.FromContext(ctx).WithPrefix("server")
	srv := &Server{
		Config:  cfg,
		Backend: be,
		DB:      db,
		logger:  log.FromContext(ctx).WithPrefix("server"),
		ctx:     ctx,
	}

	// Uploads that were in progress when the server last stopped left their
	// staging files behind; none is in progress before the server starts.
	if removed, err := lfsobject.RemoveStaging(cfg.DataPath); err != nil {
		logger.Warn("error removing staged lfs uploads", "err", err)
	} else if removed > 0 {
		logger.Info("removed staged lfs uploads left from a previous run", "files", removed)
	}

	// Add cron jobs.
	sched := cron.NewScheduler(ctx)
	for n, j := range jobs.List() {
		id, err := sched.AddFunc(j.Runner.Spec(ctx), j.Runner.Func(ctx))
		if err != nil {
			logger.Warn("error adding cron job", "job", n, "err", err)
		}

		j.ID = id
	}

	srv.Cron = sched

	srv.SSHServer, err = sshsrv.NewSSHServer(ctx)
	if err != nil {
		return nil, fmt.Errorf("create ssh server: %w", err)
	}

	srv.GitDaemon, err = daemon.NewGitDaemon(ctx)
	if err != nil {
		return nil, fmt.Errorf("create git daemon: %w", err)
	}

	srv.HTTPServer, err = web.NewHTTPServer(ctx)
	if err != nil {
		return nil, fmt.Errorf("create http server: %w", err)
	}

	srv.StatsServer, err = stats.NewStatsServer(ctx)
	if err != nil {
		return nil, fmt.Errorf("create stats server: %w", err)
	}

	srv.NATSServer, err = natsadmin.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("create nats admin server: %w", err)
	}

	if cfg.HTTP.TLSKeyPath != "" && cfg.HTTP.TLSCertPath != "" {
		srv.CertLoader, err = NewCertReloader(cfg.HTTP.TLSCertPath, cfg.HTTP.TLSKeyPath, logger)
		if err != nil {
			return nil, fmt.Errorf("create cert reloader: %w", err)
		}

		srv.HTTPServer.SetTLSConfig(&tls.Config{
			GetCertificate: srv.CertLoader.GetCertificateFunc(),
		})
	}

	// The backend checks this on first use; report it at startup so the
	// operator does not learn of it from the first failed import.
	if reason := be.ImportsDisabledReason(); reason != "" {
		logger.Error("imports, mirror syncs and remote pushes are disabled", "reason", reason)
	}

	return srv, nil
}

// ReloadCertificates reloads the TLS certificates for the HTTP server.
func (s *Server) ReloadCertificates() error {
	if s.CertLoader == nil {
		return nil
	}
	return s.CertLoader.Reload()
}

// Start starts the server.
func (s *Server) Start() error {
	return s.start(nil)
}

type listeners map[string]net.Listener

func (l listeners) close() {
	for _, listener := range l {
		_ = listener.Close()
	}
}

func (s *Server) start(bound listeners) error {
	errg, _ := errgroup.WithContext(s.ctx)

	start := func(enabled bool, name, port, addr string, listenAndServe func() error, serve func(net.Listener) error, closed error) {
		if !enabled {
			return
		}

		errg.Go(func() error {
			s.logger.Print("Starting "+name, "addr", addr)
			var err error
			if listener := bound[port]; listener != nil {
				err = serve(listener)
			} else {
				err = listenAndServe()
			}
			if errors.Is(err, closed) {
				return nil
			}
			return err
		})
	}

	start(s.Config.SSH.Enabled, "SSH server", "SSH_PORT", s.Config.SSH.ListenAddr,
		s.SSHServer.ListenAndServe, s.SSHServer.Serve, ssh.ErrServerClosed)
	start(s.Config.Git.Enabled, "Git daemon", "GIT_PORT", s.Config.Git.ListenAddr,
		s.GitDaemon.ListenAndServe, s.GitDaemon.Serve, daemon.ErrServerClosed)
	start(s.Config.HTTP.Enabled, "HTTP server", "HTTP_PORT", s.Config.HTTP.ListenAddr,
		s.HTTPServer.ListenAndServe, s.HTTPServer.Serve, http.ErrServerClosed)
	start(s.Config.Stats.Enabled, "Stats server", "STATS_PORT", s.Config.Stats.ListenAddr,
		s.StatsServer.ListenAndServe, s.StatsServer.Serve, http.ErrServerClosed)

	if s.Config.NATS.Enabled && s.NATSServer != nil {
		errg.Go(func() error {
			s.logger.Print("Starting NATS admin server", "url", s.Config.NATS.Servers(), "subject", s.Config.NATS.SubjectPrefix+".admin.repo.*")
			return s.NATSServer.Start()
		})
	}

	errg.Go(func() error {
		s.Cron.Start()
		return nil
	})
	return errg.Wait()
}

// Shutdown lets the server gracefully shutdown.
func (s *Server) Shutdown(ctx context.Context) error {
	errg, ctx := errgroup.WithContext(ctx)
	errg.Go(func() error {
		return s.GitDaemon.Shutdown(ctx)
	})
	errg.Go(func() error {
		return s.HTTPServer.Shutdown(ctx)
	})
	errg.Go(func() error {
		return s.SSHServer.Shutdown(ctx)
	})
	errg.Go(func() error {
		return s.StatsServer.Shutdown(ctx)
	})
	if s.NATSServer != nil {
		errg.Go(func() error {
			return s.NATSServer.Close()
		})
	}
	errg.Go(func() error {
		for _, j := range jobs.List() {
			s.Cron.Remove(j.ID)
		}
		s.Cron.Stop()
		return nil
	})
	// defer s.DB.Close() // nolint: errcheck
	return errg.Wait()
}

// Close closes the SSH server.
func (s *Server) Close() error {
	var errg errgroup.Group
	errg.Go(s.GitDaemon.Close)
	errg.Go(s.HTTPServer.Close)
	errg.Go(s.SSHServer.Close)
	errg.Go(s.StatsServer.Close)
	if s.NATSServer != nil {
		errg.Go(s.NATSServer.Close)
	}
	errg.Go(func() error {
		s.Cron.Stop()
		return nil
	})
	// defer s.DB.Close() // nolint: errcheck
	return errg.Wait()
}
