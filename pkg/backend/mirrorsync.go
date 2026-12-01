package backend

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/ssrf"
)

// errRemoteGroupName is returned when a remotes.<group> setting has the name
// of a remote a mirror sync fetches from.
var errRemoteGroupName = errors.New("a remotes.<group> setting has the name of a remote")

// errNoRemoteToUpdate is returned when every remote of a mirror is set to be
// left out of remote updates.
var errNoRemoteToUpdate = errors.New("every remote is set to be skipped by remote updates")

// MirrorSync is a mirror sync whose remotes have been checked, ready to run.
type MirrorSync struct {
	path  string
	names []string
	// prune holds the remotes fetched with git's --prune; see Run.
	prune map[string]bool
	// Remotes are the checked remotes the sync reaches. Run must be given
	// the environment RemoteGitEnv builds for them.
	Remotes []ssrf.ValidatedGitRemote
}

// PrepareMirrorSync checks the remotes a sync of the mirror at path fetches
// from, and returns the sync.
//
// The sync fetches from the remotes git's remote update fetches from: every
// remote except those whose remote.<name>.skipDefaultUpdate or
// remote.<name>.skipFetchAll is true. Every URL of each of them is checked
// (see ValidateRepositoryRemotes). The sync names them on the command line,
// so git fetches from those remotes and no other: with no remote named, git
// chooses where to fetch from itself, from branch.<name>.remote or a
// remotes.default group, which may name a URL rather than a configured
// remote. git remote update is not used, because it reads a last remote
// named "default" as a request to fetch from every remote.
//
// git reads a name as a remote group before a remote, so the sync is refused
// while a remotes.<group> setting has the name of one of the remotes. A
// remote whose name starts with a dash is refused too: git fetch passes each
// remote's name on to another git fetch, where it would be read as an
// option.
func PrepareMirrorSync(ctx context.Context, path string, policy ssrf.GitRemotePolicy) (*MirrorSync, error) {
	out, err := git.NewCommand("remote").WithContext(ctx).RunInDir(path)
	if err != nil {
		return nil, fmt.Errorf("listing remotes: %w", err)
	}
	all := strings.Fields(string(out))
	if len(all) == 0 {
		return nil, errors.New("no remote configured")
	}
	skipped, err := remotesSkippedByUpdates(ctx, path)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range all {
		if skipped[name] {
			continue
		}
		if strings.HasPrefix(name, "-") {
			return nil, fmt.Errorf("remote %q: name starts with a dash", name)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, errNoRemoteToUpdate
	}

	remotes, err := ValidateRepositoryRemotes(ctx, path, policy, false, names...)
	if err != nil {
		return nil, err
	}

	groups, err := gitConfigEntries(ctx, path, `^remotes\.`)
	if err != nil {
		return nil, fmt.Errorf("reading remote groups: %w", err)
	}
	for _, entry := range groups {
		key, _, _ := strings.Cut(entry, "\n")
		group := strings.TrimPrefix(key, "remotes.")
		for _, name := range names {
			if strings.EqualFold(group, name) {
				return nil, fmt.Errorf("remote %q: %w", name, errRemoteGroupName)
			}
		}
	}

	prune, err := remotesToPrune(ctx, path, all, names)
	if err != nil {
		return nil, err
	}
	return &MirrorSync{path: path, names: names, prune: prune, Remotes: remotes}, nil
}

// Run fetches from each of the sync's remotes in turn, naming it on the
// command line. env must be the environment RemoteGitEnv builds for
// s.Remotes; every fetch runs with it.
//
// Refs a remote no longer has are removed only by git itself: a remote is
// fetched with --prune, so git removes the refs it writes that are gone from
// the remote, judged by what the remote advertised to that same fetch, only
// when nothing that fetch could remove can be written by another of the
// repository's remotes (see remotesToPrune). Any other remote is fetched
// with --no-prune, and nothing is removed for it: a mirror remote's
// +refs/*:refs/* beside a tracking remote's refs/remotes/<name>/* keeps both
// remotes' refs. The sync itself lists no refs and removes none.
func (s *MirrorSync) Run(ctx context.Context, env []string) error {
	var errs []error
	for _, name := range s.names {
		prune := "--no-prune"
		if s.prune[name] {
			prune = "--prune"
		}
		if _, err := s.git(ctx, env, "fetch", prune, "--", name); err != nil {
			errs = append(errs, fmt.Errorf("fetching from remote %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// git runs a git command in the repository with env.
func (s *MirrorSync) git(ctx context.Context, env []string, args ...string) ([]byte, error) {
	cmd := git.NewCommand(args...).WithContext(ctx)
	cmd.AddEnvs(env...)
	return cmd.RunInDir(s.path)
}

// refNamespaces are the refs a remote's fetch may remove when it prunes and
// the refs it writes, as ref patterns: a ref name, or a name with one "*"
// standing for any text.
type refNamespaces struct {
	prunes, writes []string
}

// remotesToPrune returns which of the participating remotes a sync may fetch
// with --prune: those for which no ref their fetch could remove can be
// written by the fetch of another of the repository's remotes, all of them
// counted, whether they take part in the sync or not.
//
// A fetch with --prune may remove the refs its refspecs write, and the tags
// under refs/tags/ when tag pruning is on (remote.<name>.pruneTags, or else
// fetch.pruneTags). A fetch writes the refs its refspecs write, and tags
// under refs/tags/ unless remote.<name>.tagOpt is --no-tags. Negative
// refspecs are not taken into account, which can only keep a remote from
// pruning.
func remotesToPrune(ctx context.Context, path string, all, participating []string) (map[string]bool, error) {
	spaces := make(map[string]refNamespaces, len(all))
	for _, name := range all {
		ns, err := remoteNamespaces(ctx, path, name)
		if err != nil {
			return nil, fmt.Errorf("remote %q: %w", name, err)
		}
		spaces[name] = ns
	}

	prune := map[string]bool{}
	for _, name := range participating {
		prune[name] = true
	check:
		for _, other := range all {
			if other == name {
				continue
			}
			for _, p := range spaces[name].prunes {
				for _, w := range spaces[other].writes {
					if refPatternsOverlap(p, w) {
						prune[name] = false
						break check
					}
				}
			}
		}
	}
	return prune, nil
}

// remoteNamespaces reads the refs the named remote's fetch may remove when it
// prunes and the refs it writes; see remotesToPrune.
func remoteNamespaces(ctx context.Context, path, name string) (refNamespaces, error) {
	var ns refNamespaces
	specs, err := configValues(ctx, path, "remote."+name+".fetch")
	if err != nil {
		return ns, fmt.Errorf("reading its refspecs: %w", err)
	}
	for _, spec := range specs {
		if strings.HasPrefix(spec, "^") {
			continue
		}
		if _, dst, ok := strings.Cut(strings.TrimPrefix(spec, "+"), ":"); ok && dst != "" {
			ns.prunes = append(ns.prunes, dst)
			ns.writes = append(ns.writes, dst)
		}
	}

	tagOpts, err := configValues(ctx, path, "remote."+name+".tagOpt")
	if err != nil {
		return ns, fmt.Errorf("reading its tag option: %w", err)
	}
	if len(tagOpts) == 0 || tagOpts[len(tagOpts)-1] != "--no-tags" {
		ns.writes = append(ns.writes, "refs/tags/*")
	}

	pruneTags, set, err := configBool(ctx, path, "remote."+name+".pruneTags")
	if err == nil && !set {
		pruneTags, _, err = configBool(ctx, path, "fetch.pruneTags")
	}
	if err != nil {
		return ns, fmt.Errorf("reading its tag pruning setting: %w", err)
	}
	if pruneTags {
		ns.prunes = append(ns.prunes, "refs/tags/*")
	}
	return ns, nil
}

// configBool returns the boolean value of key in the configuration of the
// repository at path, and whether it is set.
func configBool(ctx context.Context, path, key string) (value, set bool, err error) {
	cmd := exec.CommandContext(ctx, "git", "config", "--type=bool", "--get", "--", key)
	cmd.Dir = path
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return false, false, nil
		}
		return false, false, err
	}
	return strings.TrimSpace(string(out)) == "true", true, nil
}

// refPatternsOverlap reports whether some ref name matches both ref
// patterns. A pattern is a ref name, or a name with one "*" that matches any
// text, as in refspecs.
func refPatternsOverlap(a, b string) bool {
	aPrefix, aSuffix, aGlob := strings.Cut(a, "*")
	bPrefix, bSuffix, bGlob := strings.Cut(b, "*")
	switch {
	case !aGlob && !bGlob:
		return a == b
	case !aGlob:
		return matchesRefPattern(a, bPrefix, bSuffix)
	case !bGlob:
		return matchesRefPattern(b, aPrefix, aSuffix)
	}
	// A name long enough to start with the longer prefix and end with the
	// longer suffix matches both, provided one prefix starts the other and
	// one suffix ends the other.
	return (strings.HasPrefix(aPrefix, bPrefix) || strings.HasPrefix(bPrefix, aPrefix)) &&
		(strings.HasSuffix(aSuffix, bSuffix) || strings.HasSuffix(bSuffix, aSuffix))
}

// matchesRefPattern reports whether name matches the pattern prefix*suffix.
func matchesRefPattern(name, prefix, suffix string) bool {
	return len(name) >= len(prefix)+len(suffix) && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, suffix)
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
