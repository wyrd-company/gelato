package backend

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/ssrf"
)

// errRemoteGroupName is returned when a remotes.<group> setting has the name
// of a remote a mirror sync fetches from.
var errRemoteGroupName = errors.New("a remotes.<group> setting has the name of a remote")

// errNoRemoteToUpdate is returned when every remote of a mirror is set to be
// left out of remote updates.
var errNoRemoteToUpdate = errors.New("every remote is set to be skipped by remote updates")

// ErrMirrorSyncRunning is returned by MirrorSync.Run when another sync of the
// same repository is running.
var ErrMirrorSyncRunning = errors.New("another sync of the repository is running")

// repositoryLocks holds, for each repository path, a channel with room for
// one value: whoever puts a value in it runs git commands that fetch into,
// prune or push from the repository.
var repositoryLocks sync.Map

// repositoryLock returns the lock of the repository at path.
func repositoryLock(path string) chan struct{} {
	lock, _ := repositoryLocks.LoadOrStore(filepath.Clean(path), make(chan struct{}, 1))
	return lock.(chan struct{})
}

// waitForRepository takes the lock of the repository at path, waiting for a
// sync of it that is running, and returns the function that releases it,
// or ctx's error if ctx ends first.
func waitForRepository(ctx context.Context, path string) (release func(), err error) {
	lock := repositoryLock(path)
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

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
// when remotesToPrune finds that nothing else can write the refs that fetch
// could remove. Any other remote is fetched with --no-prune, and nothing is
// removed for it. The sync itself lists no refs and removes none.
//
// Syncs of one repository do not overlap: while one runs, Run returns
// ErrMirrorSyncRunning at once for another, which then does nothing. A
// remote push of the repository waits for a running sync (see
// waitForRepository).
func (s *MirrorSync) Run(ctx context.Context, env []string) error {
	lock := repositoryLock(s.path)
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	default:
		return ErrMirrorSyncRunning
	}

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

// fullMirrorRefspec is the fetch refspec of a mirror remote, as git clone
// --mirror writes it.
const fullMirrorRefspec = "+refs/*:refs/*"

// remotesToPrune returns which of the participating remotes a sync may fetch
// with --prune: only those whose prunable refs nothing but their own fetch
// writes, so a ref git removes cannot have been written or refreshed by
// another remote or another sync.
//
// A mirror remote is pruned when it is the repository's only remote and its
// fetch refspec is exactly the full-mirror +refs/*:refs/*: the repository
// reproduces its source, so every ref the source no longer has is removed,
// tags included, and refs that exist only in the repository (pushed to it,
// for example) are removed too. That is what mirroring means.
//
// Any other remote may be pruned when tag pruning is off for it
// (remote.<name>.pruneTags, or else fetch.pruneTags), it has fetch refspecs
// and every destination of them lies under refs/remotes/<name>/, no other
// remote has a destination that could lie there, and no symbolic ref
// outside refs/remotes/<name>/ points there, since a fetch writes through a
// symbolic ref. Syncs of one repository do not overlap (see Run), and a
// remote push waits for a sync of its repository.
//
// Destinations are read as git reads them: an exact destination that does
// not start with refs/ also stands for the name git expands it to.
// Negative refspecs are not taken into account, which can only keep a
// remote from pruning. Every other remote is fetched with --no-prune,
// including a mirror remote beside another remote.
func remotesToPrune(ctx context.Context, path string, all, participating []string) (map[string]bool, error) {
	destinations := make(map[string][]string, len(all))
	refspecs := make(map[string][]string, len(all))
	for _, name := range all {
		specs, err := configValues(ctx, path, "remote."+name+".fetch")
		if err != nil {
			return nil, fmt.Errorf("remote %q: reading its refspecs: %w", name, err)
		}
		refspecs[name] = specs
		for _, spec := range specs {
			if strings.HasPrefix(spec, "^") {
				continue
			}
			if _, dst, ok := strings.Cut(strings.TrimPrefix(spec, "+"), ":"); ok && dst != "" {
				destinations[name] = append(destinations[name], destinationForms(dst)...)
			}
		}
	}

	prune := map[string]bool{}
	if len(all) == 1 && len(participating) == 1 && participating[0] == all[0] &&
		slices.Equal(refspecs[all[0]], []string{fullMirrorRefspec}) {
		prune[all[0]] = true
		return prune, nil
	}

	symrefs, symrefsKnown := symbolicRefs(ctx, path)

	for _, name := range participating {
		own := "refs/remotes/" + name + "/"
		pruneTags, set, err := configBool(ctx, path, "remote."+name+".pruneTags")
		if err == nil && !set {
			pruneTags, _, err = configBool(ctx, path, "fetch.pruneTags")
		}
		if err != nil {
			return nil, fmt.Errorf("remote %q: reading its tag pruning setting: %w", name, err)
		}
		prune[name] = symrefsKnown && !pruneTags && len(destinations[name]) > 0 &&
			allUnder(destinations[name], own) && !othersReach(destinations, name, own) && !symrefsInto(symrefs, own)
	}
	return prune, nil
}

// errUnknownRef stops the scan of symbolic refs at a ref it cannot read.
var errUnknownRef = errors.New("ref not understood")

// symbolicRefs returns the symbolic refs of the repository at path, by name,
// with their targets, including those whose target does not exist yet,
// which git for-each-ref does not list. They are read from the loose ref
// files, since a packed ref cannot be symbolic: a file holding "ref:
// <target>", or a symbolic link whose target starts with refs/ and is a
// valid ref name, which git reads as a symbolic ref to that ref (the older
// format). known is false when the scan cannot read the refs with
// certainty: refs not stored in files, a symbolic link to anything else, an
// entry that is neither a file nor a link, or any error. No remote is
// pruned then, but for a mirror's only remote; the sync still runs.
func symbolicRefs(ctx context.Context, path string) (refs map[string]string, known bool) {
	storage, err := configValues(ctx, path, "extensions.refStorage")
	if err != nil || (len(storage) > 0 && storage[len(storage)-1] != "files") {
		return nil, false
	}
	out, err := git.NewCommand("rev-parse", "--git-common-dir").WithContext(ctx).RunInDir(path)
	if err != nil {
		return nil, false
	}
	gitDir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(path, gitDir)
	}

	refs = map[string]string{}
	err = filepath.WalkDir(filepath.Join(gitDir, "refs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(gitDir, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(target, "refs/") || !validRefName(ctx, target) {
				return errUnknownRef
			}
			refs[name] = target
		case d.Type().IsRegular():
			content, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if target, ok := strings.CutPrefix(string(content), "ref: "); ok {
				refs[name] = strings.TrimSpace(target)
			}
		default:
			return errUnknownRef
		}
		return nil
	})
	if err != nil {
		return nil, false
	}
	return refs, true
}

// validRefName reports whether git accepts name as a full ref name, by git's
// own rule (git check-ref-format, which git applies to the target of a
// symbolic link before it reads the link as a symbolic ref). Any failure to
// ask counts as not valid.
func validRefName(ctx context.Context, name string) bool {
	return exec.CommandContext(ctx, "git", "check-ref-format", name).Run() == nil
}

// destinationForms returns the ref names or patterns a refspec destination
// can stand for: the destination itself and, for an exact destination that
// does not start with refs/, the name git expands it to (refs/ before
// heads/, tags/ and remotes/, refs/heads/ before anything else).
func destinationForms(dst string) []string {
	if strings.HasPrefix(dst, "refs/") || strings.Contains(dst, "*") {
		return []string{dst}
	}
	for _, short := range []string{"heads/", "tags/", "remotes/"} {
		if strings.HasPrefix(dst, short) {
			return []string{dst, "refs/" + dst}
		}
	}
	return []string{dst, "refs/heads/" + dst}
}

// allUnder reports whether every destination lies under prefix: an exact
// name starting with it, or a pattern whose part before "*" does.
func allUnder(destinations []string, prefix string) bool {
	for _, d := range destinations {
		before, _, _ := strings.Cut(d, "*")
		if !strings.HasPrefix(before, prefix) {
			return false
		}
	}
	return true
}

// othersReach reports whether a remote other than name has a destination
// that could lie under prefix.
func othersReach(destinations map[string][]string, name, prefix string) bool {
	for other, ds := range destinations {
		if other == name {
			continue
		}
		for _, d := range ds {
			before, _, glob := strings.Cut(d, "*")
			if strings.HasPrefix(before, prefix) || (glob && strings.HasPrefix(prefix, before)) {
				return true
			}
		}
	}
	return false
}

// symrefsInto reports whether a symbolic ref outside prefix points to a ref
// under it.
func symrefsInto(symrefs map[string]string, prefix string) bool {
	for ref, target := range symrefs {
		if !strings.HasPrefix(ref, prefix) && strings.HasPrefix(target, prefix) {
			return true
		}
	}
	return false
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
