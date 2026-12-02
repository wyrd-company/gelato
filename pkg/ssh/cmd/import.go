package cmd

import (
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/proto"
)

// importCommand is the command for creating a new repository.
func importCommand() *cobra.Command {
	var private bool
	var description string
	var projectName string
	var mirror bool
	var hidden bool
	var lfs bool
	var lfsEndpoint string

	cmd := &cobra.Command{
		Use:   "import REPOSITORY REMOTE",
		Short: "Import a new repository from remote",
		Long:  "Import a new repository from remote. The import fetches Git LFS objects only with --lfs or --lfs-endpoint; without either, neither the import nor a mirror's later syncs fetch any.",
		Args:  cobra.ExactArgs(2),
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			return requireCreate(cmd.Context(), repoArg(args))
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			be := backend.FromContext(ctx)
			name := args[0]
			remote := args[1]
			if _, err := be.ImportRepository(ctx, name, commandUser(ctx), remote, proto.RepositoryOptions{
				Private:     private,
				Description: description,
				ProjectName: projectName,
				Mirror:      mirror,
				Hidden:      hidden,
				LFS:         lfs,
				LFSEndpoint: lfsEndpoint,
			}); err != nil {
				return err
			}

			return nil
		},
	}

	cmd.Flags().BoolVarP(&lfs, "lfs", "", false, "fetch Git LFS objects from the remote's http or https LFS endpoint (a git:// remote uses https; an ssh remote is refused unless --lfs-endpoint is given, which takes precedence), when LFS is enabled on the server")
	cmd.Flags().StringVarP(&lfsEndpoint, "lfs-endpoint", "", "", "fetch Git LFS objects from this http or https repository URL instead of the remote, when LFS is enabled on the server")
	cmd.Flags().BoolVarP(&mirror, "mirror", "m", false, "mirror the repository")
	cmd.Flags().BoolVarP(&private, "private", "p", false, "make the repository private")
	cmd.Flags().StringVarP(&description, "description", "d", "", "set the repository description")
	cmd.Flags().StringVarP(&projectName, "name", "n", "", "set the project name")
	cmd.Flags().BoolVarP(&hidden, "hidden", "H", false, "hide the repository from the UI")

	return cmd
}
