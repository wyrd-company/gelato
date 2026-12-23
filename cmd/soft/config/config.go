// Package config holds the commands that check and print the configuration.
package config

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/wyrd-company/gelato/cmd"
	"github.com/wyrd-company/gelato/pkg/config"
)

var (
	// Command is the config command.
	Command = &cobra.Command{
		Use:   "config",
		Short: "Check and print the configuration",
		// The subcommands report on the configuration themselves, and must
		// not open its log file.
		PersistentPreRun: func(*cobra.Command, []string) {},
	}

	validateCmd = &cobra.Command{
		Use:   "validate",
		Short: "Check the configuration",
		Long:  "Check the configuration file, environment variables and flags, and report every problem. It exits with an error when there is one.",
		// An unknown flag becomes an argument, so that RunE can report it
		// with the other problems.
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlagsHandling: pflag.PassUnknownFlagToArgs},
		Args:               cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			cfg, err := load(c)
			if err := errors.Join(checkArgs(c, args), err); err != nil {
				return err
			}
			file := cfg.File()
			if file == "" {
				file = "no configuration file"
			}
			fmt.Fprintf(c.OutOrStdout(), "The configuration is valid (%s).\n", file)
			return nil
		},
	}

	showCmd = &cobra.Command{
		Use:   "show",
		Short: "Print the settings in effect",
		Long:  "Print the settings in effect as a configuration file, with the source of each one in a comment. A value that may hold a password is printed as `<redacted>`.",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := load(c)
			if err != nil {
				return err
			}
			return cfg.Show(c.OutOrStdout())
		},
	}
)

// checkArgs returns an error for each unknown flag in args, or for an
// argument, since the command takes none. It does not repeat the value of a
// flag, which may hold a password.
func checkArgs(c *cobra.Command, args []string) error {
	flags := args
	if n := c.ArgsLenAtDash(); n >= 0 {
		flags = args[:n]
	}
	var errs []error
	for _, arg := range flags {
		name, _, _ := strings.Cut(arg, "=")
		switch {
		case strings.HasPrefix(name, "--"):
			errs = append(errs, fmt.Errorf("unknown flag: %s", name))
		case len(name) > 1 && name[0] == '-':
			errs = append(errs, fmt.Errorf("unknown shorthand flag: %q", name[1]))
		}
	}
	if len(errs) == 0 {
		return cobra.NoArgs(c, args)
	}
	// Any other argument may be the value of an unknown flag.
	return errors.Join(errs...)
}

func load(c *cobra.Command) (*config.Config, error) {
	cfg, warnings, err := config.Load(&cmd.ConfigFlags)
	for _, w := range warnings {
		fmt.Fprintln(c.ErrOrStderr(), "Warning:", w)
	}
	return cfg, err
}

func init() {
	Command.AddCommand(validateCmd, showCmd)
}
