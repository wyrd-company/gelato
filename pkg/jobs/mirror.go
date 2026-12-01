package jobs

import (
	"context"
	"runtime"
	"strings"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/store"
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
	dbx := db.FromContext(ctx)
	datastore := store.FromContext(ctx)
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

					cmds := []string{
						"fetch --prune",         // fetch prune before updating remote
						"remote update --prune", // update remote and prune remote refs
					}

					// Check every remote before syncing: `remote update`
					// fetches from all of them, and a stored remote may
					// predate the check at import. A remote that cannot
					// be checked is not fetched from.
					policy := b.RepositoryRemotePolicy(ctx, repo)
					remotes, err := backend.ValidateRepositoryRemotes(ctx, r.Path, policy, false)
					if err != nil {
						logger.Warn("skipping mirror sync: remote not allowed", "repo", name, "err", err)
						return
					}

					var updateErr error
					syncEnv, err := backend.RemoteGitEnv(cfg, remotes...)
					if err != nil {
						logger.Error("error preparing the ssh client", "repo", name, "err", err)
						return
					}
					for _, c := range cmds {
						args := strings.Split(c, " ")
						cmd := git.NewCommand(args...).WithContext(ctx)
						cmd.AddEnvs(syncEnv...)

						if _, err := cmd.RunInDir(r.Path); err != nil {
							logger.Error("error running git remote update", "repo", name, "err", err)
							updateErr = err
						}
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

					if cfg.LFS.Enabled {
						rcfg, err := r.Config()
						if err != nil {
							logger.Error("error getting git config", "repo", name, "err", err)
							return
						}

						lfsEndpoint := rcfg.Section("lfs").Option("url")
						if lfsEndpoint == "" {
							// If there is no LFS url defined, means the repo
							// doesn't use LFS and we can skip it.
							return
						}

						// The endpoint is stored in the repository's
						// configuration and may predate the check at
						// import, so check it before fetching.
						if _, err := ssrf.ValidateGitRemote(lfsEndpoint, policy); err != nil {
							logger.Warn("skipping lfs sync: endpoint not allowed", "repo", name, "err", err)
							return
						}

						ep, err := lfs.NewEndpoint(lfsEndpoint)
						if err != nil {
							logger.Error("error creating LFS endpoint", "repo", name, "err", err)
							return
						}

						client := lfs.NewClient(ep)
						if client == nil {
							logger.Errorf("failed to create lfs client: unsupported endpoint %s", lfsEndpoint)
							return
						}

						if err := backend.StoreRepoMissingLFSObjects(ctx, repo, dbx, datastore, client); err != nil {
							logger.Error("failed to store missing lfs objects", "err", err, "path", r.Path)
							return
						}
					}
				})
			}
		}

		wq.Run()
	}
}
