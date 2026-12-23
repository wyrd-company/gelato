// Package root assembles the gelato command line, so that the binary and the
// reference generator read the same command definitions.
package root

import (
	"fmt"

	mcobra "github.com/muesli/mango-cobra"
	"github.com/muesli/roff"
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/cmd"
	"github.com/wyrd-company/gelato/cmd/soft/admin"
	"github.com/wyrd-company/gelato/cmd/soft/browse"
	"github.com/wyrd-company/gelato/cmd/soft/config"
	"github.com/wyrd-company/gelato/cmd/soft/hook"
	"github.com/wyrd-company/gelato/cmd/soft/serve"
)

var (
	// Command is the gelato root command.
	Command = &cobra.Command{
		Use:          "gelato",
		Short:        "A self-hostable Git server for the command line",
		Long:         "Gelato is a certificate-authenticated Git server with a NATS admin interface.",
		SilenceUsage: true,
		// A command with its own PersistentPreRunE loads the configuration
		// there.
		PersistentPreRunE: cmd.LoadConfig,
		RunE: func(c *cobra.Command, args []string) error {
			return browse.Command.RunE(c, args)
		},
	}

	manCmd = &cobra.Command{
		Use:    "man",
		Short:  "Generate man pages",
		Args:   cobra.NoArgs,
		Hidden: true,
		// The man pages do not depend on the configuration.
		PersistentPreRun: func(*cobra.Command, []string) {},
		RunE: func(_ *cobra.Command, _ []string) error {
			manPage, err := mcobra.NewManPage(1, Command) //.
			if err != nil {
				return err
			}

			manPage = manPage.WithSection("Copyright", "(C) 2021-2023 Charmbracelet, Inc.\n"+
				"Released under MIT license.")
			fmt.Println(manPage.Build(roff.NewDocument()))
			return nil
		},
	}
)

func init() {
	cmd.ConfigFlags.Register(Command.PersistentFlags())
	Command.AddCommand(
		manCmd,
		serve.Command,
		hook.Command,
		admin.Command,
		browse.Command,
		config.Command,
	)
	Command.CompletionOptions.HiddenDefaultCmd = true
}
