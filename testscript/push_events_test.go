package testscript

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/test"
)

type eventCaptureKey struct{}

func TestPushEvents(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	// A local SSH remote for the detached worker to push to.
	root := t.TempDir()
	repo := filepath.Join(root, "remote.git")
	head := test.CommitToBareRepository(t, repo, "README.md", "remote\n")
	test.RunGit(t, repo, "update-ref", "refs/heads/old", head)
	keyPath := filepath.Join(t.TempDir(), "client")
	remote := test.ServeGitOverSSH(t, root, test.WriteClientKey(t, keyPath))

	runScripts(t, "./testdata/push-events", func(e *testscript.Env) error {
		ctx, cancel := context.WithCancel(t.Context())
		e.Defer(cancel)
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		e.Defer(func() { _ = l.Close() })
		publications := make(chan []byte, 32)
		go captureEvents(ctx, l, publications)

		e.Values[eventCaptureKey{}] = publications
		e.Setenv("GELATO_NATS_ENABLED", "true")
		e.Setenv("GELATO_NATS_URL", "nats://"+l.Addr().String())
		e.Setenv("GELATO_NATS_SUBJECT_PREFIX", "test")
		e.Setenv("GELATO_SSH_CLIENT_KEY_PATH", keyPath)
		e.Setenv("TEST_REMOTE_URL", "ssh://git@"+remote.Addr+"/remote.git")
		e.Setenv("TEST_REMOTE_PATH", repo)
		return nil
	})
}

// captureEvents accepts the messages Gelato publishes on the NATS wire. It
// implements the publisher handshake and reads frames directly, so tests can
// inspect the bytes produced by the server and its hook subprocesses.
func captureEvents(ctx context.Context, l net.Listener, publications chan<- []byte) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
			_, _ = io.WriteString(conn, "INFO {\"headers\":true,\"max_payload\":1048576}\r\n")
			r := bufio.NewReader(conn)
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				fields := strings.Fields(line)
				if len(fields) == 0 {
					continue
				}
				switch fields[0] {
				case "PING":
					_, _ = io.WriteString(conn, "PONG\r\n")
				case "HPUB":
					if len(fields) != 4 {
						return
					}
					header, headerErr := strconv.Atoi(fields[2])
					size, sizeErr := strconv.Atoi(fields[3])
					if headerErr != nil || sizeErr != nil || header < 0 || size < header || size > 1048576 {
						return
					}
					buf := make([]byte, size+2)
					if _, err := io.ReadFull(r, buf); err != nil {
						return
					}
					// Each event is published by repository too. Capture the
					// event-type subject once per publication.
					if strings.HasPrefix(fields[1], "test.events.type.") {
						select {
						case publications <- buf[header:size]:
						case <-ctx.Done():
							return
						}
					}
				}
			}
		}()
	}
}

func cmdExpectEvent(ts *testscript.TestScript, neg bool, args []string) {
	if (!neg && len(args) != 4) || (neg && len(args) != 3) {
		ts.Fatalf("usage: expect-event TYPE REPOSITORY REF ACTOR or ! expect-event TYPE REPOSITORY REF")
	}
	publications, ok := ts.Value(eventCaptureKey{}).(chan []byte)
	if !ok {
		ts.Fatalf("event capture was not started")
	}
	wait := 10 * time.Second
	if neg {
		wait = 200 * time.Millisecond
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()

	for {
		select {
		case <-deadline.C:
			if !neg {
				ts.Fatalf("no published event %s for %s %s", args[0], args[1], args[2])
			}
			return
		case payload := <-publications:
			var event messages.RepositoryEvent
			ts.Check(messages.Unmarshal(payload, &event))
			if event.Type != args[0] || event.Repository != args[1] || event.Ref != args[2] {
				continue
			}
			if neg {
				ts.Fatalf("unexpected event %s for %s %s", event.Type, event.Repository, event.Ref)
			}
			fmt.Fprintf(ts.Stdout(), "%s %s %s actor=%q\n", event.Type, event.Repository, event.Ref, event.Actor)
			if event.Actor != args[3] {
				ts.Fatalf("%s for %s %s: actor = %q, want %q", event.Type, event.Repository, event.Ref, event.Actor, args[3])
			}
			return
		}
	}
}
