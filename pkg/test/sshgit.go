package test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// WriteClientKey writes a new ed25519 private key in OpenSSH format to path,
// readable only by its owner as ssh requires, and returns its public key.
func WriteClientKey(t testing.TB, path string) ssh.PublicKey {
	t.Helper()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer.PublicKey()
}

// GitSSHServer serves the Git repositories under a directory over SSH on the
// loopback address, to clients that present an allowed key. It runs
// git-upload-pack and git-receive-pack for the paths they ask for.
type GitSSHServer struct {
	// Addr is the server's host:port.
	Addr string

	// stall makes the server accept git commands and never answer them.
	stall bool

	mu          sync.Mutex
	connections int
	open        map[net.Conn]bool
}

// Connections returns how many SSH connections the server has accepted.
func (s *GitSSHServer) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connections
}

// Open returns how many of the server's SSH connections are still open: the
// client has not closed them.
func (s *GitSSHServer) Open() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open)
}

// ServeGitOverSSH starts a GitSSHServer for the repositories under root that
// accepts clients presenting clientKey. It stops when the test ends.
func ServeGitOverSSH(t testing.TB, root string, clientKey ssh.PublicKey) *GitSSHServer {
	t.Helper()
	return serveGitOverSSH(t, root, clientKey, false)
}

// ServeStallingGitOverSSH starts a GitSSHServer that stands for a remote
// that accepts a connection and then stalls: it completes the SSH handshake
// with clients presenting clientKey and accepts their git command, and then
// sends nothing more. It holds each connection open until the client closes
// it or the test ends.
func ServeStallingGitOverSSH(t testing.TB, clientKey ssh.PublicKey) *GitSSHServer {
	t.Helper()
	return serveGitOverSSH(t, t.TempDir(), clientKey, true)
}

func serveGitOverSSH(t testing.TB, root string, clientKey ssh.PublicKey, stall bool) *GitSSHServer {
	t.Helper()

	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	allowed := string(clientKey.Marshal())
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if string(key.Marshal()) != allowed {
				return nil, errors.New("key not allowed")
			}
			return &ssh.Permissions{}, nil
		},
	}
	cfg.AddHostKey(hostSigner)

	l, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx
	if err != nil {
		t.Fatal(err)
	}
	s := &GitSSHServer{Addr: l.Addr().String(), stall: stall, open: make(map[net.Conn]bool)}
	t.Cleanup(func() {
		_ = l.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for conn := range s.open {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.connections++
			s.open[conn] = true
			s.mu.Unlock()
			go func() {
				s.serveConn(conn, cfg, root)
				s.mu.Lock()
				delete(s.open, conn)
				s.mu.Unlock()
			}()
		}
	}()
	return s
}

func (s *GitSSHServer) serveConn(conn net.Conn, cfg *ssh.ServerConfig, root string) {
	defer conn.Close() //nolint:errcheck
	_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "only sessions are served")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			return
		}
		go s.serveSession(ch, chReqs, root)
	}
}

func (s *GitSSHServer) serveSession(ch ssh.Channel, reqs <-chan *ssh.Request, root string) {
	defer ch.Close() //nolint:errcheck
	for req := range reqs {
		if req.Type != "exec" {
			// Environment requests (GIT_PROTOCOL) and the like are refused;
			// git falls back to protocol version 0.
			_ = req.Reply(false, nil)
			continue
		}
		if len(req.Payload) < 4 {
			_ = req.Reply(false, nil)
			return
		}
		n := binary.BigEndian.Uint32(req.Payload)
		command := string(req.Payload[4:])
		if int(n) != len(command) {
			_ = req.Reply(false, nil)
			return
		}
		service, path, ok := strings.Cut(command, " ")
		if !ok || (service != "git-upload-pack" && service != "git-receive-pack") {
			_ = req.Reply(false, nil)
			return
		}
		path = strings.Trim(path, "'")
		_ = req.Reply(true, nil)
		if s.stall {
			// Send nothing, and wait for the client to go.
			continue
		}

		cmd := exec.Command(service, filepath.Join(root, filepath.Clean("/"+path))) //nolint:gosec,noctx
		cmd.Stdin = ch
		cmd.Stdout = ch
		cmd.Stderr = ch.Stderr()
		status := uint32(0)
		if err := cmd.Run(); err != nil {
			status = 1
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				status = uint32(exitErr.ExitCode()) //nolint:gosec
			}
		}
		_ = ch.CloseWrite()
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}

// StallingServer accepts TCP connections and never sends anything on them.
// It stands for a remote that accepts a connection and then stalls.
type StallingServer struct {
	// Addr is the server's host:port.
	Addr string

	mu       sync.Mutex
	accepted int
	open     map[net.Conn]bool
}

// Accepted returns how many connections the server has accepted.
func (s *StallingServer) Accepted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accepted
}

// Open returns how many of the server's connections are still open: the
// client has not closed them.
func (s *StallingServer) Open() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open)
}

// ServeStalling starts a StallingServer on the loopback address. It holds
// each connection open, reading and discarding what the client sends, until
// the client closes it or the test ends.
func ServeStalling(t testing.TB) *StallingServer {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx
	if err != nil {
		t.Fatal(err)
	}
	s := &StallingServer{Addr: l.Addr().String(), open: make(map[net.Conn]bool)}
	t.Cleanup(func() {
		_ = l.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for conn := range s.open {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.accepted++
			s.open[conn] = true
			s.mu.Unlock()
			go func() {
				_, _ = io.Copy(io.Discard, conn)
				_ = conn.Close()
				s.mu.Lock()
				delete(s.open, conn)
				s.mu.Unlock()
			}()
		}
	}()
	return s
}

// CountConnections listens on the loopback address and counts the TCP
// connections made to it, closing each at once. It returns the address and a
// function that reports the count so far.
func CountConnections(t testing.TB) (addr string, count func() int) {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	var mu sync.Mutex
	n := 0
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			n++
			mu.Unlock()
			_ = conn.Close()
		}
	}()
	return l.Addr().String(), func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}
