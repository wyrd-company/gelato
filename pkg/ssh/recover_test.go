package ssh

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"

	"charm.land/log/v2"
	"charm.land/ssh"
	"charm.land/wish/v2"
	"charm.land/wish/v2/testsession"
	gossh "golang.org/x/crypto/ssh"
)

// lockedBuffer is a bytes.Buffer that the server and the test can use at the
// same time.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A session whose handler panics, before or after writing output, exits with
// status 1 and tells the client only that the server failed. The server logs
// the panic with its stack. A session that does not panic is unchanged.
func TestRecoverMiddlewareReportsFailure(t *testing.T) {
	const detail = "panic detail for the log only"
	for _, tt := range []struct {
		name       string
		handler    func(ssh.Session)
		wantStatus int
		wantStdout string
		wantStderr string
		wantLogged bool
	}{
		{
			name:       "panic",
			handler:    func(ssh.Session) { panic(detail) },
			wantStatus: 1,
			wantStderr: internalError + "\n",
			wantLogged: true,
		},
		{
			name: "panic after output",
			handler: func(s ssh.Session) {
				wish.Println(s, "partial")
				panic(detail)
			},
			wantStatus: 1,
			wantStdout: "partial\n",
			wantStderr: internalError + "\n",
			wantLogged: true,
		},
		{
			name: "no panic",
			handler: func(s ssh.Session) {
				wish.Println(s, "done")
				_ = s.Exit(0)
			},
			wantStdout: "done\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs lockedBuffer
			logger := log.New(&logs)
			handler := tt.handler
			mw := RecoverMiddleware(logger, func(ssh.Handler) ssh.Handler { return handler })
			sess := testsession.New(t, &ssh.Server{Handler: mw(func(ssh.Session) {})}, nil)

			var stdout, stderr bytes.Buffer
			sess.Stdout = &stdout
			sess.Stderr = &stderr
			err := sess.Run("command")

			status := 0
			var exitErr *gossh.ExitError
			if errors.As(err, &exitErr) {
				status = exitErr.ExitStatus()
			} else if err != nil {
				t.Fatalf("session: %v", err)
			}
			if status != tt.wantStatus {
				t.Errorf("exit status = %d, want %d", status, tt.wantStatus)
			}
			if stdout.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantStdout)
			}
			if stderr.String() != tt.wantStderr {
				t.Errorf("stderr = %q, want %q", stderr.String(), tt.wantStderr)
			}

			logged := logs.String()
			if got := strings.Contains(logged, detail); got != tt.wantLogged {
				t.Errorf("log has the panic = %t, want %t; log:\n%s", got, tt.wantLogged, logged)
			}
			if got := strings.Contains(logged, "goroutine "); got != tt.wantLogged {
				t.Errorf("log has a stack = %t, want %t; log:\n%s", got, tt.wantLogged, logged)
			}
		})
	}
}
