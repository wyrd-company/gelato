package ssrf

import (
	"bufio"
	"context"
	"net/netip"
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

// target returns the transport ("ssh" or "git"), host and port git would
// connect to for remote, or ok false if git connects nowhere. For ssh, the
// host and port are what ssh itself reads from the arguments git gives it
// (ssh -G).
func (p *gitTargetProbe) target(t *testing.T, remote string, env ...string) (transport, host, port string, ok bool) {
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
	_ = cmd.Run()

	data, err := os.ReadFile(out)
	if err != nil {
		return "", "", "", false
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	switch lines[0] {
	case "proxy":
		if len(lines) < 3 {
			t.Fatalf("proxy arguments for %q: %q", remote, lines)
		}
		return "git", lines[1], lines[2], true
	case "ssh":
		return p.sshTarget(t, remote, lines[1:])
	}
	t.Fatalf("unexpected stand-in output for %q: %q", remote, data)
	return "", "", "", false
}

// sshTarget reads ssh's arguments as ssh does and asks ssh (ssh -G) which
// host and port they name.
func (p *gitTargetProbe) sshTarget(t *testing.T, remote string, args []string) (transport, host, port string, ok bool) {
	t.Helper()

	sshPort := ""
	dest := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-p" && i+1 < len(args):
			sshPort = args[i+1]
			i++
		case a == "-o" && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "-") && dest == "":
			// Flags without an argument (-4, -6, -T, ...).
		default:
			dest = a
		}
		if dest != "" {
			break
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
	out, err := exec.CommandContext(ctx, "ssh", append(gArgs, "--", dest)...).Output()
	if err != nil {
		// ssh refuses the destination, so it connects nowhere.
		return "", "", "", false
	}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), " ")
		switch k {
		case "hostname":
			host = v
		case "port":
			port = v
		}
	}
	return "ssh", host, port, true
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

	for _, remote := range gitRemoteCandidates {
		t.Run(remote, func(t *testing.T) {
			v, err := ValidateGitRemote(remote, anySSH)
			if err != nil {
				return
			}
			transport, host, port, ok := probe.target(t, remote)
			if !ok {
				return
			}
			wantTransport := map[GitRemoteTransport]string{GitTransportSSH: "ssh", GitTransportGit: "git"}[v.Transport]
			if transport != wantTransport || host != v.Host || port != v.Port {
				t.Errorf("checked %s %s port %s; git connects over %s to %s port %s",
					wantTransport, v.Host, v.Port, transport, host, port)
			}
		})
	}
}

// TestGitDaemonPinIsUsedByGit checks that git connects a git:// remote that
// names a host to the address the check pinned, not to an address of its
// own lookup.
func TestGitDaemonPinIsUsedByGit(t *testing.T) {
	probe := newGitTargetProbe(t)

	for _, tc := range []struct {
		remote, host, port, addr, wantHost, wantPort string
	}{
		{"git://example.test/repo.git", "example.test", "9418", "93.184.216.34", "93.184.216.34", "9418"},
		{"git://example.test:9419/repo.git", "example.test", "9419", "93.184.216.34", "93.184.216.34", "9419"},
		{"git://example.test/repo.git", "example.test", "9418", "2606:4700::1111", "2606:4700::1111", "9418"},
	} {
		t.Run(tc.remote+" "+tc.addr, func(t *testing.T) {
			pin := gitDaemonPin(tc.remote, tc.host, tc.port, netip.MustParseAddr(tc.addr))
			if len(pin) != 1 {
				t.Fatalf("gitDaemonPin() = %v, want one entry", pin)
			}
			env := GitEnv(ValidatedGitRemote{Transport: GitTransportGit, Config: pin})
			_, host, port, ok := probe.target(t, tc.remote, env...)
			if !ok {
				t.Fatal("git did not connect")
			}
			if host != tc.wantHost || port != tc.wantPort {
				t.Errorf("git connects to %s port %s, want %s port %s", host, port, tc.wantHost, tc.wantPort)
			}
		})
	}

	if pin := gitDaemonPin("git://1.1.1.1/repo.git", "1.1.1.1", "9418", netip.MustParseAddr("1.1.1.1")); len(pin) != 0 {
		t.Errorf("an IP literal got a pin: %v", pin)
	}
}
