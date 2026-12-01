//go:build gelato_testscript

package ssh

import "github.com/spf13/cobra"

func init() {
	// test-panic fails by panicking, for scripts that check what the client
	// and the server log see when a command panics.
	testCommands = append(testCommands, func() *cobra.Command {
		return &cobra.Command{
			Use:    "test-panic",
			Hidden: true,
			RunE: func(*cobra.Command, []string) error {
				panic("test panic: internal detail")
			},
		}
	})
}
