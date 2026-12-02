package jobs

import (
	"context"
	"errors"
	"runtime"
	"strings"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/sync"
)

func init() {
	Register("mirror-pull", mirrorPull{})
}

type mirrorPull struct{}

// Spec derives the spec used for pull mirrors and implements Runner.
func (m mirrorPull) Spec(ctx context.Context) string {
	cfg := config.FromContext(ctx)
	if cfg.Jobs.MirrorPull != "" {
		return cfg.Jobs.MirrorPull
	}
	return "@every 10m"
}

// Func runs the (pull) mirror job task and implements Runner.
func (m mirrorPull) Func(ctx context.Context) func() {
	cfg := config.FromContext(ctx)
	logger := log.FromContext(ctx).WithPrefix("jobs.mirror")
	b := backend.FromContext(ctx)
	return func() {
		// Mirror syncs depend on the same git settings as imports.
		if reason := b.ImportsDisabledReason(); reason != "" {
			logger.Warn("skipping mirror sync", "reason", reason)
			return
		}

		repos, err := b.Repositories(ctx)
		if err != nil {
			logger.Error("error getting repositories", "err", err)
			return
		}

		// Divide the work up among the number of CPUs.
		wq := sync.NewWorkPool(ctx, runtime.GOMAXPROCS(0),
			sync.WithWorkPoolLogger(logger.Errorf),
		)

		logger.Debug("updating mirror repos")
		for _, repo := range repos {
			if repo.IsMirror() {
				r, err := repo.Open()
				if err != nil {
					logger.Error("error opening repository", "repo", repo.Name(), "err", err)
					continue
				}

				name := repo.Name()
				wq.Add(name, func() {
					repo := repo

					// The sync stops at the time limit, so a remote that
					// accepts the connection and then stalls does not hold
					// a worker. The limit covers everything that reaches
					// the network: the checks of the remotes and the LFS
					// endpoint, which look hostnames up, the fetches and
					// the LFS objects.
					limit := cfg.RemoteFetch.Limit()
					syncCtx, cancel := context.WithTimeout(ctx, limit)
					defer cancel()

					// The repository's name is held while the sync writes
					// to it, so it is not renamed or deleted in between.
					// One renamed or deleted since the list was read is
					// skipped.
					release, err := b.HoldRepository(syncCtx, repo)
					if err != nil {
						logger.Warn("skipping mirror sync: the repository changed", "repo", name, "err", err)
						return
					}
					defer release()

					// Check every remote before syncing, since a stored
					// remote may predate the check at import, and fetch
					// from those remotes by name only. A remote that
					// cannot be checked is not fetched from.
					policy := b.RepositoryRemotePolicy(ctx, repo)
					mirrorSync, err := backend.PrepareMirrorSync(syncCtx, r.Path, policy)
					if err != nil {
						if errors.Is(syncCtx.Err(), context.DeadlineExceeded) {
							logger.Error("mirror sync stopped at the time limit while checking its remotes", "repo", name, "limit", limit, "err", err)
							return
						}
						logger.Warn("skipping mirror sync: remote not allowed", "repo", name, "err", err)
						return
					}

					syncEnv, err := backend.RemoteGitEnv(syncCtx, cfg, r.Path, mirrorSync.Remotes...)
					if err != nil {
						logger.Warn("skipping mirror sync: cannot prepare the git environment", "repo", name, "err", err)
						return
					}
					updateErr := mirrorSync.Run(syncCtx, syncEnv)
					if errors.Is(updateErr, backend.ErrMirrorSyncRunning) {
						logger.Warn("skipping mirror sync: another sync of the repository is running", "repo", name)
						return
					}
					if errors.Is(updateErr, context.DeadlineExceeded) {
						logger.Error("mirror sync stopped at the time limit", "repo", name, "limit", limit, "err", updateErr)
						return
					}
					if updateErr != nil {
						logger.Error("error syncing mirror", "repo", name, "err", updateErr)
					}
					if updateErr == nil {
						remote := "origin"
						if out, err := git.NewCommand("remote").WithContext(ctx).RunInDir(r.Path); err == nil {
							if remotes := strings.Fields(string(out)); len(remotes) > 0 {
								remote = remotes[0]
							}
						}
						if err := events.PublishRepositoryEvent(ctx, messages.RepositoryEvent{
							Type:       messages.EventRepositoryRemotePulled,
							Repository: repo.Name(),
							Remote:     remote,
							Mirror:     repo.IsMirror(),
						}); err != nil {
							logger.Error("failed to publish mirror pull event", "repo", name, "err", err)
						}
					}

					if err := b.FetchMirrorLFSObjects(syncCtx, repo, policy); err != nil {
						if errors.Is(syncCtx.Err(), context.DeadlineExceeded) {
							logger.Error("mirror sync stopped at the time limit while fetching lfs objects", "repo", name, "limit", limit, "err", err)
							return
						}
						logger.Error("error fetching lfs objects", "repo", name, "err", err)
					}
				})
			}
		}

		wq.Run()
	}
}
