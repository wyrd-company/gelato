package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/wyrd-company/gelato/git"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/hooks"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/sshutils"
	"github.com/wyrd-company/gelato/pkg/webhook"
	gossh "golang.org/x/crypto/ssh"
)

var _ hooks.Hooks = (*Backend)(nil)

// PostReceive is called by the git post-receive hook.
//
// It implements Hooks.
func (d *Backend) PostReceive(_ context.Context, _ io.Writer, _ io.Writer, repo string, args []hooks.HookArg) {
	d.logger.Debug("post-receive hook called", "repo", repo, "args", args)
}

// PreReceive is called by the git pre-receive hook.
//
// It implements Hooks.
func (d *Backend) PreReceive(_ context.Context, _ io.Writer, _ io.Writer, repo string, args []hooks.HookArg) {
	d.logger.Debug("pre-receive hook called", "repo", repo, "args", args)
}

// Update is called by the git update hook.
//
// It implements Hooks.
func (d *Backend) Update(ctx context.Context, _ io.Writer, _ io.Writer, repo string, arg hooks.HookArg) {
	d.logger.Debug("update hook called", "repo", repo, "arg", arg)

	// Find user
	var user proto.User
	if pubkey := os.Getenv("SOFT_SERVE_PUBLIC_KEY"); pubkey != "" {
		pk, _, err := sshutils.ParseAuthorizedKey(pubkey)
		if err != nil {
			d.logger.Error("error parsing public key", "err", err)
			return
		}

		if cert, ok := pk.(*gossh.Certificate); ok {
			user = certauth.NewIdentity(cert)
		} else {
			user, err = d.UserByPublicKey(ctx, pk)
			if err != nil {
				d.logger.Error("error finding user from public key", "key", pubkey, "err", err)
				return
			}
		}
	} else if username := os.Getenv("SOFT_SERVE_USERNAME"); username != "" {
		var err error
		user, err = d.User(ctx, username)
		if err != nil {
			d.logger.Error("error finding user from username", "username", username, "err", err)
			return
		}
	} else {
		d.logger.Error("error finding user")
		return
	}
	ctx = proto.WithUserContext(ctx, user)

	// Get repo
	r, err := d.Repository(ctx, repo)
	if err != nil {
		d.logger.Error("error finding repository", "repo", repo, "err", err)
		return
	}

	if git.IsZeroHash(arg.OldSha) || git.IsZeroHash(arg.NewSha) {
		wh, err := webhook.NewBranchTagEvent(ctx, user, r, arg.RefName, arg.OldSha, arg.NewSha)
		if err != nil {
			d.logger.Error("error creating branch_tag webhook", "err", err)
		} else if err := webhook.SendEvent(ctx, wh); err != nil {
			d.logger.Error("error sending branch_tag webhook", "err", err)
		}
		if git.IsZeroHash(arg.OldSha) && !git.IsZeroHash(arg.NewSha) {
			switch {
			case strings.HasPrefix(arg.RefName, git.RefsHeads):
				d.publishRepositoryEvent(ctx, messages.RepositoryEvent{
					Type:       messages.EventBranchCreated,
					Repository: r.Name(),
					Ref:        arg.RefName,
					Branch:     strings.TrimPrefix(arg.RefName, git.RefsHeads),
					OldSHA:     arg.OldSha,
					NewSHA:     arg.NewSha,
				})
			case strings.HasPrefix(arg.RefName, git.RefsTags):
				d.publishRepositoryEvent(ctx, messages.RepositoryEvent{
					Type:       messages.EventRepositoryTagged,
					Repository: r.Name(),
					Ref:        arg.RefName,
					Tag:        strings.TrimPrefix(arg.RefName, git.RefsTags),
					OldSHA:     arg.OldSha,
					NewSHA:     arg.NewSha,
				})
			}
		}
	}
	wh, err := webhook.NewPushEvent(ctx, user, r, arg.RefName, arg.OldSha, arg.NewSha)
	if err != nil {
		d.logger.Error("error creating push webhook", "err", err)
	} else if err := webhook.SendEvent(ctx, wh); err != nil {
		d.logger.Error("error sending push webhook", "err", err)
	}

	if d.cfg.RemotePush.Enabled {
		if err := d.startRemotePushWorker(r.Name(), arg, user.Username()); err != nil {
			d.logger.Error("error starting remote push worker", "repo", repo, "ref", arg.RefName, "err", err)
		}
	}
}

// PostUpdate is called by the git post-update hook.
//
// It implements Hooks.
func (d *Backend) PostUpdate(ctx context.Context, _ io.Writer, _ io.Writer, repo string, args ...string) {
	d.logger.Debug("post-update hook called", "repo", repo, "args", args)

	var wg sync.WaitGroup

	// Populate last-modified file.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := populateLastModified(ctx, d, repo); err != nil {
			d.logger.Error("error populating last-modified", "repo", repo, "err", err)
			return
		}
	}()

	wg.Wait()
}

func populateLastModified(ctx context.Context, d *Backend, name string) error {
	var rr *repo
	_rr, err := d.Repository(ctx, name)
	if err != nil {
		return err
	}

	if r, ok := _rr.(*repo); ok {
		rr = r
	} else {
		return proto.ErrRepoNotFound
	}

	r, err := rr.Open()
	if err != nil {
		return err
	}

	c, err := r.LatestCommitTime()
	if err != nil {
		return err
	}

	return rr.writeLastModified(c)
}

func (d *Backend) startRemotePushWorker(repo string, arg hooks.HookArg, actor string) error {
	executable := os.Getenv("SOFT_SERVE_BIN_PATH")
	if executable == "" {
		var err error
		executable, err = os.Executable()
		if err != nil {
			return err
		}
	}

	//nolint:noctx // The worker continues after the receive hook returns.
	cmd := exec.Command(executable, "hook", "remote-push", repo, arg.RefName, arg.OldSha, arg.NewSha)
	cmd.Env = append(os.Environ(), d.cfg.Environ()...)
	cmd.Env = append(cmd.Env, "SOFT_SERVE_USERNAME="+actor)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// PushUpdatedRef pushes one updated ref to the repository's configured remote.
func (d *Backend) PushUpdatedRef(ctx context.Context, repo string, arg hooks.HookArg) error {
	r, err := d.Repository(ctx, repo)
	if err != nil {
		return err
	}
	return d.pushUpdatedRef(ctx, r, arg)
}

func (d *Backend) pushUpdatedRef(ctx context.Context, repo proto.Repository, arg hooks.HookArg) error {
	if reason := d.ImportsDisabledReason(); reason != "" {
		return fmt.Errorf("remote push: %w: %s", proto.ErrImportsDisabled, reason)
	}

	r, err := repo.Open()
	if err != nil {
		return err
	}

	remoteOutput, err := git.NewCommand("remote").WithContext(ctx).RunInDir(r.Path)
	if err != nil {
		return err
	}
	remotes := strings.Fields(string(remoteOutput))
	if len(remotes) == 0 {
		return nil
	}
	remote := remotes[0]

	// remote_push.timeout bounds the whole push: the check of the remote,
	// which looks its hostname up, the wait for a mirror sync and the push
	// itself. At the limit the push's whole git process group is stopped,
	// ssh included, so a remote that accepts the connection and then stalls
	// cannot keep the push running.
	pushCtx := ctx
	if d.cfg.RemotePush.Timeout > 0 {
		var cancel context.CancelFunc
		pushCtx, cancel = context.WithTimeout(ctx, d.cfg.RemotePush.Timeout)
		defer cancel()
	}
	// stopped returns, for err from the given step of the push, the error
	// that says the push stopped at the limit once it has passed, and err
	// otherwise.
	stopped := func(err error, step string) error {
		if errors.Is(pushCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("remote push: stopped at remote_push.timeout (%s) while %s: %w", d.cfg.RemotePush.Timeout, step, pushCtx.Err())
		}
		return err
	}

	// The push goes to the remote's stored URLs, which may predate the check
	// at import, so check them, and push only with the environment the check
	// depends on.
	checked, err := ValidateRepositoryRemotes(pushCtx, r.Path, d.RepositoryRemotePolicy(ctx, repo), true, remote)
	if err != nil {
		return stopped(fmt.Errorf("remote push: %w", err), "checking the remote")
	}

	refspec := arg.RefName + ":" + arg.RefName
	if git.IsZeroHash(arg.NewSha) {
		refspec = ":" + arg.RefName
	} else if repo.IsMirror() {
		refspec = "+" + refspec
	}
	// "--" makes git read the remote as the destination even when its name
	// starts with a dash.
	args := []string{"push", "--", remote, refspec}

	env, err := RemoteGitEnv(pushCtx, d.cfg, r.Path, checked...)
	if err != nil {
		return stopped(err, "checking git's settings for the remote")
	}

	// A push updates the remote's tracking refs, so it waits for a mirror
	// sync of the repository, which may prune them, to finish.
	release, err := waitForRepository(pushCtx, r.Path)
	if err != nil {
		return stopped(fmt.Errorf("remote push: waiting for a mirror sync of the repository: %w", err), "waiting for a mirror sync of the repository")
	}
	defer release()

	if _, err := runRemoteGit(pushCtx, r.Path, env, args...); err != nil {
		return stopped(fmt.Errorf("remote push: %w", err), "pushing")
	}

	d.publishRepositoryEvent(ctx, messages.RepositoryEvent{
		Type:       messages.EventRepositoryRemotePushed,
		Repository: repo.Name(),
		Ref:        arg.RefName,
		OldSHA:     arg.OldSha,
		NewSHA:     arg.NewSha,
		Remote:     remote,
		Mirror:     repo.IsMirror(),
	})
	return nil
}
