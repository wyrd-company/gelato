package cmd

import (
	"context"
	"errors"

	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/utils"
)

func collabCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "collab",
		Aliases: []string{"collabs", "collaborator", "collaborators"},
		Short:   "Manage collaborators",
	}

	cmd.AddCommand(
		collabAddCommand(),
		collabRemoveCommand(),
		collabListCommand(),
	)

	return cmd
}

// checkCollabGrant reports whether the caller may give a collaborator level on
// repo. Server admins may give any level. Other callers must be signed in and
// may give at most their own access level on the repository, so a read-write
// collaborator cannot make anyone an admin.
func checkCollabGrant(ctx context.Context, repo string, level access.AccessLevel) error {
	if isServerAdmin(ctx) {
		return nil
	}

	user := proto.UserFromContext(ctx)
	if user == nil {
		return proto.ErrUnauthorized
	}

	if level > backend.FromContext(ctx).AccessLevelForUser(ctx, repo, user) {
		return proto.ErrExceedsAccessLevel
	}

	return nil
}

// checkCollabDemote reports whether the caller may remove or replace
// username's collaborator entry on repo. Server admins may change any entry.
// Other callers must be signed in and may change only entries at or below
// their own access level on the repository.
func checkCollabDemote(ctx context.Context, repo string, username string) error {
	if isServerAdmin(ctx) {
		return nil
	}

	user := proto.UserFromContext(ctx)
	if user == nil {
		return proto.ErrUnauthorized
	}

	be := backend.FromContext(ctx)
	current, isCollab, err := be.IsCollaborator(ctx, repo, username)
	if err != nil {
		// No entry means the user is not a collaborator yet. Any other error
		// refuses the change.
		if errors.Is(err, db.ErrRecordNotFound) {
			return nil
		}
		return err
	}

	if isCollab && current > be.AccessLevelForUser(ctx, repo, user) {
		return proto.ErrExceedsAccessLevel
	}

	return nil
}

func collabAddCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "add REPOSITORY USERNAME [LEVEL]",
		Short:             "Add a collaborator to a repo",
		Long:              "Add a collaborator to a repo. LEVEL can be one of: no-access, read-only, read-write, or admin-access. Defaults to read-write. You can give up to your own access level on the repository; server admins can give any level.",
		Args:              cobra.RangeArgs(2, 3),
		PersistentPreRunE: requireRepo(access.ReadWriteAccess),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			be := backend.FromContext(ctx)
			repo := utils.SanitizeRepo(args[0])
			username := args[1]
			level := access.ReadWriteAccess
			if len(args) > 2 {
				level = access.ParseAccessLevel(args[2])
				if level < 0 {
					return access.ErrInvalidAccessLevel
				}
			}

			// A missing repository is reported before the level checks, so
			// it gets the same answer whatever level is asked for.
			if _, _, err := repoFromContext(ctx); err != nil {
				return err
			}

			if err := checkCollabGrant(ctx, repo, level); err != nil {
				return err
			}

			if err := checkCollabDemote(ctx, repo, username); err != nil {
				return err
			}

			return be.AddCollaborator(ctx, repo, username, level)
		},
	}

	return cmd
}

func collabRemoveCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "remove REPOSITORY USERNAME",
		Args:              cobra.ExactArgs(2),
		Short:             "Remove a collaborator from a repo",
		Long:              "Remove a collaborator from a repo. You can remove collaborators up to your own access level on the repository; server admins can remove any collaborator.",
		PersistentPreRunE: requireRepo(access.ReadWriteAccess),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			be := backend.FromContext(ctx)
			repo := utils.SanitizeRepo(args[0])
			username := args[1]

			if _, _, err := repoFromContext(ctx); err != nil {
				return err
			}

			if err := checkCollabDemote(ctx, repo, username); err != nil {
				return err
			}

			return be.RemoveCollaborator(ctx, repo, username)
		},
	}

	return cmd
}

func collabListCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "list REPOSITORY",
		Short:             "List collaborators for a repo",
		Args:              cobra.ExactArgs(1),
		PersistentPreRunE: requireRepo(access.ReadWriteAccess),
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			be := backend.FromContext(ctx)
			rr, _, err := repoFromContext(ctx)
			if err != nil {
				return err
			}

			collabs, err := be.Collaborators(ctx, rr.Name())
			if err != nil {
				return err
			}

			for _, c := range collabs {
				cmd.Println(c)
			}

			return nil
		},
	}

	return cmd
}
