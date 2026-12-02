package cmd

import (
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/sshutils"
)

// InfoCommand returns a command that shows the user's info
func InfoCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "info",
		Short: "Show your info",
		Long: "Show your info. The output gives your username and whether you are a server admin. " +
			"With certificate sign-in it lists your certificate's principals. " +
			"With a public-key account it lists your registered public keys.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if identity, ok := proto.UserFromContext(ctx).(*certauth.Identity); ok {
				cmd.Printf("Username: %s\n", identity.Username())
				cmd.Printf("Admin: %t\n", isServerAdmin(ctx))
				cmd.Printf("Principals:\n")
				for _, principal := range identity.Principals() {
					cmd.Printf("  %q\n", principal)
				}
				return nil
			}

			be := backend.FromContext(ctx)
			pk := sshutils.PublicKeyFromContext(ctx)
			user, err := be.UserByPublicKey(ctx, pk)
			if err != nil {
				return err
			}

			cmd.Printf("Username: %s\n", user.Username())
			cmd.Printf("Admin: %t\n", user.IsAdmin())
			cmd.Printf("Public keys:\n")
			for _, pk := range user.PublicKeys() {
				cmd.Printf("  %s\n", sshutils.MarshalAuthorizedKey(pk))
			}
			return nil
		},
	}

	return cmd
}
