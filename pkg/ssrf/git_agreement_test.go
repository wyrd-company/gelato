package ssrf

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gitTargetProbe runs git against remotes with a stand-in ssh command and a
// stand-in git:// proxy command, and reports the host and port git would
// connect to.
type gitTargetProbe struct {
	dir string
}

func newGitTargetProbe(t *testing.T) *gitTargetProbe {
	t.Helper()
	for _, bin := range []string{"git", "ssh"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s is not installed", bin)
		}
	}

	dir := t.TempDir()
	// Each stand-in writes its arguments, one per line, and fails, so git
	// stops without a connection.
	for name, body := range map[string]string{
		"ssh":   "#!/bin/sh\nprintf 'ssh\\n' > \"$GIT_TARGET_OUT\"\nprintf '%s\\n' \"$@\" >> \"$GIT_TARGET_OUT\"\nexit 1\n",
		"proxy": "#!/bin/sh\nprintf 'proxy\\n%s\\n%s\\n' \"$1\" \"$2\" > \"$GIT_TARGET_OUT\"\nexit 1\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil { //nolint:gosec
			t.Fatal(err)
		}
	}
	return &gitTargetProbe{dir: dir}
}

// probeOutcome is what happened when git was given a remote.
type probeOutcome int

const (
	// probeConnected: git ran the stand-in ssh or proxy command, so the
	// result names the transport, host and port git connects to.
	probeConnected probeOutcome = iota
	// probeGitRefused: git refused the remote itself ("fatal: ..."),
	// without running a stand-in, so it connects nowhere.
	probeGitRefused
	// probeSSHRefused: git ran ssh, but ssh refused the destination git gave
	// it (ssh -G fails), so ssh connects nowhere.
	probeSSHRefused
)

// probeResult is the outcome for one remote.
type probeResult struct {
	outcome               probeOutcome
	transport, host, port string
	// detail is git's or ssh's message for a refusal.
	detail string
}

// target runs git against remote. Anything that is neither a connection
// attempt through a stand-in nor a refusal by git or ssh, such as a timeout
// or unreadable stand-in output, fails the test: it means the probe, not
// git, did not work.
func (p *gitTargetProbe) target(t *testing.T, remote string, env ...string) probeResult {
	t.Helper()

	out := filepath.Join(p.dir, "out")
	_ = os.Remove(out)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--", remote)
	cmd.Dir = p.dir
	cmd.Env = append(os.Environ(),
		"HOME="+p.dir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_SSH_COMMAND="+filepath.Join(p.dir, "ssh"),
		"GIT_SSH_VARIANT=ssh",
		"GIT_PROXY_COMMAND="+filepath.Join(p.dir, "proxy"),
		"GIT_TARGET_OUT="+out,
	)
	cmd.Env = append(cmd.Env, env...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("git ls-remote %q did not finish: %v", remote, ctx.Err())
	}

	data, err := os.ReadFile(out)
	if err != nil {
		// No stand-in ran. That is a refusal only if git said so.
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) && strings.Contains(stderr.String(), "fatal:") {
			return probeResult{outcome: probeGitRefused, detail: strings.TrimSpace(stderr.String())}
		}
		t.Fatalf("git ls-remote %q ran no stand-in and gave no refusal: err %v, stderr %q", remote, runErr, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	switch lines[0] {
	case "proxy":
		if len(lines) < 3 {
			t.Fatalf("proxy arguments for %q: %q", remote, lines)
		}
		return probeResult{outcome: probeConnected, transport: "git", host: lines[1], port: lines[2]}
	case "ssh":
		return p.sshTarget(t, remote, lines[1:])
	}
	t.Fatalf("unexpected stand-in output for %q: %q", remote, data)
	return probeResult{}
}

// sshTarget reads ssh's arguments as ssh does and asks ssh (ssh -G) which
// host and port they name.
func (p *gitTargetProbe) sshTarget(t *testing.T, remote string, args []string) probeResult {
	t.Helper()

	sshPort := ""
	dest := ""
	for i := 0; i < len(args) && dest == ""; i++ {
		a := args[i]
		switch {
		case a == "-p" && i+1 < len(args):
			sshPort = args[i+1]
			i++
		case a == "-o" && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "-"):
			// Flags without an argument (-4, -6, -T, ...).
		default:
			dest = a
		}
	}
	if dest == "" {
		t.Fatalf("no ssh destination for %q in %q", remote, args)
	}

	gArgs := []string{"-G", "-F", os.DevNull}
	if sshPort != "" {
		gArgs = append(gArgs, "-p", sshPort)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", append(gArgs, "--", dest)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		t.Fatalf("ssh -G for %q did not finish: %v", remote, ctx.Err())
	}
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("ssh -G for %q: %v", remote, err)
		}
		return probeResult{outcome: probeSSHRefused, detail: strings.TrimSpace(stderr.String())}
	}
	r := probeResult{outcome: probeConnected, transport: "ssh"}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), " ")
		switch k {
		case "hostname":
			r.host = v
		case "port":
			r.port = v
		}
	}
	if r.host == "" || r.port == "" {
		t.Fatalf("ssh -G for %q named no host or port:\n%s", remote, out)
	}
	return r
}

// checkProbeControls runs one remote per transport that git certainly
// connects to, and fails the test unless the probe captures each, so a
// broken probe cannot pass as agreement.
func checkProbeControls(t *testing.T, probe *gitTargetProbe) {
	t.Helper()
	for _, c := range []struct{ remote, transport, host, port string }{
		{"ssh://git@allowed.example:2222/repo.git", "ssh", "allowed.example", "2222"},
		{"git@allowed.example:repo.git", "ssh", "allowed.example", "22"},
		{"git://1.1.1.1:9419/repo.git", "git", "1.1.1.1", "9419"},
	} {
		r := probe.target(t, c.remote)
		if r.outcome != probeConnected || r.transport != c.transport || r.host != c.host || r.port != c.port {
			t.Fatalf("probe control %q: got %+v, want %s %s port %s", c.remote, r, c.transport, c.host, c.port)
		}
	}
}

// gitRemoteCandidates are remotes whose host is easy to read two ways.
var gitRemoteCandidates = []string{
	// Plain forms.
	"ssh://git@allowed.example/repo.git",
	"ssh://git@allowed.example:2222/repo.git",
	"ssh://allowed.example/repo.git",
	"git+ssh://git@allowed.example/repo.git",
	"ssh+git://git@allowed.example/repo.git",
	"ssh://git@[2606:4700::1111]/repo.git",
	"ssh://git@[2606:4700::1111]:2222/repo.git",
	"git@allowed.example:repo.git",
	"allowed.example:repo.git",
	"[git@allowed.example:2222]:repo.git",
	"git@[2606:4700::1111]:repo.git",
	"git://1.1.1.1/repo.git",
	"git://1.1.1.1:9419/repo.git",
	"git://[2606:4700::1111]/repo.git",
	"git://[2606:4700::1111]:9419/repo.git",

	// Percent-encoding in the authority.
	"ssh://evil.test:2222%2F@allowed.example/repo",
	"ssh://git@evil.test%2F@allowed.example/repo",
	"ssh://evil.test%2f@allowed.example/repo",
	"ssh://evil.test%3A2222%2F@allowed.example/repo",
	"ssh://git%40evil.test@allowed.example/repo",
	"ssh://allowed%2Eexample/repo",
	"git://127.0.0.1:6379%2F@1.1.1.1/repo",
	"git://127.0.0.1%2F@1.1.1.1/repo",
	"git://127.0.0.1%252F@1.1.1.1/repo",
	"git://1.1.1.1%3A9419/repo",

	// Query and fragment markers in the authority.
	"ssh://allowed.example?@evil.test/repo.git",
	"ssh://allowed.example#@evil.test/repo.git",
	"ssh://git@allowed.example?@evil.test/repo.git",
	"git+ssh://allowed.example?@evil.test/repo.git",
	"git://1.1.1.1?@127.0.0.1/repo.git",
	"git://1.1.1.1#@127.0.0.1/repo.git",
	"ssh://allowed.example/repo.git?x@evil.test",

	// Brackets after an @, anywhere in the remote.
	"git@allowed.example:x@[evil.test]:repo",
	"allowed.example:@[evil.test]:repo",
	"git@allowed.example:repo@[evil.test]",
	"git@[allowed.example]:x@[evil.test]:y",
	"a@[allowed.example]:b@[evil.test]:c",
	"allowed.example:repo@[evil.test]:x",
	"x@allowed.example:y@[evil.test]:z/w",
	"ssh://allowed.example/x@[evil.test]/y",
	"ssh://git@allowed.example/x@[evil.test]:2222/y",
	"git://1.1.1.1/x@[127.0.0.1]/y",
	"git://1.1.1.1/x@[127.0.0.1]:6379/y",
	"[git@allowed.example]:repo",
	"[allowed.example]:repo",

	// Several @, odd ports and users.
	"a@b@allowed.example:repo",
	"ssh://a@b@allowed.example/repo",
	"ssh://allowed.example:/repo",
	"ssh://allowed.example:+22/repo",
	"ssh://allowed.example:022/repo",
	"git@allowed.example::repo",
	"allowed.example:22:repo",
	"git://user@1.1.1.1/repo.git",
	"git://1.1.1.1:/repo.git",
	"git://1.1.1.1:+9418/repo.git",
}

// TestValidateGitRemoteAgreesWithGit checks, for every remote the check
// accepts, that git connects to the host and port the check read. Remotes the
// check refuses need no agreement.
func TestValidateGitRemoteAgreesWithGit(t *testing.T) {
	probe := newGitTargetProbe(t)
	checkProbeControls(t, probe)

	for _, remote := range gitRemoteCandidates {
		t.Run(remote, func(t *testing.T) {
			v, err := ValidateGitRemote(context.Background(), remote, anySSH)
			if err != nil {
				return
			}
			r := probe.target(t, remote)
			if r.outcome != probeConnected {
				// git or ssh refuses it, so nothing connects anywhere.
				t.Logf("accepted, but git or ssh refuses it: %s", r.detail)
				return
			}
			wantTransport := map[GitRemoteTransport]string{GitTransportSSH: "ssh", GitTransportGit: "git"}[v.Transport]
			if r.transport != wantTransport || r.host != v.Host || r.port != v.Port {
				t.Errorf("checked %s %s port %s; git connects over %s to %s port %s",
					wantTransport, v.Host, v.Port, r.transport, r.host, r.port)
			}
		})
	}
}

// TestGitDaemonPinIsUsedByGit checks that git connects a git:// remote that
// names a host to the address the check resolved and pinned: the remote is
// checked by ValidateGitRemote, and its own result is given to git.
func TestGitDaemonPinIsUsedByGit(t *testing.T) {
	probe := newGitTargetProbe(t)
	checkProbeControls(t, probe)

	for _, tc := range []struct {
		remote, addr, wantPort string
	}{
		{"git://example.test/repo.git", "93.184.216.34", "9418"},
		{"git://example.test:9419/repo.git", "93.184.216.34", "9419"},
		{"git://example.test/repo.git", "2606:4700::1111", "9418"},
	} {
		t.Run(tc.remote+" "+tc.addr, func(t *testing.T) {
			orig := lookupRemoteHost
			lookupRemoteHost = func(_ context.Context, host string) ([]net.IPAddr, error) {
				if host != "example.test" {
					return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
				}
				return []net.IPAddr{{IP: net.ParseIP(tc.addr)}}, nil
			}
			t.Cleanup(func() { lookupRemoteHost = orig })

			v, err := ValidateGitRemote(context.Background(), tc.remote, GitRemotePolicy{})
			if err != nil {
				t.Fatalf("ValidateGitRemote(context.Background(), %q) = %v", tc.remote, err)
			}
			r := probe.target(t, tc.remote, GitEnv(v)...)
			if r.outcome != probeConnected {
				t.Fatalf("git did not connect: %s", r.detail)
			}
			if r.host != tc.addr || r.port != tc.wantPort {
				t.Errorf("git connects to %s port %s, want %s port %s", r.host, r.port, tc.addr, tc.wantPort)
			}
		})
	}

	// An IP literal is the address that was checked, so it needs no pin.
	v, err := ValidateGitRemote(context.Background(), "git://1.1.1.1/repo.git", GitRemotePolicy{})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Config) != 0 {
		t.Errorf("an IP literal got a pin: %v", v.Config)
	}
}
