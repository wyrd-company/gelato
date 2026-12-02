package ssh

import (
	"fmt"
	"runtime/debug"

	"charm.land/log/v2"
	"charm.land/ssh"
	"charm.land/wish/v2"
	"github.com/wyrd-company/gelato/pkg/ssh/cmd"
)

// internalError is what a client is told on stderr when the server fails
// while handling its session.
const internalError = "Error: internal server error"

// RecoverMiddleware composes mw as wish's recover middleware does, and
// recovers a panic while handling a session, so that it ends that session
// and not the server. The panic and its stack go to logger. The client is
// told only that the server failed, and the session exits with status 1.
func RecoverMiddleware(logger *log.Logger, mw ...wish.Middleware) wish.Middleware {
	h := func(ssh.Session) {}
	for _, m := range mw {
		h = m(h)
	}
	return func(sh ssh.Handler) ssh.Handler {
		return func(s ssh.Session) {
			recoverSession(logger, s, h)
			recoverSession(logger, s, sh)
		}
	}
}

// recoverSession runs h for s and handles a panic h raises as
// RecoverMiddleware says.
func recoverSession(logger *log.Logger, s ssh.Session, h ssh.Handler) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		logger.Error("panic while handling an SSH session",
			"command", cmd.CommandName(s.Command()),
			"panic", r,
			"stack", string(debug.Stack()))
		_, _ = fmt.Fprintln(s.Stderr(), internalError)
		_ = s.Exit(1)
	}()
	h(s)
}
