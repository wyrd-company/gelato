package backend

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// remoteGitWaitDelay is how long runRemoteGit waits, once its context has
// ended and the git process group has been killed, for the output pipes to
// close before it closes them itself.
const remoteGitWaitDelay = 5 * time.Second

// runRemoteGit runs a git command that reaches a remote (a clone, fetch or
// push) in dir with env added to the server's environment, and returns its
// standard output.
//
// git reaches a remote through helper processes of its own: ssh, or
// git-remote-https. Killing git alone leaves them running, still holding the
// connection and git's output pipes, and waiting for the command would then
// last as long as the remote keeps the connection open. So the command runs
// in a process group of its own, and when ctx ends the whole group is
// killed. Output pipes still held after that, by a process that left the
// group, are closed after remoteGitWaitDelay.
//
// When ctx ends before the command finishes, the error wraps ctx's error,
// so errors.Is(err, context.DeadlineExceeded) reports a command stopped by
// a deadline. Otherwise a failed command's error carries git's standard
// error for the server log.
func runRemoteGit(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	killProcessGroupOnCancel(cmd)
	cmd.WaitDelay = remoteGitWaitDelay

	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("git %s stopped: %w", args[0], ctxErr)
	}
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, msg)
	}
	return nil, fmt.Errorf("git %s: %w", args[0], err)
}
