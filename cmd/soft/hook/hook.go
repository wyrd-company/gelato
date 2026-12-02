package hook

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"charm.land/log/v2"
	"github.com/spf13/cobra"
	"github.com/wyrd-company/gelato/cmd"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/events"
	"github.com/wyrd-company/gelato/pkg/hooks"
)

var (
	// ErrInternalServerError indicates that an internal server error occurred.
	ErrInternalServerError = errors.New("internal server error")

	// ErrCustomHookFailed indicates that a custom hook in the data
	// directory's hooks folder exited with an error or could not be run. A
	// failing pre-receive hook declines the whole push; a failing update
	// hook declines the update of its ref.
	ErrCustomHookFailed = errors.New("custom hook failed")

	// Deprecated: this flag is ignored.
	configPath string

	// Command is the hook command.
	Command = &cobra.Command{
		Use:    "hook",
		Short:  "Run git server hooks",
		Long:   "Handles Gelato git server hooks.",
		Hidden: true,
		PersistentPreRunE: func(c *cobra.Command, args []string) error {
			if err := cmd.LoggerErrorFromContext(c.Context()); err != nil {
				return fmt.Errorf("failed to create logger: %w", err)
			}
			logger := log.FromContext(c.Context())
			if err := cmd.InitBackendContext(c, args); err != nil {
				logger.Error("failed to initialize backend context", "err", err)
				return ErrInternalServerError
			}

			return nil
		},
		PersistentPostRunE: func(c *cobra.Command, args []string) error {
			logger := log.FromContext(c.Context())
			if err := cmd.CloseDBContext(c, args); err != nil {
				logger.Error("failed to close backend", "err", err)
				return ErrInternalServerError
			}

			return nil
		},
	}

	// Git hooks read the config from the environment, based on
	// $SOFT_SERVE_DATA_PATH. We already parse the config when the binary
	// starts, so we don't need to do it again.
	// The --config flag is now deprecated.
	hooksRunE = func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cfg := config.FromContext(ctx)

		// This is set in the server before invoking git-receive-pack/git-upload-pack
		repoName := os.Getenv("SOFT_SERVE_REPO_NAME")

		return runHook(ctx, hookRun{
			hooks:          backend.FromContext(ctx),
			logger:         log.FromContext(ctx).With("repo", repoName),
			name:           cmd.Name(),
			repo:           repoName,
			customHookPath: filepath.Join(cfg.DataPath, "hooks", cmd.Name()),
			args:           args,
			stdin:          cmd.InOrStdin(),
			stdout:         cmd.OutOrStdout(),
			stderr:         cmd.ErrOrStderr(),
		})
	}

	preReceiveCmd = &cobra.Command{
		Use:   "pre-receive",
		Short: "Run git pre-receive hook",
		RunE:  hooksRunE,
	}

	updateCmd = &cobra.Command{
		Use:   "update",
		Short: "Run git update hook",
		Args:  cobra.ExactArgs(3),
		RunE:  hooksRunE,
	}

	postReceiveCmd = &cobra.Command{
		Use:   "post-receive",
		Short: "Run git post-receive hook",
		RunE:  hooksRunE,
	}

	postUpdateCmd = &cobra.Command{
		Use:   "post-update",
		Short: "Run git post-update hook",
		RunE:  hooksRunE,
	}

	remotePushCmd = &cobra.Command{
		Use:    "remote-push REPOSITORY REF OLD_SHA NEW_SHA",
		Short:  "Push an updated ref to the configured remote",
		Hidden: true,
		Args:   cobra.ExactArgs(4),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := events.WithActor(cmd.Context(), os.Getenv("SOFT_SERVE_USERNAME"))
			hks := backend.FromContext(ctx)
			if err := hks.PushUpdatedRef(ctx, args[0], hooks.HookArg{
				RefName: args[1],
				OldSha:  args[2],
				NewSha:  args[3],
			}); err != nil {
				log.FromContext(ctx).Error("failed to push repository ref to remote", "repo", args[0], "ref", args[1], "err", err)
				return ErrInternalServerError
			}
			return nil
		},
	}
)

func init() {
	Command.PersistentFlags().StringVar(&configPath, "config", "", "path to config file (deprecated)")
	Command.AddCommand(
		preReceiveCmd,
		updateCmd,
		postReceiveCmd,
		postUpdateCmd,
		remotePushCmd,
	)
}

// hookRun is one run of a Git server hook.
type hookRun struct {
	hooks          hooks.Hooks
	logger         *log.Logger
	name           string
	repo           string
	customHookPath string
	args           []string
	stdin          io.Reader
	stdout         io.Writer
	stderr         io.Writer
}

// runHook runs Gelato's built-in hook and the custom hook in the data
// directory's hooks folder.
//
// Only pre-receive and update can decline updates. pre-receive applies to
// the whole push: the custom hook runs first, and the built-in pre-receive
// hook runs only when it allows the push. update applies to one ref: Git
// runs it once per ref, the custom hook runs first, and the built-in update
// hook runs only when the custom hook allows the update of that ref. The
// built-in update hook sends webhooks, publishes repository events and
// starts the remote push for that ref, so this work follows the custom
// decision for the ref.
//
// post-receive and post-update run after Git has updated the refs: the
// built-in hook runs first, and a failing custom hook fails this hook, which
// Git reports to the pusher while the push stays accepted.
//
// A failing custom hook returns ErrCustomHookFailed. The details go to the
// server log, not to the pusher.
func runHook(ctx context.Context, h hookRun) error {
	logger := h.logger

	var buf bytes.Buffer
	opts := make([]hooks.HookArg, 0)

	switch h.name {
	case hooks.PreReceiveHook, hooks.PostReceiveHook:
		scanner := bufio.NewScanner(h.stdin)
		for scanner.Scan() {
			buf.Write(scanner.Bytes())
			buf.WriteByte('\n')
			fields := strings.Fields(scanner.Text())
			if len(fields) != 3 {
				logger.Error(fmt.Sprintf("invalid %s hook input", h.name), "input", scanner.Text())
				continue
			}
			opts = append(opts, hooks.HookArg{
				OldSha:  fields[0],
				NewSha:  fields[1],
				RefName: fields[2],
			})
		}
	}

	runCustom := func() error {
		if err := runCustomHook(ctx, h.customHookPath, &buf, h.stdout, h.stderr, h.args...); err != nil {
			logger.Error("failed to run custom hook", "hook", h.name, "path", h.customHookPath, "err", err)
			return ErrCustomHookFailed
		}
		return nil
	}

	switch h.name {
	case hooks.PreReceiveHook:
		if err := runCustom(); err != nil {
			return err
		}
		h.hooks.PreReceive(ctx, h.stdout, h.stderr, h.repo, opts)
		return nil
	case hooks.UpdateHook:
		if len(h.args) != 3 {
			logger.Error("invalid update hook input", "input", h.args)
			return runCustom()
		}
		if err := runCustom(); err != nil {
			return err
		}
		h.hooks.Update(ctx, h.stdout, h.stderr, h.repo, hooks.HookArg{
			RefName: h.args[0],
			OldSha:  h.args[1],
			NewSha:  h.args[2],
		})
		return nil
	case hooks.PostReceiveHook:
		h.hooks.PostReceive(ctx, h.stdout, h.stderr, h.repo, opts)
	case hooks.PostUpdateHook:
		h.hooks.PostUpdate(ctx, h.stdout, h.stderr, h.repo, h.args...)
	}

	return runCustom()
}

func runCommand(ctx context.Context, in io.Reader, out io.Writer, err io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = err
	return cmd.Run()
}

// runCustomHook runs the custom hook at path when it is an executable file,
// and returns its error. A missing, directory or non-executable hook is not
// run and returns nil.
func runCustomHook(ctx context.Context, path string, in io.Reader, out io.Writer, err io.Writer, args ...string) error {
	stat, statErr := os.Stat(path)
	if statErr != nil || stat.IsDir() || stat.Mode()&0o111 == 0 {
		return nil
	}

	return runCommand(ctx, in, out, err, path, args...)
}
