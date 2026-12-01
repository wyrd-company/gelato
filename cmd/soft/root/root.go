// Package root assembles the gelato command line, so that the binary and the
// reference generator read the same command definitions.
package root

import (
	"fmt"

	mcobra "github.com/muesli/mango-cobra"
	"github.com/muesli/roff"
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/cmd/soft/admin"
	"github.com/wyrd-company/gelato/cmd/soft/browse"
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
		RunE: func(cmd *cobra.Command, args []string) error {
			return browse.Command.RunE(cmd, args)
		},
	}

	manCmd = &cobra.Command{
		Use:    "man",
		Short:  "Generate man pages",
		Args:   cobra.NoArgs,
		Hidden: true,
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
	Command.AddCommand(
		manCmd,
		serve.Command,
		hook.Command,
		admin.Command,
		browse.Command,
	)
	Command.CompletionOptions.HiddenDefaultCmd = true
}
