package ssrf

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestHTTPSPinIsUsedByGit checks that git, run with the environment GitEnv
// builds for an https remote that names a host, connects to the pinned
// address and not to the address its own lookup of the name gives. The
// remote names localhost, which resolves to 127.0.0.1; the pin, built as
// ValidateGitRemote builds it, gives 127.0.0.2. An HTTPS server listens on
// 127.0.0.2 and a counting listener on 127.0.0.1, on the same port. Without
// the pin, git connects to 127.0.0.1, which shows the fixture tells the two
// apart.
func TestHTTPSPinIsUsedByGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	pinned, other := listenOnSamePort(t, "127.0.0.2", "127.0.0.1")
	var unpinned atomic.Int32
	go func() {
		for {
			c, err := other.Accept()
			if err != nil {
				return
			}
			unpinned.Add(1)
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = other.Close() })

	var mu sync.Mutex
	var requests []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Host+r.URL.Path)
		mu.Unlock()
		http.NotFound(w, r)
	}))
	srv.Listener = pinned
	srv.StartTLS()
	t.Cleanup(srv.Close)

	port := pinned.Addr().(*net.TCPAddr).Port
	remote := "https://localhost:" + strconv.Itoa(port) + "/repo.git"
	u, err := url.Parse(remote)
	if err != nil {
		t.Fatal(err)
	}
	checked := ValidatedGitRemote{
		Transport: GitTransportHTTP,
		Host:      "localhost",
		Port:      strconv.Itoa(port),
		URL:       remote,
		Config:    curlResolvePin(u, netip.MustParseAddr("127.0.0.2")),
	}
	if len(checked.Config) != 1 {
		t.Fatalf("pin = %v, want one entry", checked.Config)
	}

	lsRemote := func(env []string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", "ls-remote", remote)
		cmd.Dir = t.TempDir()
		cmd.Env = append(withoutProxies(os.Environ()), env...)
		cmd.Env = append(cmd.Env, "GIT_SSL_NO_VERIFY=1", "GIT_TERMINAL_PROMPT=0")
		// The server answers 404, so git fails after it connects.
		out, _ := cmd.CombinedOutput()
		t.Logf("git ls-remote: %s", strings.TrimSpace(string(out)))
	}

	lsRemote(GitEnv(checked))
	mu.Lock()
	got := append([]string(nil), requests...)
	mu.Unlock()
	want := "localhost:" + strconv.Itoa(port) + "/repo.git/info/refs"
	if len(got) == 0 || got[0] != want {
		t.Errorf("requests at the pinned address = %q, want %q first", got, want)
	}
	if n := unpinned.Load(); n != 0 {
		t.Errorf("git made %d connections to the name's own address, want 0", n)
	}

	// Control: with no pin, git connects to the name's own address.
	lsRemote(GitEnv(ValidatedGitRemote{Transport: GitTransportHTTP, URL: remote}))
	if n := unpinned.Load(); n == 0 {
		t.Error("without the pin git made no connection to the name's own address; the fixture cannot tell the addresses apart")
	}
}

// listenOnSamePort listens on a port of addr and on the same port of
// sameAs, skipping the test when it cannot (127.0.0.2 is not a loopback
// address everywhere).
func listenOnSamePort(t *testing.T, addr, sameAs string) (net.Listener, net.Listener) {
	t.Helper()
	var lc net.ListenConfig
	for range 20 {
		first, err := lc.Listen(context.Background(), "tcp", net.JoinHostPort(addr, "0"))
		if err != nil {
			t.Skipf("cannot listen on %s: %v", addr, err)
		}
		port := strconv.Itoa(first.Addr().(*net.TCPAddr).Port)
		second, err := lc.Listen(context.Background(), "tcp", net.JoinHostPort(sameAs, port))
		if err == nil {
			return first, second
		}
		_ = first.Close()
	}
	t.Skipf("cannot listen on %s and %s on one port", addr, sameAs)
	return nil, nil
}

// withoutProxies returns env without the proxy variables curl reads.
func withoutProxies(env []string) []string {
	var out []string
	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		switch strings.ToLower(name) {
		case "http_proxy", "https_proxy", "all_proxy", "no_proxy":
			continue
		}
		out = append(out, e)
	}
	return out
}
