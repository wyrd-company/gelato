package backend

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ssrf"
)

// RemotePolicy returns the policy for git remotes supplied by user: the
// operator's allowed ssh hosts and, for a server admin, leave to name any ssh
// host when no allowed hosts are configured. A nil user gets neither.
func RemotePolicy(cfg *config.Config, user proto.User) ssrf.GitRemotePolicy {
	return ssrf.GitRemotePolicy{
		AllowedSSHHosts: cfg.SSH.AllowedHosts(),
		AllowAnySSHHost: user != nil && user.IsAdmin(),
	}
}

// RepositoryRemotePolicy returns the policy for the stored remotes of repo,
// used when a mirror syncs or a remote push runs and no user is acting.
//
// A repository's owner stands in for whoever imported it, with the owner's
// current admin status. An owner that cannot be looked up gets the policy of
// no user, which refuses ssh remotes unless allowed hosts are configured.
//
// A repository with no owning user was created by a user signed in with a
// certificate, whose identity is not stored. It gets a server admin's
// policy: its remotes passed the importer's policy at import, nothing a user
// can do changes them afterwards, and configured allowed hosts still apply
// to it.
func (d *Backend) RepositoryRemotePolicy(ctx context.Context, repo proto.Repository) ssrf.GitRemotePolicy {
	if repo.UserID() == 0 {
		return ssrf.GitRemotePolicy{
			AllowedSSHHosts: d.cfg.SSH.AllowedHosts(),
			AllowAnySSHHost: true,
		}
	}

	owner, err := d.UserByID(ctx, repo.UserID())
	if err != nil {
		d.logger.Warn("repository owner not found; applying the remote policy of no user", "repo", repo.Name(), "err", err)
		owner = nil
	}
	return RemotePolicy(d.cfg, owner)
}

// ValidateRepositoryRemotes checks every URL git uses for the named remotes
// of the repository at path, and returns the results for RemoteGitEnv. It
// checks the fetch URLs, or the push URLs when push is true, as git reports
// them after any url.<base>.insteadOf rewriting. With no names it checks
// every remote.
//
// A remote that cannot be read or checked is an error: a git command must
// not reach a remote that was not checked.
func ValidateRepositoryRemotes(ctx context.Context, path string, policy ssrf.GitRemotePolicy, push bool, names ...string) ([]ssrf.ValidatedGitRemote, error) {
	if len(names) == 0 {
		out, err := git.NewCommand("remote").WithContext(ctx).RunInDir(path)
		if err != nil {
			return nil, fmt.Errorf("listing remotes: %w", err)
		}
		names = strings.Fields(string(out))
	}
	if len(names) == 0 {
		return nil, errors.New("no remote configured")
	}

	var remotes []ssrf.ValidatedGitRemote
	for _, name := range names {
		args := []string{"remote", "get-url", "--all"}
		if push {
			args = append(args, "--push")
		}
		out, err := git.NewCommand(append(args, "--", name)...).WithContext(ctx).RunInDir(path)
		if err != nil {
			return nil, fmt.Errorf("remote %q: reading its URL: %w", name, err)
		}
		urls := strings.Fields(string(out))
		if len(urls) == 0 {
			return nil, fmt.Errorf("remote %q: no URL configured", name)
		}
		for _, u := range urls {
			v, err := ssrf.ValidateGitRemote(u, policy)
			if err != nil {
				return nil, fmt.Errorf("remote %q: %w", name, err)
			}
			remotes = append(remotes, v)
		}
	}

	return remotes, nil
}

// validateImportRemote checks a remote supplied for an import and maps a
// refusal to the error the user sees: unauthorized, when only a server admin
// may name an ssh host, or not a usable remote. The result must be rendered
// with RemoteGitEnv and applied to the clone.
func validateImportRemote(remote string, policy ssrf.GitRemotePolicy) (ssrf.ValidatedGitRemote, error) {
	v, err := ssrf.ValidateGitRemote(remote, policy)
	switch {
	case errors.Is(err, ssrf.ErrSSHRequiresAdmin):
		return ssrf.ValidatedGitRemote{}, proto.ErrUnauthorized
	case err != nil:
		return ssrf.ValidatedGitRemote{}, fmt.Errorf("%w: %w", proto.ErrInvalidRemote, err)
	}
	return v, nil
}

// redactRemote removes any password from a remote URL so it can be logged.
// scp-style remotes have no password to remove and pass through unchanged.
func redactRemote(remote string) string {
	u, err := url.Parse(remote)
	if err != nil || u.User == nil {
		return remote
	}
	return u.Redacted()
}
