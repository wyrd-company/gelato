package cmd

import (
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/utils"
)

func renameCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "rename REPOSITORY NEW_NAME",
		Aliases:           []string{"mv", "move"},
		Short:             "Rename an existing repository",
		Args:              cobra.ExactArgs(2),
		PersistentPreRunE: requireRepo(access.ReadWriteAccess),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			be := backend.FromContext(ctx)
			oldName := repoArg(args)

			// The new name follows the rule for creating a repository:
			// the caller needs write access to the name the repository is
			// then stored under.
			newName := utils.SanitizeRepo(args[1])
			if be.AccessLevelForUser(ctx, newName, proto.UserFromContext(ctx)) < access.ReadWriteAccess {
				return proto.ErrUnauthorized
			}

			return be.RenameRepository(ctx, oldName, newName)
		},
	}

	return cmd
}
