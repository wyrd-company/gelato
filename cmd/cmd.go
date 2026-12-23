package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"charm.land/log/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/hooks"
	logr "github.com/wyrd-company/gelato/pkg/log"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/ui/common"
	"go.uber.org/automaxprocs/maxprocs"
)

// ConfigFlags holds the configuration flags that the root command registers.
var ConfigFlags config.Flags

// LoadConfig loads the configuration and sets up the logger, for a command
// to find in its context. It logs a warning for each deprecated name.
func LoadConfig(cmd *cobra.Command, _ []string) error {
	warnings, err := loadConfig(cmd)
	for _, w := range warnings {
		log.FromContext(cmd.Context()).Warn(w)
	}
	return err
}

// LoadHookConfig is LoadConfig for a Git hook. The output of a hook goes to
// whoever pushed, so it leaves the warnings to the server.
func LoadHookConfig(cmd *cobra.Command) error {
	_, err := loadConfig(cmd)
	return err
}

func loadConfig(cmd *cobra.Command) ([]string, error) {
	cfg, warnings, err := config.Load(&ConfigFlags)
	if err != nil {
		return warnings, fmt.Errorf("invalid configuration:\n%w", err)
	}
	if cfg.NoColor {
		common.DefaultColorProfile = colorprofile.NoTTY
	}

	// The log file stays open until the process exits.
	logger, _, err := logr.NewLogger(cfg)
	if err != nil {
		return warnings, fmt.Errorf("failed to create logger: %w", err)
	}
	log.SetDefault(logger)
	ctx := config.WithContext(cmd.Context(), cfg)
	cmd.SetContext(log.WithContext(ctx, logger))

	var opts []maxprocs.Option
	if cfg.IsVerbose() {
		opts = append(opts, maxprocs.Logger(log.Debugf))
	}
	// Set the max number of processes to the number of CPUs
	// This is useful when running Gelato in a container.
	if _, err := maxprocs.Set(opts...); err != nil {
		log.Warn("couldn't set automaxprocs", "error", err)
	}
	return warnings, nil
}

// InitBackendContext loads the configuration, unless ctx has it, and
// initializes the backend context.
func InitBackendContext(cmd *cobra.Command, args []string) error {
	if config.FromContext(cmd.Context()) == nil {
		if err := LoadConfig(cmd, args); err != nil {
			return err
		}
	}
	ctx := cmd.Context()
	cfg := config.FromContext(ctx)
	if _, err := os.Stat(cfg.DataPath); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(cfg.DataPath, os.ModePerm); err != nil {
			return fmt.Errorf("create data directory: %w", err)
		}
	}
	dbx, err := db.Open(ctx, cfg.DB.Driver, cfg.DB.DataSource)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}

	ctx = db.WithContext(ctx, dbx)
	dbstore := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, dbstore)
	publisher, err := events.NewNATSPublisher(cfg)
	if err != nil {
		return err
	}
	ctx = events.WithPublisher(ctx, publisher)
	be := backend.New(ctx, cfg, dbx, dbstore)
	ctx = backend.WithContext(ctx, be)

	cmd.SetContext(ctx)

	return nil
}

// CloseDBContext closes the database context.
func CloseDBContext(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	dbx := db.FromContext(ctx)
	if dbx != nil {
		if err := dbx.Close(); err != nil {
			return fmt.Errorf("close database: %w", err)
		}
	}
	if err := events.FromContext(ctx).Close(); err != nil {
		return fmt.Errorf("close event publisher: %w", err)
	}

	return nil
}

// InitializeHooks initializes the hooks.
func InitializeHooks(ctx context.Context, cfg *config.Config, be *backend.Backend) error {
	repos, err := be.Repositories(ctx)
	if err != nil {
		return err
	}

	for _, repo := range repos {
		if err := hooks.GenerateHooks(ctx, cfg, repo.Name()); err != nil {
			return err
		}
	}

	return nil
}
