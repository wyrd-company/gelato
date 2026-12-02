package cmd

import (
	"errors"
	"path/filepath"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/git"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/sshutils"
	"github.com/wyrd-company/gelato/pkg/utils"
)

var (
	uploadPackCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "upload_pack_total",
		Help:      "The total number of git-upload-pack requests",
	}, []string{"repo"})

	receivePackCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "receive_pack_total",
		Help:      "The total number of git-receive-pack requests",
	}, []string{"repo"})

	uploadArchiveCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "upload_archive_total",
		Help:      "The total number of git-upload-archive requests",
	}, []string{"repo"})

	lfsAuthenticateCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "lfs_authenticate_total",
		Help:      "The total number of git-lfs-authenticate requests",
	}, []string{"repo", "operation"})

	lfsTransferCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "lfs_transfer_total",
		Help:      "The total number of git-lfs-transfer requests",
	}, []string{"repo", "operation"})

	uploadPackSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "upload_pack_seconds_total",
		Help:      "The total time spent on git-upload-pack requests",
	}, []string{"repo"})

	receivePackSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "receive_pack_seconds_total",
		Help:      "The total time spent on git-receive-pack requests",
	}, []string{"repo"})

	uploadArchiveSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "upload_archive_seconds_total",
		Help:      "The total time spent on git-upload-archive requests",
	}, []string{"repo"})

	lfsAuthenticateSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "lfs_authenticate_seconds_total",
		Help:      "The total time spent on git-lfs-authenticate requests",
	}, []string{"repo", "operation"})

	lfsTransferSeconds = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "git",
		Name:      "lfs_transfer_seconds_total",
		Help:      "The total time spent on git-lfs-transfer requests",
	}, []string{"repo", "operation"})

	createRepoCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "soft_serve",
		Subsystem: "ssh",
		Name:      "create_repo_total",
		Help:      "The total number of create repo requests",
	}, []string{"repo"})
)

// GitUploadPackCommand returns a cobra command for git-upload-pack.
func GitUploadPackCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-upload-pack REPO",
		Short:  "Git upload pack",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE:   gitRunE,
	}

	return cmd
}

// GitUploadArchiveCommand returns a cobra command for git-upload-archive.
func GitUploadArchiveCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-upload-archive REPO",
		Short:  "Git upload archive",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE:   gitRunE,
	}

	return cmd
}

// GitReceivePackCommand returns a cobra command for git-receive-pack.
func GitReceivePackCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-receive-pack REPO",
		Short:  "Git receive pack",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE:   gitRunE,
	}

	return cmd
}

// GitLFSAuthenticateCommand returns a cobra command for git-lfs-authenticate.
func GitLFSAuthenticateCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-lfs-authenticate REPO OPERATION",
		Short:  "Git LFS authenticate",
		Args:   cobra.ExactArgs(2),
		Hidden: true,
		RunE:   gitRunE,
	}

	return cmd
}

// GitLFSTransfer returns a cobra command for git-lfs-transfer.
func GitLFSTransfer() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "git-lfs-transfer REPO OPERATION",
		Short:  "Git LFS transfer",
		Args:   cobra.ExactArgs(2),
		Hidden: true,
		RunE:   gitRunE,
	}

	return cmd
}

// gitDenyRead is the answer for a caller who may not read the repository,
// whether it is private, missing or cannot be read: "not authorized" for an
// anonymous caller and "invalid repo" for a signed-in one.
func gitDenyRead(user proto.User) error {
	if user == nil {
		return git.ErrNotAuthed
	}
	return git.ErrInvalidRepo
}

// gitAccess checks that the caller may use a Git service that needs level
// need on repo, which is nil when the caller may not read it (see
// backend.Readable). A caller who may read but lacks need is not authorized.
func gitAccess(user proto.User, repo proto.Repository, have, need access.AccessLevel) error {
	if repo == nil {
		return gitDenyRead(user)
	}
	if have < need {
		return git.ErrNotAuthed
	}
	return nil
}

func gitRunE(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	cfg := config.FromContext(ctx)
	be := backend.FromContext(ctx)
	logger := log.FromContext(ctx)
	start := time.Now()

	// repo should be in the form of "repo.git"
	name := utils.SanitizeRepo(args[0])
	pk := sshutils.PublicKeyFromContext(ctx)
	ak := sshutils.MarshalAuthorizedKey(pk)
	user := proto.UserFromContext(ctx)
	// git bare repositories should end in ".git"
	// https://git-scm.com/docs/gitrepository-layout
	reposDir := filepath.Join(cfg.DataPath, "repos")
	if err := git.EnsureWithin(reposDir, name+".git"); err != nil {
		return gitDenyRead(user)
	}

	// Set repo in context. It is nil unless the caller may read it; a push
	// may create a missing one.
	repo, accessLevel := be.Readable(ctx, name, user)
	ctx = proto.WithRepositoryContext(ctx, repo)

	// serviceCommand runs the service in the directory of r, the repository
	// the access check matched or the push created, never in one built from
	// the request.
	serviceCommand := func(r proto.Repository) git.ServiceCommand {
		repoPath := be.RepositoryPath(r)

		// Environment variables to pass down to git hooks.
		envs := []string{
			"SOFT_SERVE_REPO_NAME=" + r.Name(),
			"SOFT_SERVE_REPO_PATH=" + repoPath,
			"SOFT_SERVE_PUBLIC_KEY=" + ak,
			"SOFT_SERVE_LOG_PATH=" + filepath.Join(cfg.DataPath, "log", "hooks.log"),
		}

		if user != nil {
			envs = append(envs,
				"SOFT_SERVE_USERNAME="+user.Username(),
			)
		}

		envs = append(envs, cfg.Environ()...)

		// Add GIT_PROTOCOL from session.
		if sess := sshutils.SessionFromContext(ctx); sess != nil {
			for _, env := range sess.Environ() {
				if strings.HasPrefix(env, "GIT_PROTOCOL=") {
					envs = append(envs, env)
					break
				}
			}
		}

		return git.ServiceCommand{
			Stdin:  cmd.InOrStdin(),
			Stdout: cmd.OutOrStdout(),
			Stderr: cmd.ErrOrStderr(),
			Env:    envs,
			Dir:    repoPath,
		}
	}

	service := git.Service(cmd.Name())
	switch service {
	case git.ReceivePackService:
		receivePackCounter.WithLabelValues(name).Inc()
		defer func() {
			receivePackSeconds.WithLabelValues(name).Add(time.Since(start).Seconds())
		}()
		// A missing name is created for a caller who may write to it.
		// Anything else goes through the same check as the other services.
		// Either way the repository's name is held until the push is done,
		// so it is not renamed, deleted or replaced while the push writes
		// to it. A repository the push created is removed if the push
		// fails, also when the session has ended.
		pushed := false
		if repo == nil && accessLevel >= access.ReadWriteAccess {
			r, finish, err := be.CreateRepositoryForPush(ctx, name, user, proto.RepositoryOptions{Private: false})
			if err != nil {
				log.Errorf("failed to create repo: %s", err)
				if errors.Is(err, proto.ErrUnauthorized) {
					return gitDenyRead(user)
				}
				return err
			}
			defer func() { finish(pushed) }()
			createRepoCounter.WithLabelValues(name).Inc()
			repo = r
			ctx = proto.WithRepositoryContext(ctx, repo)
		} else {
			if err := gitAccess(user, repo, accessLevel, access.ReadWriteAccess); err != nil {
				return err
			}
			release, err := be.HoldRepository(ctx, repo)
			if errors.Is(err, proto.ErrRepoNotFound) {
				return gitDenyRead(user)
			}
			if err != nil {
				logger.Error("failed to hold the repository for the push", "err", err, "repo", name)
				return err
			}
			defer release()
		}
		scmd := serviceCommand(repo)

		if err := service.Handler(ctx, scmd); err != nil {
			logger.Error("failed to handle git service", "service", service, "err", err, "repo", name)
			return git.ErrSystemMalfunction
		}
		pushed = true

		if err := git.EnsureDefaultBranch(ctx, scmd.Dir); err != nil {
			logger.Error("failed to ensure default branch", "err", err, "repo", name)
			return git.ErrSystemMalfunction
		}

		receivePackCounter.WithLabelValues(name).Inc()

		return nil
	case git.UploadPackService, git.UploadArchiveService:
		if err := gitAccess(user, repo, accessLevel, access.ReadOnlyAccess); err != nil {
			return err
		}
		scmd := serviceCommand(repo)

		switch service {
		case git.UploadArchiveService:
			uploadArchiveCounter.WithLabelValues(name).Inc()
			defer func() {
				uploadArchiveSeconds.WithLabelValues(name).Add(time.Since(start).Seconds())
			}()
		default:
			uploadPackCounter.WithLabelValues(name).Inc()
			defer func() {
				uploadPackSeconds.WithLabelValues(name).Add(time.Since(start).Seconds())
			}()
		}

		err := service.Handler(ctx, scmd)
		if errors.Is(err, git.ErrInvalidRepo) {
			return git.ErrInvalidRepo
		} else if err != nil {
			logger.Error("failed to handle git service", "service", service, "err", err, "repo", name)
			return git.ErrSystemMalfunction
		}

		return nil
	case git.LFSTransferService, git.LFSAuthenticateService:
		operation := args[1]
		var need access.AccessLevel
		switch operation {
		case lfs.OperationDownload:
			need = access.ReadOnlyAccess
		case lfs.OperationUpload:
			need = access.ReadWriteAccess
		default:
			return git.ErrInvalidRequest
		}

		if err := gitAccess(user, repo, accessLevel, need); err != nil {
			return err
		}

		// An upload holds the repository's name while it writes, as a
		// push does.
		if service == git.LFSTransferService && operation == lfs.OperationUpload {
			release, err := be.HoldRepository(ctx, repo)
			if errors.Is(err, proto.ErrRepoNotFound) {
				return gitDenyRead(user)
			}
			if err != nil {
				logger.Error("failed to hold the repository for an LFS upload", "err", err, "repo", name)
				return err
			}
			defer release()
		}

		scmd := serviceCommand(repo)
		scmd.Args = []string{
			repo.Name(),
			args[1],
		}

		// A transfer session runs whatever commands the client sends, not
		// only those of the operation it was opened for, so the transfer
		// checks the caller's access for each command.
		ctx = access.WithContext(ctx, accessLevel)

		switch service {
		case git.LFSTransferService:
			lfsTransferCounter.WithLabelValues(name, operation).Inc()
			defer func() {
				lfsTransferSeconds.WithLabelValues(name, operation).Add(time.Since(start).Seconds())
			}()
		default:
			lfsAuthenticateCounter.WithLabelValues(name, operation).Inc()
			defer func() {
				lfsAuthenticateSeconds.WithLabelValues(name, operation).Add(time.Since(start).Seconds())
			}()
		}

		if err := service.Handler(ctx, scmd); err != nil {
			logger.Error("failed to handle lfs service", "service", service, "err", err, "repo", name)
			return git.ErrSystemMalfunction
		}

		return nil
	}

	return errors.New("unsupported git service")
}
