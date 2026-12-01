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

	return &MirrorSync{path: path, names: names, Remotes: remotes}, nil
}

// Run fetches from the sync's remotes, then removes the refs their remotes
// no longer have. env must be the environment RemoteGitEnv builds for
// s.Remotes; every git command that reaches a remote runs with it and names
// the remote it reaches.
//
// git fetch --prune works out, for one remote at a time, which of the refs
// that remote's refspecs write are gone from it, so a remote whose refspecs
// cover another remote's tracking refs (a mirror's +refs/*:refs/*, beside a
// tracking remote's refs/remotes/<name>/*) would remove them, and which
// remote is fetched last would decide what stays. So the fetch does not
// prune, and the refs are pruned afterwards across all the remotes together:
// a ref is removed when the refspec of at least one remote writes it and
// none of the remotes whose refspecs write it still has its source, which
// is git's own rule for one remote applied to all of them.
func (s *MirrorSync) Run(ctx context.Context, env []string) error {
	if _, err := s.git(ctx, env, append([]string{"fetch", "--no-prune", "--multiple", "--"}, s.names...)...); err != nil {
		return fmt.Errorf("fetching: %w", err)
	}
	return s.prune(ctx, env)
}

// git runs a git command in the repository with env.
func (s *MirrorSync) git(ctx context.Context, env []string, args ...string) ([]byte, error) {
	cmd := git.NewCommand(args...).WithContext(ctx)
	cmd.AddEnvs(env...)
	return cmd.RunInDir(s.path)
}

// remoteRefs is a remote's fetch refspecs and the refs it has.
type remoteRefs struct {
	refspecs []refspec
	has      map[string]bool
}

// prune removes the refs no remote of the sync still provides; see Run.
func (s *MirrorSync) prune(ctx context.Context, env []string) error {
	var remotes []remoteRefs
	for _, name := range s.names {
		specs, err := configValues(ctx, s.path, "remote."+name+".fetch")
		if err != nil {
			return fmt.Errorf("remote %q: reading its refspecs: %w", name, err)
		}
		out, err := s.git(ctx, env, "ls-remote", "--", name)
		if err != nil {
			return fmt.Errorf("remote %q: listing its refs: %w", name, err)
		}
		r := remoteRefs{has: map[string]bool{}}
		for _, spec := range specs {
			r.refspecs = append(r.refspecs, parseRefspec(spec))
		}
		for _, line := range strings.Split(string(out), "\n") {
			if _, ref, ok := strings.Cut(line, "\t"); ok && !strings.HasSuffix(ref, "^{}") {
				r.has[ref] = true
			}
		}
		remotes = append(remotes, r)
	}

	out, err := git.NewCommand("for-each-ref", "--format=%(refname) %(symref)").WithContext(ctx).RunInDir(s.path)
	if err != nil {
		return fmt.Errorf("listing refs: %w", err)
	}
	var stale strings.Builder
	for _, line := range strings.Split(string(out), "\n") {
		ref, symref, _ := strings.Cut(line, " ")
		if ref == "" || symref != "" {
			continue
		}
		if isStaleRef(ref, remotes) {
			fmt.Fprintf(&stale, "delete %s\n", ref)
		}
	}
	if stale.Len() == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, "git", "update-ref", "--stdin")
	cmd.Dir = s.path
	cmd.Stdin = strings.NewReader(stale.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("removing refs: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// isStaleRef reports whether ref is written by the refspec of at least one
// remote and none of the remotes whose refspecs write it has its source.
func isStaleRef(ref string, remotes []remoteRefs) bool {
	written := false
	for _, r := range remotes {
		for _, src := range sourcesOf(ref, r.refspecs) {
			written = true
			if r.has[src] {
				return false
			}
		}
	}
	return written
}

// refspec is one fetch refspec: [+]src[:dst], or ^src for a negative one.
// A pattern refspec has one "*" in src and, if given, in dst.
type refspec struct {
	src, dst string
	negative bool
}

func parseRefspec(s string) refspec {
	if rest, ok := strings.CutPrefix(s, "^"); ok {
		return refspec{src: rest, negative: true}
	}
	s = strings.TrimPrefix(s, "+")
	src, dst, _ := strings.Cut(s, ":")
	return refspec{src: src, dst: dst}
}

// sourcesOf returns the remote refs the refspecs map onto the local ref, as
// git works them out for pruning: through every refspec with a destination,
// unless a source the ref maps back to is excluded by a negative refspec.
func sourcesOf(ref string, refspecs []refspec) []string {
	var sources []string
	for _, rs := range refspecs {
		if rs.negative || rs.dst == "" {
			continue
		}
		if src, ok := mapRefspec(rs.dst, rs.src, ref); ok {
			sources = append(sources, src)
		}
	}
	for _, src := range sources {
		for _, rs := range refspecs {
			if rs.negative {
				if _, ok := mapRefspec(rs.src, rs.src, src); ok {
					return nil
				}
			}
		}
	}
	return sources
}

// mapRefspec matches name against pattern and returns value with the part
// of name that "*" matched put in place of value's "*". Without "*", name
// must equal pattern, and value is returned as it is.
func mapRefspec(pattern, value, name string) (string, bool) {
	prefix, suffix, glob := strings.Cut(pattern, "*")
	if !glob {
		return value, name == pattern
	}
	if len(name) < len(prefix)+len(suffix) || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
		return "", false
	}
	middle := name[len(prefix) : len(name)-len(suffix)]
	valuePrefix, valueSuffix, _ := strings.Cut(value, "*")
	return valuePrefix + middle + valueSuffix, true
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
