package backend

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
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

// errRemoteGroupName is returned when a remotes.<group> setting has the name
// of a remote a mirror sync fetches from.
var errRemoteGroupName = errors.New("a remotes.<group> setting has the name of a remote")

// errNoRemoteToUpdate is returned when every remote of a mirror is set to be
// left out of remote updates.
var errNoRemoteToUpdate = errors.New("every remote is set to be skipped by remote updates")

// MirrorSyncCommands returns the git commands a mirror sync runs in the
// repository at path, and the checked remotes they reach, for RemoteGitEnv.
//
// The sync fetches from the remotes git's remote update fetches from: every
// remote except those whose remote.<name>.skipDefaultUpdate or
// remote.<name>.skipFetchAll is true. It names them on the command line, so
// git fetches from those remotes and no other: with no remote named, git
// chooses where to fetch from itself, from branch.<name>.remote or a
// remotes.default group, which may name a URL rather than a configured
// remote. git remote update is not used, because it reads a last remote
// named "default" as a request to fetch from every remote.
//
// Every URL of each of those remotes is checked first (see
// ValidateRepositoryRemotes). git reads a name as a remote group before a
// remote, so the sync is refused while a remotes.<group> setting has the
// name of one of the remotes. A remote whose name starts with a dash is
// refused too: git fetch passes each remote's name on to another git fetch,
// where it would be read as an option.
func MirrorSyncCommands(ctx context.Context, path string, policy ssrf.GitRemotePolicy) ([][]string, []ssrf.ValidatedGitRemote, error) {
	out, err := git.NewCommand("remote").WithContext(ctx).RunInDir(path)
	if err != nil {
		return nil, nil, fmt.Errorf("listing remotes: %w", err)
	}
	all := strings.Fields(string(out))
	if len(all) == 0 {
		return nil, nil, errors.New("no remote configured")
	}
	skipped, err := remotesSkippedByUpdates(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	var names []string
	for _, name := range all {
		if skipped[name] {
			continue
		}
		if strings.HasPrefix(name, "-") {
			return nil, nil, fmt.Errorf("remote %q: name starts with a dash", name)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, nil, errNoRemoteToUpdate
	}

	remotes, err := ValidateRepositoryRemotes(ctx, path, policy, false, names...)
	if err != nil {
		return nil, nil, err
	}

	groups, err := gitConfigEntries(ctx, path, `^remotes\.`)
	if err != nil {
		return nil, nil, fmt.Errorf("reading remote groups: %w", err)
	}
	for _, entry := range groups {
		key, _, _ := strings.Cut(entry, "\n")
		group := strings.TrimPrefix(key, "remotes.")
		for _, name := range names {
			if strings.EqualFold(group, name) {
				return nil, nil, fmt.Errorf("remote %q: %w", name, errRemoteGroupName)
			}
		}
	}

	return [][]string{
		append([]string{"fetch", "--prune", "--multiple", "--"}, names...),
	}, remotes, nil
}

// remotesSkippedByUpdates returns the names of the remotes of the
// repository at path that git's remote update leaves out: those whose
// remote.<name>.skipDefaultUpdate or remote.<name>.skipFetchAll is true. As
// in git, the two settings are one switch, and the last one read decides.
func remotesSkippedByUpdates(ctx context.Context, path string) (map[string]bool, error) {
	cmd := exec.CommandContext(ctx, "git", "config", "--includes", "-z", "--type=bool",
		"--get-regexp", `^remote\..+\.(skipdefaultupdate|skipfetchall)$`)
	cmd.Dir = path
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(out) == 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("reading remote update settings: %w", err)
	}
	skipped := map[string]bool{}
	for _, entry := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		key, value, _ := strings.Cut(entry, "\n")
		name := strings.TrimPrefix(key, "remote.")
		if i := strings.LastIndexByte(name, '.'); i >= 0 {
			skipped[name[:i]] = value == "true"
		}
	}
	return skipped, nil
}

// ValidateRepositoryRemotes checks every URL git uses for the named remotes
// of the repository at path, and returns the results for RemoteGitEnv. It
// checks the fetch URLs, or, when push is true, the push URLs (pushurl, or
// url when the remote has none), as they are written in the configuration.
// With no names it checks every remote.
//
// git rewrites a URL that a url.<base>.insteadOf or pushInsteadOf rule
// matches. Such a remote is refused rather than followed, so the URL that
// was checked is the URL git uses.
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

	rules, err := urlRewriteRules(ctx, path)
	if err != nil {
		return nil, err
	}

	var remotes []ssrf.ValidatedGitRemote
	for _, name := range names {
		fetchURLs, err := configValues(ctx, path, "remote."+name+".url")
		if err != nil {
			return nil, fmt.Errorf("remote %q: reading its URL: %w", name, err)
		}
		pushURLs, err := configValues(ctx, path, "remote."+name+".pushurl")
		if err != nil {
			return nil, fmt.Errorf("remote %q: reading its push URL: %w", name, err)
		}
		if err := refuseRewrittenURLs(rules, append(fetchURLs, pushURLs...)...); err != nil {
			return nil, fmt.Errorf("remote %q: %w", name, err)
		}

		urls := fetchURLs
		if push && len(pushURLs) > 0 {
			urls = pushURLs
		}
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

// errRewrittenURL is returned for a URL that a url.<base>.insteadOf or
// pushInsteadOf rule in git's configuration would rewrite.
var errRewrittenURL = errors.New("URL is rewritten by url.<base>.insteadOf or pushInsteadOf in git configuration")

// urlRewriteRules returns the URL prefixes that url.<base>.insteadOf and
// url.<base>.pushInsteadOf rules rewrite, as git run in the repository at
// dir reads them: system, global, the repository's own and command-line
// configuration, with their includes. The command runs with the server's
// environment only, so Gelato's own address pins are not among them.
func urlRewriteRules(ctx context.Context, dir string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "config", "--includes", "-z",
		"--get-regexp", `^url\..*\.(insteadof|pushinsteadof)$`)
	cmd.Dir = dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		// Exit status 1 with no output: no rule is configured.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(out) == 0 && stderr.Len() == 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("reading url rewrite rules: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	// Each entry is "<key>\n<value>\0", or "<key>\0" for a key written with
	// no value. git refuses a rule with no value as bad configuration, so it
	// rewrites nothing; an empty value is a prefix every URL starts with.
	var prefixes []string
	for _, entry := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if _, value, hasValue := strings.Cut(entry, "\n"); hasValue {
			prefixes = append(prefixes, value)
		}
	}
	return prefixes, nil
}

// refuseRewrittenURLs returns errRewrittenURL if any rule prefix (see
// urlRewriteRules) is a prefix of any of urls, as git's alias_url matches
// them; an empty prefix matches every URL. The error names no URL, since a
// URL can carry credentials and the error reaches logs and callers.
func refuseRewrittenURLs(prefixes []string, urls ...string) error {
	for _, u := range urls {
		for _, p := range prefixes {
			if strings.HasPrefix(u, p) {
				return errRewrittenURL
			}
		}
	}
	return nil
}

// configValues returns every value of key in the configuration of the
// repository at path, or none.
func configValues(ctx context.Context, path, key string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "config", "-z", "--get-all", "--", key)
	cmd.Dir = path
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"), nil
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
