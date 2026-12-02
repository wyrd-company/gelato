package cmd

import (
	"context"
	"errors"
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
	gossh "golang.org/x/crypto/ssh"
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
	if isAnonymous(ctx) {
		return proto.ErrUnauthorized
	}
	return proto.ErrRepoNotFound
}

// isAnonymous reports whether the caller is anonymous: they have no account
// and no certificate identity, and their key, if they have one, is not a
// configured admin key.
func isAnonymous(ctx context.Context) bool {
	return commandUser(ctx) == nil
}

// requireIdentified refuses an anonymous caller. Anonymous callers have Git
// access up to the anonymous access level, but whatever that level is, they
// never change a repository or its settings by command, nor administer one.
func requireIdentified(ctx context.Context) error {
	if isAnonymous(ctx) {
		return proto.ErrUnauthorized
	}
	return nil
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
// The caller's level is the one backend.Readable gives the user the command
// acts as (see commandUser): a server admin, including the holder of a
// configured admin key, has admin access to every repository that can be
// read, under the name it is stored under.
func requireRepo(need access.AccessLevel) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		repo, level := backend.FromContext(ctx).Readable(ctx, repoArg(args), commandUser(ctx))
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
	return requireIdentified(cmd.Context())
}

// requireRepoChange is requireRepo for commands that change the repository or
// its settings: the caller needs read-write access and must not be
// anonymous, whatever anonymous access allows.
func requireRepoChange(cmd *cobra.Command, args []string) error {
	if err := requireRepo(access.ReadWriteAccess)(cmd, args); err != nil {
		return err
	}
	return requireIdentified(cmd.Context())
}

// requireRepoDelete is requireRepoChange for repo delete, except that a
// server admin may also delete a name with no repository: whatever is at
// its path, such as what a create or an import that did not finish left
// there, keeps the name taken, and nobody else can reach it (see
// backend.AccessLevelForUser). A repository that exists but cannot be read
// gives no access, so it is still not found. The backend finds no
// repository when nothing is at the path.
func requireRepoDelete(cmd *cobra.Command, args []string) error {
	err := requireRepoChange(cmd, args)
	if !errors.Is(err, proto.ErrRepoNotFound) {
		return err
	}
	ctx := cmd.Context()
	user := commandUser(ctx)
	if user == nil || !user.IsAdmin() {
		return err
	}
	if repo, level := backend.FromContext(ctx).Readable(ctx, repoArg(args), user); repo != nil || level < access.AdminAccess {
		return err
	}
	return nil
}

// requireChange is the check for a change made by a command whose gate let
// it read the setting it changes: as requireRepoChange, the caller needs
// read-write access and must not be anonymous.
func requireChange(ctx context.Context) error {
	if err := requireLevel(ctx, access.ReadWriteAccess); err != nil {
		return err
	}
	return requireIdentified(ctx)
}

// requireLevel checks the level requireRepo stored against need.
func requireLevel(ctx context.Context, need access.AccessLevel) error {
	if _, level, _ := repoFromContext(ctx); level < need {
		return proto.ErrUnauthorized
	}
	return nil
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

// holdRepo holds the repository requireRepo looked up for a command that
// writes to it (see backend.HoldRepository). A repository renamed or deleted
// since it was looked up is not found.
func holdRepo(ctx context.Context, repo proto.Repository) (release func(), err error) {
	release, err = backend.FromContext(ctx).HoldRepository(ctx, repo)
	if errors.Is(err, proto.ErrRepoNotFound) {
		return nil, denyRead(ctx)
	}
	return release, err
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

// requireCreate is the check for a command that gives a repository the name
// name, which should not exist yet: create, import, and rename for its new
// name. The caller must not be anonymous, and the user the command acts as
// (see commandUser) needs write access to that name. It cannot hide whether
// the name is taken, because a name that is taken cannot be created.
func requireCreate(ctx context.Context, name string) error {
	if err := requireIdentified(ctx); err != nil {
		return err
	}
	if backend.FromContext(ctx).AccessLevelForUser(ctx, name, commandUser(ctx)) < access.ReadWriteAccess {
		return proto.ErrUnauthorized
	}
	return nil
}

// commandUser returns the user a repository command acts as: the caller's
// account or certificate identity, or nil for an anonymous caller. The holder
// of a configured admin key acts as a server admin (see configuredAdmin).
func commandUser(ctx context.Context) proto.User {
	user := proto.UserFromContext(ctx)
	if IsPublicKeyAdmin(config.FromContext(ctx), sshutils.PublicKeyFromContext(ctx)) {
		return configuredAdmin{account: user}
	}
	return user
}

// configuredAdmin is the holder of a configured admin key, as repository
// commands see them: a server admin, with the account the key belongs to, if
// any. That account owns the repositories they create. A key that belongs to
// no account, such as one added to the configuration after the first start,
// creates repositories with no owner, as a certificate identity does.
type configuredAdmin struct {
	account proto.User
}

var _ proto.User = configuredAdmin{}

// ID returns the account's ID, or 0 when the key belongs to no account.
func (a configuredAdmin) ID() int64 {
	if a.account == nil {
		return 0
	}
	return a.account.ID()
}

// Username returns the account's username, or "" when the key belongs to no
// account.
func (a configuredAdmin) Username() string {
	if a.account == nil {
		return ""
	}
	return a.account.Username()
}

// IsAdmin reports true: the holder of a configured admin key is a server
// admin.
func (configuredAdmin) IsAdmin() bool {
	return true
}

// PublicKeys returns the account's public keys.
func (a configuredAdmin) PublicKeys() []gossh.PublicKey {
	if a.account == nil {
		return nil
	}
	return a.account.PublicKeys()
}

// Password returns the account's password hash.
func (a configuredAdmin) Password() string {
	if a.account == nil {
		return ""
	}
	return a.account.Password()
}
