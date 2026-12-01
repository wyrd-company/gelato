package cmd

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"text/template"
	"unicode"

	"charm.land/ssh"
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/sshutils"
	"github.com/wyrd-company/gelato/pkg/utils"
)

var templateFuncs = template.FuncMap{
	"trim":                    strings.TrimSpace,
	"trimRightSpace":          trimRightSpace,
	"trimTrailingWhitespaces": trimRightSpace,
	"rpad":                    rpad,
	"gt":                      cobra.Gt,
	"eq":                      cobra.Eq,
}

const (
	// UsageTemplate is the template used for the help output.
	UsageTemplate = `Usage:{{if .Runnable}}
  {{.UseLine}}{{end}}{{if .HasAvailableSubCommands}}
  {{.SSHCommand}}{{.CommandPath}} [command]{{end}}{{if gt (len .Aliases) 0}}

Aliases:
  {{.NameAndAliases}}{{end}}{{if .HasExample}}

Examples:
{{.Example}}{{end}}{{if .HasAvailableSubCommands}}{{$cmds := .Commands}}{{if eq (len .Groups) 0}}

Available Commands:{{range $cmds}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{else}}{{range $group := .Groups}}

{{.Title}}{{range $cmds}}{{if (and (eq .GroupID $group.ID) (or .IsAvailableCommand (eq .Name "help")))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{if not .AllChildCommandsHaveGroup}}

Additional Commands:{{range $cmds}}{{if (and (eq .GroupID "") (or .IsAvailableCommand (eq .Name "help")))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

Flags:
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

Global Flags:
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasHelpSubCommands}}

Additional help topics:{{range .Commands}}{{if .IsAdditionalHelpTopicCommand}}
  {{rpad .CommandPath .CommandPathPadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableSubCommands}}

Use "{{.SSHCommand}}{{.CommandPath}} [command] --help" for more information about a command.{{end}}
`
)

// RootCommand returns the command tree the SSH server runs for a session's
// command, holding the commands that cfg enables.
func RootCommand(cfg *config.Config) *cobra.Command {
	rootCmd := &cobra.Command{
		Short:        "Gelato is a self-hostable Git server for the command line.",
		SilenceUsage: true,
	}
	rootCmd.CompletionOptions.DisableDefaultCmd = true

	rootCmd.SetUsageTemplate(UsageTemplate)
	rootCmd.SetUsageFunc(UsageFunc)
	rootCmd.AddCommand(
		GitUploadPackCommand(),
		GitUploadArchiveCommand(),
		GitReceivePackCommand(),
		RepoCommand(),
		SettingsCommand(),
		InfoCommand(),
	)
	if !cfg.OpenBao.Enabled {
		rootCmd.AddCommand(
			UserCommand(),
			PubkeyCommand(),
			SetUsernameCommand(),
			JWTCommand(),
			TokenCommand(),
		)
	}

	if cfg.LFS.Enabled {
		rootCmd.AddCommand(
			GitLFSAuthenticateCommand(),
		)

		if cfg.LFS.SSHEnabled {
			rootCmd.AddCommand(
				GitLFSTransfer(),
			)
		}
	}

	return rootCmd
}

// UsageFunc is a function that can be used as a cobra.Command's
// UsageFunc to render the help output.
func UsageFunc(c *cobra.Command) error {
	ctx := c.Context()
	cfg := config.FromContext(ctx)
	hostname := "localhost"
	port := "23231"
	url, err := url.Parse(cfg.SSH.PublicURL)
	if err == nil {
		hostname = url.Hostname()
		port = url.Port()
	}

	sshCmd := "ssh"
	if port != "" && port != "22" {
		sshCmd += " -p " + port
	}

	sshCmd += " " + hostname
	t := template.New("usage")
	t.Funcs(templateFuncs)
	template.Must(t.Parse(c.UsageTemplate()))
	return t.Execute(c.OutOrStderr(), struct {
		*cobra.Command
		SSHCommand string
	}{
		Command:    c,
		SSHCommand: sshCmd,
	})
}

func trimRightSpace(s string) string {
	return strings.TrimRightFunc(s, unicode.IsSpace)
}

// rpad adds padding to the right of a string.
func rpad(s string, padding int) string {
	template := fmt.Sprintf("%%-%ds", padding)
	return fmt.Sprintf(template, s)
}

// CommandName returns the name of the command from the args.
func CommandName(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// denyRead is the answer for a caller who may not read the repository a
// command names, whether it is private, missing or cannot be read:
// "unauthorized" for an anonymous caller and "repository not found" for a
// signed-in one. Nothing is hidden from server admins, who are told the
// repository is not found.
func denyRead(ctx context.Context) error {
	if proto.UserFromContext(ctx) == nil && !isServerAdmin(ctx) {
		return proto.ErrUnauthorized
	}
	return proto.ErrRepoNotFound
}

// repoContextKey is the context key for the repoGate a command's gate stored.
type repoContextKey struct{}

// repoGate is the repository a command's gate looked up and the caller's
// access level for it.
type repoGate struct {
	repo  proto.Repository
	level access.AccessLevel
}

// requireRepo is the gate for a command whose first argument names an
// existing repository. The caller must be able to read it and hold at least
// need on it. Readability is decided first, so a caller who cannot read the
// repository gets denyRead's answer whether or not it exists; a caller who
// can read it but lacks need is unauthorized.
//
// The caller's level is their account's, or anonymous, level, as
// AccessLevelForUser gives it. Only commands that need admin access also
// count a configured admin key as a server admin (see readableRepo).
func requireRepo(need access.AccessLevel) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		repo, level := readableRepo(ctx, repoArg(args), need)
		if repo == nil {
			return denyRead(ctx)
		}

		cmd.SetContext(context.WithValue(ctx, repoContextKey{}, repoGate{repo: repo, level: level}))
		return requireLevel(cmd.Context(), need)
	}
}

// requireRepoAdmin is requireRepo for commands that need admin access to the
// repository. Anonymous callers never pass, even when anonymous access is
// admin.
func requireRepoAdmin(cmd *cobra.Command, args []string) error {
	if err := requireRepo(access.AdminAccess)(cmd, args); err != nil {
		return err
	}

	ctx := cmd.Context()
	if proto.UserFromContext(ctx) == nil && !isServerAdmin(ctx) {
		return proto.ErrUnauthorized
	}
	return nil
}

// requireLevel checks the level requireRepo stored against need. Commands
// that both read and change a setting check the change with it.
func requireLevel(ctx context.Context, need access.AccessLevel) error {
	if _, level, _ := repoFromContext(ctx); level < need {
		return proto.ErrUnauthorized
	}
	return nil
}

// readableRepo looks a repository up for the caller (see backend.Readable).
// For a command that needs admin access, a server admin, including the
// holder of a configured admin key whatever their account, has admin access
// to every repository that can be read, under the name it is stored under.
// Other commands decide by the caller's account alone.
func readableRepo(ctx context.Context, name string, need access.AccessLevel) (proto.Repository, access.AccessLevel) {
	be := backend.FromContext(ctx)
	if need >= access.AdminAccess && isServerAdmin(ctx) {
		repo, _ := be.Repository(ctx, name)
		if repo == nil || repo.Name() != name {
			return nil, access.AdminAccess
		}
		return repo, access.AdminAccess
	}
	return be.Readable(ctx, name, proto.UserFromContext(ctx))
}

// repoFromContext returns the repository requireRepo looked up and the
// caller's level for it. The error is denyRead's answer when a command runs
// without the gate.
func repoFromContext(ctx context.Context) (proto.Repository, access.AccessLevel, error) {
	gate, _ := ctx.Value(repoContextKey{}).(repoGate)
	if gate.repo == nil {
		return nil, gate.level, denyRead(ctx)
	}
	return gate.repo, gate.level, nil
}

// repoArg returns the repository name a command's first argument gives.
func repoArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return utils.SanitizeRepo(args[0])
}

// IsPublicKeyAdmin returns true if the given public key is an admin key from
// the initial_admin_keys config or environment field.
func IsPublicKeyAdmin(cfg *config.Config, pk ssh.PublicKey) bool {
	for _, k := range cfg.AdminKeys() {
		if sshutils.KeysEqual(pk, k) {
			return true
		}
	}
	return false
}

// isServerAdmin reports whether the caller is a server admin: their public
// key is one of the configured admin keys, or their account (or certificate
// identity) has the admin flag. Repository access levels play no part.
func isServerAdmin(ctx context.Context) bool {
	if IsPublicKeyAdmin(config.FromContext(ctx), sshutils.PublicKeyFromContext(ctx)) {
		return true
	}

	user := proto.UserFromContext(ctx)
	return user != nil && user.IsAdmin()
}

func checkIfServerAdmin(cmd *cobra.Command, _ []string) error {
	if isServerAdmin(cmd.Context()) {
		return nil
	}

	return proto.ErrUnauthorized
}

// checkIfCollab is the gate for create and import, whose first argument
// names a repository that should not exist yet: the caller needs write access
// to that name. It cannot hide whether the name is taken, because a name that
// is taken cannot be created.
func checkIfCollab(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	if backend.FromContext(ctx).AccessLevelForUser(ctx, repoArg(args), proto.UserFromContext(ctx)) < access.ReadWriteAccess {
		return proto.ErrUnauthorized
	}
	return nil
}
