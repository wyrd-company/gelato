package backend

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/hooks"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/utils"
	"github.com/wyrd-company/gelato/pkg/webhook"
)

// CreateRepository creates a new repository.
//
// A repository is created by a user: a database user, who owns it, or a user
// authenticated with an OpenBao SSH certificate, whose repository has no
// owner. A request with no user is refused with proto.ErrUnauthorized, even
// when anonymous access would let it write.
//
// It implements backend.Backend.
func (d *Backend) CreateRepository(ctx context.Context, name string, user proto.User, opts proto.RepositoryOptions) (proto.Repository, error) {
	r, release, err := d.createRepository(ctx, name, user, opts)
	if err != nil {
		return nil, err
	}
	release()
	return r, nil
}

// CreateRepositoryForPush creates the repository a push to a missing name
// creates, as CreateRepository does, and holds its name until the push is
// done: nothing else writes to, renames or deletes the repository until
// then. The caller calls finish once, with whether the push succeeded. When
// it did not, finish removes the repository, by its ID, also when ctx has
// ended, so a failed push leaves nothing behind.
func (d *Backend) CreateRepositoryForPush(ctx context.Context, name string, user proto.User, opts proto.RepositoryOptions) (_ proto.Repository, finish func(pushed bool), _ error) {
	r, release, err := d.createRepository(ctx, name, user, opts)
	if err != nil {
		return nil, nil, err
	}
	return r, func(pushed bool) {
		defer release()
		if pushed {
			return
		}
		if err := d.discardRepository(context.WithoutCancel(ctx), r, 0); err != nil {
			d.logger.Error("failed to remove the repository a failed push created", "repo", r.Name(), "err", err)
		}
	}, nil
}

// createRepository creates a repository, and returns it with its name still
// held (see claimNames) and the function that releases it.
func (d *Backend) createRepository(ctx context.Context, name string, user proto.User, opts proto.RepositoryOptions) (_ proto.Repository, release func(), err error) {
	if user == nil {
		return nil, nil, proto.ErrUnauthorized
	}

	name, err = repoName(name)
	if err != nil {
		return nil, nil, err
	}

	// A name an import is creating is taken.
	held, err := claimNames(ctx, claimChange, d.repoPath(name))
	if errors.Is(err, errNameImporting) {
		return nil, nil, proto.ErrRepoExist
	}
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			held()
		}
	}()

	// The create is recorded before it makes the directory, so that a
	// server that exits before the repository is registered leaves a record.
	// The next one to start drops that record and leaves whatever is at the
	// path as it is, logged, for a server admin to delete (see
	// RecoverRepositoryChanges). A directory that is already there is
	// refused first: it was not made by this create.
	rp := d.repoPath(name)
	if somethingAt(rp) {
		return nil, nil, proto.ErrRepoExist
	}
	change, err := d.recordNewChange(ctx, models.RepositoryChange{Kind: changeCreate, Name: name})
	if err != nil {
		return nil, nil, db.WrapError(err)
	}

	// Claiming the directory is what stops two creates, or a create and an
	// import or a rename, from taking one name: only one of them can make
	// the directory. A directory that is already there, with or without a
	// repository row, is never taken over.
	if err := claimRepoPath(rp); err != nil {
		d.clearChange(ctx, change)
		return nil, nil, err
	}
	reachedStep("create:claimed")

	if _, err := git.Init(rp, true); err != nil {
		d.logger.Debug("failed to create repository", "err", err)
		if rerr := os.RemoveAll(rp); rerr != nil {
			d.logger.Error("failed to remove the claimed repository directory", "err", rerr, "path", rp)
		} else {
			d.clearChange(ctx, change)
		}
		return nil, nil, err
	}

	r, err := d.registerRepository(ctx, name, user, opts, change, changeCreate)
	if err != nil {
		return nil, nil, err
	}
	d.publishRepositoryAdded(ctx, r, opts)
	return r, held, nil
}

// registerRepository records a repository whose directory the caller claimed
// and filled with a bare repository, and finishes setting it up. change is
// the record of the create or import (kind) under way: a create's record is
// removed in the transaction that records the repository, which finishes
// the create, and an import's gets the repository's ID, for the import to
// remove when it has finished (see importRepository). On failure it removes
// the directory, and then the record. It publishes no event: the caller does
// once the create or import has finished (see publishRepositoryAdded).
func (d *Backend) registerRepository(ctx context.Context, name string, user proto.User, opts proto.RepositoryOptions, change int64, kind string) (proto.Repository, error) {
	rp := d.repoPath(name)

	var userID int64
	if user != nil {
		userID = user.ID()
	}

	// The row is read back in the same transaction, so a repository is
	// returned only if it was committed, and a failure to read it rolls the
	// row back and removes the directory: a caller that gets an error has
	// nothing to clean up.
	var m models.Repo
	if err := d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		if err := d.store.CreateRepo(
			ctx,
			tx,
			name,
			userID,
			opts.ProjectName,
			opts.Description,
			opts.Private,
			opts.Hidden,
			opts.Mirror,
		); err != nil {
			return err
		}
		var err error
		if m, err = d.store.GetRepoByName(ctx, tx, name); err != nil {
			return err
		}
		if kind == changeCreate {
			if err := d.store.DeleteRepositoryChange(ctx, tx, change); err != nil {
				return err
			}
		} else if err := d.store.SetRepositoryChangeRepoID(ctx, tx, change, m.ID); err != nil {
			return err
		}

		if err := os.WriteFile(filepath.Join(rp, "description"), []byte(opts.Description), fs.ModePerm); err != nil {
			d.logger.Error("failed to write description", "repo", name, "err", err)
			return err
		}

		if !opts.Private {
			if err := os.WriteFile(filepath.Join(rp, "git-daemon-export-ok"), []byte{}, fs.ModePerm); err != nil {
				d.logger.Error("failed to write git-daemon-export-ok", "repo", name, "err", err)
				return err
			}
		}

		return hooks.GenerateHooks(ctx, d.cfg, name)
	}); err != nil {
		d.logger.Debug("failed to create repository in database", "err", err)
		if rerr := os.RemoveAll(rp); rerr != nil {
			d.logger.Error("failed to remove the repository directory", "err", rerr, "path", rp)
		} else {
			d.clearChange(ctx, change)
		}
		err = db.WrapError(err)
		if errors.Is(err, db.ErrDuplicateKey) {
			return nil, proto.ErrRepoExist
		}

		return nil, err
	}

	return &repo{path: rp, repo: m}, nil
}

// publishRepositoryAdded publishes the event for a repository whose create
// or import has finished. The caller still holds the repository's name, so
// no event of a later rename comes first.
func (d *Backend) publishRepositoryAdded(ctx context.Context, r proto.Repository, opts proto.RepositoryOptions) {
	source, _ := events.RepositorySourceFromContext(ctx)
	d.publishRepositoryEvent(ctx, messages.RepositoryEvent{
		Type:        messages.EventRepositoryAdded,
		Repository:  r.Name(),
		ProjectName: r.ProjectName(),
		Remote:      source.Remote,
		Mirror:      opts.Mirror || source.Mirror,
	})
}

// ImportRepository imports a repository from remote.
//
// Like CreateRepository, it refuses a request with no user, before cloning.
// It returns once the import has finished or failed. A failed import returns
// proto.ErrImportFailed and leaves nothing behind; the reason is in the
// server log. An import that does not finish within remote_fetch.timeout is
// stopped, and returns an error wrapping proto.ErrImportTimedOut that gives
// the limit; it too leaves nothing behind.
func (d *Backend) ImportRepository(_ context.Context, name string, user proto.User, remote string, opts proto.RepositoryOptions) (proto.Repository, error) {
	if user == nil {
		return nil, proto.ErrUnauthorized
	}

	// The name is checked as it will be stored, before anything is claimed
	// or created.
	name, err := repoName(name)
	if err != nil {
		return nil, err
	}

	if reason := d.ImportsDisabledReason(); reason != "" {
		d.logger.Warn("refusing import", "name", name, "reason", reason)
		return nil, proto.ErrImportsDisabled
	}

	remote = utils.Sanitize(remote)

	// The import runs on the backend's context rather than the caller's, so
	// a dropped session does not leave a half-cloned repository behind.
	ctx := proto.WithUserContext(d.ctx, user)
	ctx = events.WithRepositorySource(ctx, events.RepositorySource{Remote: remote, Mirror: opts.Mirror})

	// The time limit holds a remote that accepts the connection and then
	// stalls from holding the caller's SSH session, or the NATS admin
	// subscriber, which handles one request at a time. It starts before
	// anything reaches the network: the checks of the remote and the LFS
	// endpoint look hostnames up.
	limit := d.cfg.RemoteFetch.Limit()
	fetchCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	logRemote := redactRemote(remote)
	// stopped returns the error the caller gets for err once the time limit
	// has passed, and err otherwise.
	stopped := func(err error) error {
		if !errors.Is(fetchCtx.Err(), context.DeadlineExceeded) {
			return err
		}
		d.logger.Error("import stopped at the time limit", "name", name, "remote", logRemote, "limit", limit)
		return fmt.Errorf("%w after %s", proto.ErrImportTimedOut, limit)
	}

	policy := RemotePolicy(d.cfg, user)
	v, err := validateImportRemote(fetchCtx, remote, policy)
	if err != nil {
		return nil, stopped(err)
	}

	imp := importSpec{
		name:      name,
		path:      d.repoPath(name),
		remote:    remote,
		logRemote: logRemote,
		opts:      opts,
	}

	// LFS objects are fetched only when the import asks for them (--lfs or
	// --lfs-endpoint) and LFS is on, and then a failure to fetch them fails
	// the import. The endpoint is worked out before anything is created, and
	// an import that asks for LFS objects from an endpoint the server cannot
	// fetch from is refused rather than imported without them.
	imp.lfsEndpoint, imp.lfs, err = importLFSEndpoint(fetchCtx, remote, opts, policy)
	if err != nil {
		return nil, stopped(err)
	}

	// While the import runs, the name is its own: nothing else can delete,
	// replace or rename the repository it creates, so what it removes if it
	// fails is its own. A name another import holds is taken. Waiting for a
	// create, delete or rename of the name to finish counts against the
	// time limit.
	release, err := claimNames(fetchCtx, claimImport, imp.path)
	if errors.Is(err, errNameImporting) {
		return nil, proto.ErrRepoExist
	}
	if err != nil {
		return nil, stopped(proto.ErrImportFailed)
	}
	defer release()

	// The import is recorded before it makes the directory, so that a
	// server that exits before the import has finished leaves a record. The
	// next one to start drops that record, with the repository's row and
	// LFS storage if the import had recorded them, and leaves whatever is at
	// the path as it is, logged, for a server admin to delete (see
	// RecoverRepositoryChanges). A directory that is already there is
	// refused first: it was not made by this import.
	if somethingAt(imp.path) {
		return nil, proto.ErrRepoExist
	}
	imp.change, err = d.recordNewChange(ctx, models.RepositoryChange{Kind: changeImport, Name: name})
	if errors.Is(err, proto.ErrRepoChangeUnfinished) {
		return nil, err
	}
	if err != nil {
		d.logger.Error("failed to record the import", "name", name, "err", err)
		return nil, stopped(proto.ErrImportFailed)
	}

	// Claiming the directory is what stops an import from cloning over a
	// repository that is there: it fails here.
	if err := claimRepoPath(imp.path); err != nil {
		d.clearChange(ctx, imp.change)
		return nil, err
	}
	reachedStep("import:claimed")

	imp.env, err = d.checkCloneConfig(imp, v)
	if err != nil {
		if rerr := os.RemoveAll(imp.path); rerr != nil {
			d.logger.Error("failed to remove the claimed repository directory", "err", rerr, "path", imp.path)
		} else {
			d.clearChange(ctx, imp.change)
		}
		return nil, stopped(err)
	}

	d.logger.Info("importing repository", "name", name, "remote", imp.logRemote, "path", imp.path)

	r, err := d.importRepository(ctx, fetchCtx, user, imp)
	if err != nil {
		// The cause is logged where it happened. The caller gets a fixed
		// message: the git error would say whether a host and port answered
		// and what answered.
		return nil, stopped(proto.ErrImportFailed)
	}

	return r, nil
}

// claimRepoPath creates the directory for a new repository, failing with
// proto.ErrRepoExist if anything already occupies it. The file system
// decides what "already" means: on one that ignores letter case, a name
// that differs from an existing repository's only in case is taken.
func claimRepoPath(rp string) error {
	if err := os.MkdirAll(filepath.Dir(rp), os.ModePerm); err != nil {
		return err
	}
	if err := os.Mkdir(rp, os.ModePerm); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return proto.ErrRepoExist
		}
		return err
	}
	return nil
}

// renameReplacesEmptyDir says whether renameDir replaces an empty
// destination directory in one step, as the POSIX rename system call does.
// On Windows the destination must be absent: os.Rename calls MoveFileExW,
// which refuses an existing destination directory. Tests replace both.
var (
	renameReplacesEmptyDir = runtime.GOOS != "windows"
	renameDir              = platformRenameDir
)

// platformRenameDir moves the directory op to np. Outside Windows it calls
// the rename system call directly, since os.Rename refuses to replace a
// directory.
func platformRenameDir(op, np string) error {
	if !renameReplacesEmptyDir {
		return os.Rename(op, np)
	}
	if err := syscall.Rename(op, np); err != nil {
		return &os.LinkError{Op: "rename", Old: op, New: np, Err: err}
	}
	return nil
}

// moveOntoClaim moves the repository directory op onto np, the empty
// directory claimRepoPath made for it. After a failure it reports whether
// np is still the caller's claim, to give up.
//
// Where the rename replaces an empty directory, the move replaces the claim
// in one step, so the name is never free. Elsewhere the claim is given up
// and the repository moved into its place; if a create or another rename
// claims the name in between, the move fails, nothing moves, and the name
// is theirs.
func moveOntoClaim(op, np string) (claimHeld bool, err error) {
	if renameReplacesEmptyDir {
		if err := renameDir(op, np); err != nil {
			return true, err
		}
		return false, nil
	}
	if err := os.Remove(np); err != nil {
		return true, err
	}
	if err := renameDir(op, np); err != nil {
		return false, err
	}
	return false, nil
}

// errRemoteConfigured is returned when git's configuration already has
// settings for the remote an import's clone creates.
var errRemoteConfigured = errors.New("git configuration already has settings for the remote the clone creates")

// checkCloneConfig checks the git configuration the clone will use, and
// returns the environment the clone runs with (see RemoteGitEnv). Some of
// that configuration applies only inside the new repository: includes
// conditional on its path (includeIf "gitdir:...") or on its remote's URL
// (includeIf "hasconfig:remote.*.url:..."), and the config file of
// init.templateDir. So the claimed directory is first set up as git clone
// sets it up: a bare repository made from the template, and the remote's
// URL recorded under the name clone.defaultRemoteName gives it there
// ("origin" by default). git's configuration is then read in it.
//
// The clone reads the remote's URLs from every configuration scope, system
// and global first, and fetches from the first, and it applies the remote's
// other settings. So the import is refused unless the URL recorded here is
// the only setting git has for that remote. It is also refused if the
// configuration could follow HTTP redirects for the remote or replace its
// pinned address, or if a url.<base>.insteadOf or pushInsteadOf rule in it
// would rewrite the remote or the LFS endpoint: such a URL is refused rather
// than followed, so the URL that was checked is the URL used. The directory
// is then emptied for the clone.
func (d *Backend) checkCloneConfig(imp importSpec, v ssrf.ValidatedGitRemote) ([]string, error) {
	setUp := func(args ...string) error {
		cmd := exec.CommandContext(d.ctx, "git", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			d.logger.Error("failed to set up the repository to check its git configuration", "err", err, "path", imp.path,
				"output", strings.TrimSpace(string(out)))
			return proto.ErrImportFailed
		}
		return nil
	}
	if err := setUp("init", "--bare", "--quiet", "--", imp.path); err != nil {
		return nil, err
	}
	names, err := gitConfigEntries(d.ctx, imp.path, `^clone\.defaultremotename$`)
	if err != nil {
		d.logger.Error("failed to read clone.defaultRemoteName", "err", err)
		return nil, proto.ErrImportFailed
	}
	remoteName := "origin"
	if len(names) > 0 {
		if _, name, ok := strings.Cut(names[len(names)-1], "\n"); ok && name != "" {
			remoteName = name
		}
	}
	if err := setUp("-C", imp.path, "config", "--", "remote."+remoteName+".url", imp.remote); err != nil {
		return nil, err
	}

	remoteSettings, err := gitConfigEntries(d.ctx, imp.path, `^remote\.`)
	if err != nil {
		d.logger.Error("failed to read the remote's git configuration", "err", err)
		return nil, proto.ErrImportFailed
	}
	prefix := "remote." + remoteName + "."
	var urlSeen bool
	for _, entry := range remoteSettings {
		key, value, _ := strings.Cut(entry, "\n")
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		if key == prefix+"url" && value == imp.remote && !urlSeen {
			urlSeen = true
			continue
		}
		return nil, fmt.Errorf("%w: %w", proto.ErrInvalidRemote, errRemoteConfigured)
	}

	env, err := RemoteGitEnv(d.ctx, d.cfg, imp.path, v)
	if errors.Is(err, errRedirectsAllowed) || errors.Is(err, errResolveConfigured) {
		return nil, fmt.Errorf("%w: %w", proto.ErrInvalidRemote, err)
	}
	if err != nil {
		d.logger.Error("failed to prepare the git environment", "err", err)
		return nil, proto.ErrImportFailed
	}

	rules, err := urlRewriteRules(d.ctx, imp.path)
	if err != nil {
		d.logger.Error("failed to read git url rewrite rules", "err", err)
		return nil, proto.ErrImportFailed
	}
	used := []string{imp.remote}
	if imp.lfsEndpoint != "" {
		used = append(used, imp.lfsEndpoint)
	}
	if err := refuseRewrittenURLs(rules, used...); err != nil {
		return nil, fmt.Errorf("%w: %w", proto.ErrInvalidRemote, err)
	}

	entries, err := os.ReadDir(imp.path)
	if err != nil {
		d.logger.Error("failed to empty the repository directory for the clone", "err", err, "path", imp.path)
		return nil, proto.ErrImportFailed
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(imp.path, e.Name())); err != nil {
			d.logger.Error("failed to empty the repository directory for the clone", "err", err, "path", imp.path)
			return nil, proto.ErrImportFailed
		}
	}
	return env, nil
}

// importSpec is a checked import, ready to run.
type importSpec struct {
	name, path        string
	remote, logRemote string
	// env is the environment the clone runs with; see RemoteGitEnv.
	env []string
	// lfsEndpoint and lfs are set only when LFS objects are to be fetched.
	lfsEndpoint string
	lfs         lfs.Endpoint
	opts        proto.RepositoryOptions
	// change is the record of the import (see RecoverRepositoryChanges).
	change int64
}

// importRepository clones the remote into the claimed directory, records the
// repository, and fetches LFS objects if asked to. On failure it removes
// what it created. The import's record is removed once it has finished or
// removed what it created. If the server exits before then, the next one to
// start drops the record, removes the repository's row and LFS storage if
// the import had recorded them, and leaves the directory as it is, logged,
// for a server admin to delete (see RecoverRepositoryChanges).
//
// The clone and the LFS fetch, which reach the remote, run on fetchCtx and
// stop when it ends. Recording the repository runs on ctx, and removing
// what the import created runs on ctx without its cancellation, so it still
// runs once fetchCtx, or ctx itself, has ended.
func (d *Backend) importRepository(ctx, fetchCtx context.Context, user proto.User, imp importSpec) (_ proto.Repository, err error) {
	args := []string{"clone"}
	if imp.opts.Mirror {
		args = append(args, "--mirror")
	}
	args = append(args, "--bare", "--quiet", "--end-of-options", imp.remote, imp.path)
	if _, err := runRemoteGit(fetchCtx, "", imp.env, args...); err != nil {
		d.logger.Error("failed to clone repository", "err", err, "mirror", imp.opts.Mirror, "remote", imp.logRemote, "path", imp.path)
		if rerr := os.RemoveAll(imp.path); rerr != nil {
			err = errors.Join(err, rerr)
		} else {
			d.clearChange(ctx, imp.change)
		}
		return nil, err
	}

	// The import holds the directory's claim, so it records the repository
	// without claiming it again. registerRepository removes the directory
	// if it fails.
	r, err := d.registerRepository(ctx, imp.name, user, imp.opts, imp.change, changeImport)
	if err != nil {
		d.logger.Error("failed to create repository", "err", err, "name", imp.name)
		return nil, err
	}
	reachedStep("import:registered")

	defer func() {
		if err != nil {
			// The removal runs even when the backend's context has been
			// cancelled, as it is when the server shuts down during the
			// import: a stopped import leaves nothing behind.
			if rerr := d.discardRepository(context.WithoutCancel(ctx), r, imp.change); rerr != nil {
				d.logger.Error("failed to delete repository", "err", rerr, "name", imp.name)
			}
			// This import made the repository's LFS storage, so all of it
			// goes, even when deleting the repository failed.
			removeLFSStorage(d, r.ID(), imp.name)
		}
	}()

	// The import is done when its record is removed: if that fails, the
	// import fails, and this call removes what it made (see the deferred
	// removal above). If the server exits first, the next one to start
	// drops the record and the repository's row and LFS storage, and leaves
	// the directory as it is. Only a finished import is announced.
	done := func() (proto.Repository, error) {
		if err := d.store.DeleteRepositoryChange(ctx, d.db, imp.change); err != nil {
			d.logger.Error("failed to remove the record of the import", "name", imp.name, "err", err)
			return nil, db.WrapError(err)
		}
		d.publishRepositoryAdded(ctx, r, imp.opts)
		return r, nil
	}

	if imp.lfs == nil {
		return done()
	}

	rr, err := r.Open()
	if err != nil {
		d.logger.Error("failed to open repository", "err", err, "path", imp.path)
		return nil, err
	}

	rcfg, err := rr.Config()
	if err != nil {
		d.logger.Error("failed to get repository config", "err", err, "path", imp.path)
		return nil, err
	}

	rcfg.Section("lfs").SetOption("url", imp.lfsEndpoint)

	if err := rr.SetConfig(rcfg); err != nil {
		d.logger.Error("failed to set repository config", "err", err, "path", imp.path)
		return nil, err
	}

	// With LFS turned off on this server, the endpoint is recorded but no
	// objects are fetched; a mirror sync fetches them once LFS is on.
	if !d.cfg.LFS.Enabled {
		d.logger.Info("lfs is disabled; not fetching lfs objects", "name", imp.name)
		return done()
	}

	client := newLFSClient(imp.lfs)
	if client == nil {
		d.logger.Warn("failed to create lfs client: unsupported endpoint", "endpoint", imp.lfsEndpoint)
		return done()
	}

	if err := StoreRepoMissingLFSObjects(fetchCtx, r, d.db, d.store, client); err != nil {
		d.logger.Error("failed to store missing lfs objects", "err", err, "path", imp.path)
		return nil, err
	}

	return done()
}

// DeleteRepository deletes a repository.
//
// It implements backend.Backend.
func (d *Backend) DeleteRepository(ctx context.Context, name string) error {
	name, err := resolveName(name)
	if err != nil {
		return err
	}
	release, err := claimNames(ctx, claimChange, d.repoPath(name))
	if errors.Is(err, errNameImporting) {
		return proto.ErrRepoImporting
	}
	if err != nil {
		return err
	}
	defer release()
	return d.deleteRepository(ctx, name)
}

// deleteRepository deletes the repository with a name the caller has
// claimed (see claimNames).
func (d *Backend) deleteRepository(ctx context.Context, name string) error {
	rp := filepath.Join(d.repoPath(name))

	r, err := d.Repository(ctx, name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, proto.ErrRepoNotFound) {
		return err
	}

	// The delete webhook is prepared while the repository can still be
	// read, if it can be: deleting never waits on it. A repository whose
	// directory is missing has no event, but its row is still deleted.
	var wh webhook.RepositoryEvent
	var send bool
	if r != nil {
		if wh, err = webhook.NewRepositoryEvent(ctx, proto.UserFromContext(ctx), r, webhook.RepositoryEventActionDelete); err != nil {
			d.logger.Error("failed to prepare the delete webhook", "repo", name, "err", err)
		} else {
			send = true
		}
	}

	// The row goes first and the directory once that is committed, so a
	// failed or cancelled transaction leaves the repository whole. A
	// directory with no row is a leftover, and goes too, unless it is the
	// directory of another repository, as it is on a file system that
	// ignores letter case. The delete is recorded in the same transaction,
	// and the record removed once the directory is gone: a server that
	// exits in between leaves the record for the next one to finish the
	// delete (see RecoverRepositoryChanges). If removing the directory
	// fails, the name stays taken by what is left, and deleting the name
	// again removes it.
	var repoID int64
	var change int64
	var found bool
	if err := d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		record := models.RepositoryChange{Kind: changeDelete, Name: name}
		repom, dberr := d.store.GetRepoByName(ctx, tx, name)
		switch {
		case dberr == nil:
			repoID = repom.ID
			record.RepoID = sql.NullInt64{Int64: repom.ID, Valid: true}
		case !errors.Is(db.WrapError(dberr), db.ErrRecordNotFound):
			return dberr
		default:
			leftover, err := d.leftoverDir(ctx, tx, name)
			if err != nil {
				return err
			}
			if !leftover {
				return proto.ErrRepoNotFound
			}
		}
		// A directory with no row is what an earlier delete could not
		// remove, or what a create or an import that did not finish left,
		// or something else; only a server admin can ask to delete it (see
		// AccessLevelForUser). This delete removes it whatever it holds,
		// and the records of such changes to the name go in this
		// transaction, with the deleted repository's LFS storage. A rename
		// or an import that recorded its repository is not over: the
		// delete is refused (see recordChange).
		var lfsID int64
		if repoID == 0 {
			earlier, err := d.store.GetRepositoryChangesAbout(ctx, tx, 0, name)
			if err != nil {
				return err
			}
			for _, e := range earlier {
				if e.Name != name || e.Kind != changeDelete && (e.RepoID.Valid || e.Kind != changeCreate && e.Kind != changeImport) {
					continue
				}
				if err := d.store.DeleteRepositoryChange(ctx, tx, e.ID); err != nil {
					return err
				}
				if e.Kind == changeDelete && e.RepoID.Valid {
					lfsID = e.RepoID.Int64
					record.RepoID = e.RepoID
				}
			}
		}
		var err error
		if change, err = d.recordChange(ctx, tx, record, 0); err != nil {
			return err
		}
		if repoID == 0 {
			repoID = lfsID
			return nil
		}
		found = true
		return d.store.DeleteRepoByName(ctx, tx, name)
	}); err != nil {
		if errors.Is(err, db.ErrRecordNotFound) || errors.Is(err, proto.ErrRepoNotFound) {
			return proto.ErrRepoNotFound
		}
		return db.WrapError(err)
	}
	reachedStep("delete:committed")
	if err := os.RemoveAll(rp); err != nil {
		d.logger.Error("failed to remove the repository directory", "repo", name, "err", err)
		return errRepoUpdate
	}

	// The LFS storage goes whole once the records are gone: recorded
	// objects, files with no record, staging files and their directories.
	if repoID != 0 {
		removeLFSStorage(d, repoID, name)
	}
	d.clearChange(ctx, change)

	if found && send {
		if err := webhook.SendEvent(ctx, wh); err != nil {
			d.logger.Error("failed to send the delete webhook", "repo", name, "err", err)
		}
	}
	return nil
}

// RenameRepository renames a repository.
//
// It implements backend.Backend.
func (d *Backend) RenameRepository(ctx context.Context, oldName string, newName string) error {
	// The repository keeps the name it is stored under until it moves, so
	// only the new name has to be one a repository can be created under.
	oldName, err := resolveName(oldName)
	if err != nil {
		return err
	}
	if oldName == "" {
		return proto.ErrRepoNotFound
	}

	newName, err = repoName(newName)
	if err != nil {
		return err
	}

	if oldName == newName {
		return nil
	}

	op := d.repoPath(oldName)
	np := d.repoPath(newName)

	// A repository being imported keeps its name, and no repository takes
	// the name an import is creating.
	release, err := claimNames(ctx, claimChange, op, np)
	if errors.Is(err, errNameImporting) {
		return proto.ErrRepoImporting
	}
	if err != nil {
		return err
	}
	defer release()
	if _, err := os.Stat(op); err != nil {
		return proto.ErrRepoNotFound
	}

	// A rename never moves a repository onto a name that is taken: a
	// directory there, with or without a repository row, is never replaced.
	if somethingAt(np) {
		return proto.ErrRepoExist
	}

	// The row is renamed first, and the directory moved once that is
	// committed. Until then the repository's directory stays where it is,
	// and a failed or cancelled transaction leaves the repository exactly as
	// it was. The move is recorded in the same transaction, and the record
	// removed once the directory has moved: a server that exits in between
	// leaves the record for the next one to finish the move (see
	// RecoverRepositoryChanges). Both names stay held until
	// then, so nothing else writes to the repository under either name
	// while its row and its directory disagree.
	var change int64
	if err := d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		// A directory with no repository row is not a repository to move.
		m, err := d.store.GetRepoByName(ctx, tx, oldName)
		if err != nil {
			return err
		}
		change, err = d.recordChange(ctx, tx, models.RepositoryChange{
			Kind:    changeRename,
			Name:    oldName,
			NewName: sql.NullString{String: newName, Valid: true},
			RepoID:  sql.NullInt64{Int64: m.ID, Valid: true},
		}, 0)
		if err != nil {
			return err
		}
		return d.store.SetRepoNameByName(ctx, tx, oldName, newName)
	}); err != nil {
		if errors.Is(db.WrapError(err), db.ErrDuplicateKey) {
			return proto.ErrRepoExist
		}
		return wrapRepoError(err)
	}
	reachedStep("rename:committed")

	// The move no longer depends on the request. The new name's directory
	// is claimed as for a new repository, so the repository never moves
	// onto anything that has appeared there, and the repository then moves
	// onto its own claim, which is empty (see moveOntoClaim). If either
	// fails, nothing has moved, and the row gets its old name back. If that
	// fails too, the record stays, and the next server to start moves the
	// directory. The filesystem errors name the server's data path, so they
	// are logged and the caller gets a generic one.
	held := false
	err = claimRepoPath(np)
	if err == nil {
		reachedStep("rename:claimed")
		held, err = moveOntoClaim(op, np)
	}
	if err != nil {
		d.logger.Error("failed to move repository", "repo", oldName, "new", newName, "err", err)
		if held {
			if rerr := os.Remove(np); rerr != nil {
				d.logger.Error("failed to remove the claimed repository directory", "err", rerr, "path", np)
			}
		}
		restore := context.WithoutCancel(ctx)
		if rerr := d.db.TransactionContext(restore, func(tx *db.Tx) error {
			if err := d.store.SetRepoNameByName(restore, tx, newName, oldName); err != nil {
				return err
			}
			return d.store.DeleteRepositoryChange(restore, tx, change)
		}); rerr != nil {
			d.logger.Error("failed to give the repository its old name back after a failed move", "repo", oldName, "err", rerr)
		}
		if errors.Is(err, proto.ErrRepoExist) {
			return err
		}
		return errRepoUpdate
	}
	d.clearChange(ctx, change)

	// The rename is done. Its webhook and event are sent if they can be;
	// a failure to send them is logged, not returned.
	user := proto.UserFromContext(ctx)
	if repo, err := d.Repository(ctx, newName); err != nil {
		d.logger.Error("failed to read the renamed repository for its webhook", "repo", newName, "err", err)
	} else if wh, err := webhook.NewRepositoryEvent(ctx, user, repo, webhook.RepositoryEventActionRename); err != nil {
		d.logger.Error("failed to prepare the rename webhook", "repo", newName, "err", err)
	} else if err := webhook.SendEvent(ctx, wh); err != nil {
		d.logger.Error("failed to send the rename webhook", "repo", newName, "err", err)
	}

	d.publishRepositoryEvent(ctx, messages.RepositoryEvent{
		Type:       messages.EventRepositoryRenamed,
		Repository: newName,
		OldName:    oldName,
		NewName:    newName,
	})

	return nil
}

// Repositories returns a list of repositories per page.
//
// It implements backend.Backend.
func (d *Backend) Repositories(ctx context.Context) ([]proto.Repository, error) {
	repos := make([]proto.Repository, 0)

	if err := d.db.ReadTransactionContext(ctx, func(tx *db.Tx) error {
		ms, err := d.store.GetAllRepos(ctx, tx)
		if err != nil {
			return err
		}

		for _, m := range ms {
			// Every name leads to the repository stored under its stable
			// form, so one stored under another form cannot be reached by
			// its name, and its directory cannot be told from the
			// repository's with the stable form. It is left out.
			if utils.SanitizeRepo(m.Name) != m.Name {
				d.logger.Warn("leaving out a repository stored under a name that is not in its stable form; rename or remove its database row",
					"repo", m.Name, "id", m.ID)
				continue
			}

			r := &repo{
				path: d.repoPath(m.Name),
				repo: m,
			}

			repos = append(repos, r)
		}

		return nil
	}); err != nil {
		return nil, db.WrapError(err)
	}

	return repos, nil
}

// Repository returns a repository by name.
//
// It implements backend.Backend.
func (d *Backend) Repository(ctx context.Context, name string) (proto.Repository, error) {
	var m models.Repo
	name, err := resolveName(name)
	if err != nil {
		return nil, err
	}

	// No repository can have a name the database or the filesystem cannot
	// hold.
	if !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
		return nil, proto.ErrRepoNotFound
	}

	// The database entry decides whether the repository exists. When it
	// does, its directory must be there too: a failure to examine it is an
	// error, not a missing repository.
	if err := d.db.ReadTransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		m, err = d.store.GetRepoByName(ctx, tx, name)
		return db.WrapError(err)
	}); err != nil {
		if errors.Is(err, db.ErrRecordNotFound) {
			return nil, proto.ErrRepoNotFound
		}
		return nil, db.WrapError(err)
	}

	rp := filepath.Join(d.repoPath(name))
	if _, err := os.Stat(rp); err != nil {
		d.logger.Errorf("failed to stat repository path: %v", err)
		return nil, fmt.Errorf("repository %q: %w", name, err)
	}

	r := &repo{
		path: rp,
		repo: m,
	}

	return r, nil
}

// errRepoUpdate replaces a filesystem error, which names the server's data
// path, when a repository change cannot be written.
var errRepoUpdate = errors.New("failed to update repository")

// wrapRepoError reports a missing database row as proto.ErrRepoNotFound, so a
// caller never sees the database's own error for a repository that does not
// exist.
func wrapRepoError(err error) error {
	err = db.WrapError(err)
	if errors.Is(err, db.ErrRecordNotFound) {
		return proto.ErrRepoNotFound
	}
	return err
}

// resolveName resolves the repository name a caller gives (see
// utils.ResolveRepo), failing with proto.ErrRepoNotFound for a name that
// names no repository. The result is looked up exactly.
func resolveName(name string) (string, error) {
	name, ok := utils.ResolveRepo(name)
	if !ok {
		return "", proto.ErrRepoNotFound
	}
	return name, nil
}

// Description returns the description of a repository.
//
// It implements backend.Backend.
func (d *Backend) Description(ctx context.Context, name string) (string, error) {
	name, err := resolveName(name)
	if err != nil {
		return "", err
	}
	var desc string
	if err := d.db.ReadTransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		desc, err = d.store.GetRepoDescriptionByName(ctx, tx, name)
		return err
	}); err != nil {
		return "", wrapRepoError(err)
	}

	return desc, nil
}

// IsMirror returns true if the repository is a mirror.
//
// It implements backend.Backend.
func (d *Backend) IsMirror(ctx context.Context, name string) (bool, error) {
	name, err := resolveName(name)
	if err != nil {
		return false, err
	}
	var mirror bool
	if err := d.db.ReadTransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		mirror, err = d.store.GetRepoIsMirrorByName(ctx, tx, name)
		return err
	}); err != nil {
		return false, wrapRepoError(err)
	}
	return mirror, nil
}

// IsPrivate returns true if the repository is private.
//
// It implements backend.Backend.
func (d *Backend) IsPrivate(ctx context.Context, name string) (bool, error) {
	name, err := resolveName(name)
	if err != nil {
		return false, err
	}
	var private bool
	if err := d.db.ReadTransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		private, err = d.store.GetRepoIsPrivateByName(ctx, tx, name)
		return err
	}); err != nil {
		return false, wrapRepoError(err)
	}

	return private, nil
}

// IsHidden returns true if the repository is hidden.
//
// It implements backend.Backend.
func (d *Backend) IsHidden(ctx context.Context, name string) (bool, error) {
	name, err := resolveName(name)
	if err != nil {
		return false, err
	}
	var hidden bool
	if err := d.db.ReadTransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		hidden, err = d.store.GetRepoIsHiddenByName(ctx, tx, name)
		return err
	}); err != nil {
		return false, wrapRepoError(err)
	}

	return hidden, nil
}

// ProjectName returns the project name of a repository.
//
// It implements backend.Backend.
func (d *Backend) ProjectName(ctx context.Context, name string) (string, error) {
	name, err := resolveName(name)
	if err != nil {
		return "", err
	}
	var pname string
	if err := d.db.ReadTransactionContext(ctx, func(tx *db.Tx) error {
		var err error
		pname, err = d.store.GetRepoProjectNameByName(ctx, tx, name)
		return err
	}); err != nil {
		return "", wrapRepoError(err)
	}

	return pname, nil
}

// SetHidden sets the hidden flag of a repository.
//
// It implements backend.Backend.
func (d *Backend) SetHidden(ctx context.Context, name string, hidden bool) error {
	name, err := resolveName(name)
	if err != nil {
		return err
	}
	release, err := d.useName(ctx, name)
	if err != nil {
		return err
	}
	defer release()

	// An update that matches no row succeeds, so look the repository up
	// first.
	return wrapRepoError(d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		if _, err := d.store.GetRepoByName(ctx, tx, name); err != nil {
			return err
		}
		return d.store.SetRepoIsHiddenByName(ctx, tx, name, hidden)
	}))
}

// SetMirror sets the mirror flag of a repository.
// Note: enabling mirror mode requires the repository to have been imported
// with a remote URL. Use ImportRepository to create a new mirror.
func (d *Backend) SetMirror(ctx context.Context, name string, mirror bool) error {
	name, err := resolveName(name)
	if err != nil {
		return err
	}
	release, err := d.useName(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	rp := filepath.Join(d.repoPath(name))

	return wrapRepoError(d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		if _, err := d.store.GetRepoByName(ctx, tx, name); err != nil {
			return err
		}

		// Update git config
		r, err := git.Open(rp)
		if err != nil {
			d.logger.Error("failed to open repository", "repo", name, "err", err)
			return errRepoUpdate
		}

		rcfg, err := r.Config()
		if err != nil {
			d.logger.Error("failed to read repository config", "repo", name, "err", err)
			return errRepoUpdate
		}

		// Update mirror option for all remotes
		remoteSection := rcfg.Section("remote")
		hasRemote := false
		for _, sub := range remoteSection.Subsections {
			// Check if this remote has a URL
			for _, opt := range sub.Options {
				if opt.Key == "url" && opt.Value != "" {
					hasRemote = true
					found := false
					for i, opt := range sub.Options {
						if opt.Key == "mirror" {
							found = true
							if mirror {
								sub.Options[i].Value = "true"
							} else {
								sub.Options = append(sub.Options[:i], sub.Options[i+1:]...)
							}
							break
						}
					}
					if !found && mirror {
						sub.SetOption("mirror", "true")
					}
					break
				}
			}
		}

		if mirror && !hasRemote {
			return errors.New("cannot enable mirror mode: repository has no remote URL configured")
		}

		if err := r.SetConfig(rcfg); err != nil {
			d.logger.Error("failed to set repository config", "err", err, "path", rp)
			return errRepoUpdate
		}

		return d.store.SetRepoIsMirrorByName(ctx, tx, name, mirror)
	}))
}

// SetDescription sets the description of a repository.
//
// It implements backend.Backend.
func (d *Backend) SetDescription(ctx context.Context, name string, desc string) error {
	name, err := resolveName(name)
	if err != nil {
		return err
	}
	release, err := d.useName(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	desc = utils.Sanitize(desc)
	rp := filepath.Join(d.repoPath(name))

	return wrapRepoError(d.db.TransactionContext(ctx, func(tx *db.Tx) error {
		if _, err := d.store.GetRepoByName(ctx, tx, name); err != nil {
			return err
		}

		if err := os.WriteFile(filepath.Join(rp, "description"), []byte(desc), fs.ModePerm); err != nil {
			d.logger.Error("failed to write description", "repo", name, "err", err)
			return errRepoUpdate
		}

		return d.store.SetRepoDescriptionByName(ctx, tx, name, desc)
	}))
}

// SetPrivate sets the private flag of a repository.
//
// It implements backend.Backend.
func (d *Backend) SetPrivate(ctx context.Context, name string, private bool) error {
	name, err := resolveName(name)
	if err != nil {
		return err
	}
	release, err := d.useName(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	rp := filepath.Join(d.repoPath(name))

	var changed bool
	var m models.Repo
	if err := db.WrapError(
		d.db.TransactionContext(ctx, func(tx *db.Tx) error {
			// Save first: the update reports whether this request changed
			// the visibility, also when others set it at the same time.
			var err error
			changed, err = d.store.SetRepoIsPrivateByName(ctx, tx, name, private)
			if err != nil {
				return err
			}
			// Read the repository as this change left it; this also tells
			// an unchanged repository from a missing one.
			m, err = d.store.GetRepoByName(ctx, tx, name)
			if err != nil {
				return err
			}

			fp := filepath.Join(rp, "git-daemon-export-ok")
			if !private {
				if err := os.WriteFile(fp, []byte{}, fs.ModePerm); err != nil {
					d.logger.Error("failed to write git-daemon-export-ok", "repo", name, "err", err)
					return errRepoUpdate
				}
			} else if err := os.Remove(fp); err != nil && !errors.Is(err, fs.ErrNotExist) {
				d.logger.Error("failed to remove git-daemon-export-ok", "repo", name, "err", err)
				return errRepoUpdate
			}

			return nil
		}),
	); err != nil {
		if errors.Is(err, db.ErrRecordNotFound) {
			return proto.ErrRepoNotFound
		}
		return err
	}

	// Tell subscribers only when the visibility changed, with the values
	// this change saved.
	if !changed {
		return nil
	}

	saved := &repo{path: rp, repo: m}
	wh, err := webhook.NewRepositoryEvent(ctx, proto.UserFromContext(ctx), saved, webhook.RepositoryEventActionVisibilityChange)
	if err != nil {
		return err
	}

	return webhook.SendEvent(ctx, wh)
}

// SetProjectName sets the project name of a repository.
//
// It implements backend.Backend.
func (d *Backend) SetProjectName(ctx context.Context, repo string, name string) error {
	repo, err := resolveName(repo)
	if err != nil {
		return err
	}
	release, err := d.useName(ctx, repo)
	if err != nil {
		return err
	}
	defer release()
	name = utils.Sanitize(name)

	return wrapRepoError(
		d.db.TransactionContext(ctx, func(tx *db.Tx) error {
			if _, err := d.store.GetRepoByName(ctx, tx, repo); err != nil {
				return err
			}
			return d.store.SetRepoProjectNameByName(ctx, tx, repo, name)
		}),
	)
}

// repoPath returns the path to a repository.
func (d *Backend) repoPath(name string) string {
	name = utils.SanitizeRepo(name)
	rn := strings.ReplaceAll(name, "/", string(os.PathSeparator))
	return filepath.Join(filepath.Join(d.cfg.DataPath, "repos"), rn+".git")
}

// RepositoryPath returns the directory of a repository the backend looked up
// or created. A Git service serves this directory: it is the one that
// belongs to the repository access was decided for.
func (d *Backend) RepositoryPath(r proto.Repository) string {
	if rr, ok := r.(*repo); ok {
		return rr.path
	}
	return d.repoPath(r.Name())
}

// repoPathExists reports whether anything occupies a repository's directory,
// whether or not a repository row points at it. A path that cannot be
// examined counts as occupied.
func (d *Backend) repoPathExists(name string) bool {
	_, err := os.Lstat(d.repoPath(name))
	return !errors.Is(err, fs.ErrNotExist)
}

var _ proto.Repository = (*repo)(nil)

// repo is a Git repository with metadata stored in a SQLite database.
type repo struct {
	path string
	repo models.Repo
}

// ID returns the repository's ID.
//
// It implements proto.Repository.
func (r *repo) ID() int64 {
	return r.repo.ID
}

// UserID returns the repository's owner's user ID.
// If the repository is not owned by anyone, it returns 0.
//
// It implements proto.Repository.
func (r *repo) UserID() int64 {
	if r.repo.UserID.Valid {
		return r.repo.UserID.Int64
	}
	return 0
}

// Description returns the repository's description.
//
// It implements backend.Repository.
func (r *repo) Description() string {
	return r.repo.Description
}

// IsMirror returns whether the repository is a mirror.
//
// It implements backend.Repository.
func (r *repo) IsMirror() bool {
	return r.repo.Mirror
}

// IsPrivate returns whether the repository is private.
//
// It implements backend.Repository.
func (r *repo) IsPrivate() bool {
	return r.repo.Private
}

// Name returns the repository's name.
//
// It implements backend.Repository.
func (r *repo) Name() string {
	return r.repo.Name
}

// Open opens the repository.
//
// It implements backend.Repository.
func (r *repo) Open() (*git.Repository, error) {
	return git.Open(r.path)
}

// ProjectName returns the repository's project name.
//
// It implements backend.Repository.
func (r *repo) ProjectName() string {
	return r.repo.ProjectName
}

// IsHidden returns whether the repository is hidden.
//
// It implements backend.Repository.
func (r *repo) IsHidden() bool {
	return r.repo.Hidden
}

// CreatedAt returns the repository's creation time.
func (r *repo) CreatedAt() time.Time {
	return r.repo.CreatedAt
}

// UpdatedAt returns the repository's last update time.
func (r *repo) UpdatedAt() time.Time {
	// Try to read the last modified time from the info directory.
	if t, err := readOneline(filepath.Join(r.path, "info", "last-modified")); err == nil {
		if t, err := time.Parse(time.RFC3339, t); err == nil {
			return t
		}
	}

	rr, err := git.Open(r.path)
	if err == nil {
		t, err := rr.LatestCommitTime()
		if err == nil {
			return t
		}
	}

	return r.repo.UpdatedAt
}

func (r *repo) writeLastModified(t time.Time) error {
	fp := filepath.Join(r.path, "info", "last-modified")
	if err := os.MkdirAll(filepath.Dir(fp), os.ModePerm); err != nil {
		return err
	}

	return os.WriteFile(fp, []byte(t.Format(time.RFC3339)), os.ModePerm) //nolint:gosec
}

func readOneline(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}

	defer f.Close() //nolint: errcheck
	s := bufio.NewScanner(f)
	s.Scan()
	return s.Text(), s.Err()
}

// importLFSEndpoint returns the LFS endpoint an import asks for, as recorded
// in the repository's configuration and as parsed, or none when it asks for
// no LFS objects. An endpoint given with --lfs-endpoint is checked like a
// remote and must be http or https itself. Only http and https endpoints
// can be fetched from: with --lfs, an http or https remote gives one under
// the remote's URL and a git:// remote gives the https one; an ssh remote
// gives none.
func importLFSEndpoint(ctx context.Context, remote string, opts proto.RepositoryOptions, policy ssrf.GitRemotePolicy) (string, lfs.Endpoint, error) {
	var raw string
	switch {
	case opts.LFSEndpoint != "":
		// An endpoint given explicitly must itself be http or https; only
		// --lfs derives one, and only there does git:// give https.
		if u, err := url.Parse(opts.LFSEndpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return "", nil, proto.ErrUnsupportedLFSEndpoint
		}
		if _, err := validateImportRemote(ctx, opts.LFSEndpoint, policy); err != nil {
			return "", nil, err
		}
		raw = opts.LFSEndpoint
	case opts.LFS:
		raw = remote
	default:
		return "", nil, nil
	}

	ep, err := lfs.NewEndpoint(raw)
	if err != nil || (ep.Scheme != "http" && ep.Scheme != "https") {
		return "", nil, proto.ErrUnsupportedLFSEndpoint
	}
	return raw, ep, nil
}
