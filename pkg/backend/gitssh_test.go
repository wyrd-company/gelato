package backend

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/test"
)

func TestGitSSHCommandEnv(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		want string
	}{
		{
			name: "accept-new",
			cfg: config.Config{
				DataPath: "/data",
				SSH: config.SSHConfig{
					ClientKeyPath:               "/data/ssh/client_ed25519",
					ClientStrictHostKeyChecking: config.StrictHostKeyCheckingAcceptNew,
				},
			},
			want: `GIT_SSH_COMMAND=ssh -o 'UserKnownHostsFile="/data/ssh/known_hosts"'` +
				` -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=accept-new -o BatchMode=yes -i '/data/ssh/client_ed25519'`,
		},
		{
			name: "yes",
			cfg: config.Config{
				DataPath: "/data",
				SSH: config.SSHConfig{
					ClientKeyPath:               "/data/ssh/client_ed25519",
					ClientStrictHostKeyChecking: config.StrictHostKeyCheckingYes,
				},
			},
			want: `GIT_SSH_COMMAND=ssh -o 'UserKnownHostsFile="/data/ssh/known_hosts"'` +
				` -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o BatchMode=yes -i '/data/ssh/client_ed25519'`,
		},
		{
			// ssh splits option values on whitespace whatever the shell
			// quoting, so the path inside the option is double-quoted.
			name: "space in data path",
			cfg: config.Config{
				DataPath: "/Users/me/Library/Application Support/gelato",
				SSH: config.SSHConfig{
					ClientKeyPath:               "/Users/me/Library/Application Support/gelato/ssh/client_ed25519",
					ClientStrictHostKeyChecking: config.StrictHostKeyCheckingAcceptNew,
				},
			},
			want: `GIT_SSH_COMMAND=ssh -o 'UserKnownHostsFile="/Users/me/Library/Application Support/gelato/ssh/known_hosts"'` +
				` -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=accept-new -o BatchMode=yes -i '/Users/me/Library/Application Support/gelato/ssh/client_ed25519'`,
		},
		{
			// $ and backticks stay literal in the shell, ' survives the
			// single quotes, and % (ssh's token escape) is doubled.
			name: "shell and ssh metacharacters",
			cfg: config.Config{
				DataPath: "/it's/$HOME/`id`/100%",
				SSH: config.SSHConfig{
					ClientKeyPath:               "/it's/$HOME/`id`/100%/key",
					ClientStrictHostKeyChecking: config.StrictHostKeyCheckingAcceptNew,
				},
			},
			want: `GIT_SSH_COMMAND=ssh -o 'UserKnownHostsFile="/it'\''s/$HOME/` + "`id`" + `/100%%/ssh/known_hosts"'` +
				` -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=accept-new -o BatchMode=yes -i '/it'\''s/$HOME/` + "`id`" + `/100%%/key'`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// known_hosts is joined with the platform separator; the key
			// path is used as configured.
			want := tt.want
			if filepath.Separator != '/' {
				const prefix, suffix = `UserKnownHostsFile="`, `"'`
				i := strings.Index(want, prefix) + len(prefix)
				j := i + strings.Index(want[i:], suffix)
				want = want[:i] + filepath.FromSlash(want[i:j]) + want[j:]
			}
			if got := gitSSHCommandEnv(&tt.cfg); got != want {
				t.Errorf("gitSSHCommandEnv() =\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// TestRemoteGitEnv checks that the environment for a git command reaching a
// remote carries the ssh command and that the known_hosts directory exists
// for ssh to record host keys in.
func TestRemoteGitEnv(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataPath = filepath.Join(t.TempDir(), "data")
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}

	env, err := RemoteGitEnv(context.Background(), cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(cfg.DataPath, "ssh", "known_hosts")
	if !slices.ContainsFunc(env, func(e string) bool {
		return strings.HasPrefix(e, "GIT_SSH_COMMAND=ssh ") &&
			strings.Contains(e, `UserKnownHostsFile="`+knownHosts+`"`) &&
			strings.Contains(e, "-i '"+cfg.SSH.ClientKeyPath+"'") &&
			strings.Contains(e, "StrictHostKeyChecking=accept-new") &&
			strings.Contains(e, "BatchMode=yes")
	}) {
		t.Errorf("RemoteGitEnv() lacks the ssh command: %v", env)
	}
	if fi, err := os.Stat(filepath.Dir(knownHosts)); err != nil || !fi.IsDir() {
		t.Errorf("known_hosts directory after RemoteGitEnv(): %v", err)
	}
}

// effectiveRedirects asks git, run in dir with env, for the
// http.followRedirects that applies to url.
func effectiveRedirects(t *testing.T, dir string, env []string, url string) string {
	t.Helper()
	return effectiveSetting(t, dir, env, "http.followRedirects", url)
}

// effectiveSetting asks git, run in dir with env, for the value of key that
// applies to url.
func effectiveSetting(t *testing.T, dir string, env []string, key, url string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", "config", "--get-urlmatch", key, url)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

// TestRemoteGitEnvKeepsRedirectsOff checks that git does not follow HTTP
// redirects for a checked http remote: the environment overrides a plain
// http.followRedirects setting, and an http remote is refused while git's
// configuration holds an http.<url>.followRedirects setting other than
// false, which git would prefer for a matching URL.
func TestRemoteGitEnvKeepsRedirectsOff(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	cfg := config.DefaultConfig()
	cfg.DataPath = filepath.Join(t.TempDir(), "data")
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	remote, err := ssrf.ValidateGitRemote(context.Background(), "https://1.1.1.1/x.git", ssrf.GitRemotePolicy{})
	if err != nil {
		t.Fatal(err)
	}
	request := remote.URL + "/info/refs"

	repo := filepath.Join(t.TempDir(), "repo.git")
	test.RunGit(t, filepath.Dir(repo), "init", "--bare", repo)
	test.RunGit(t, repo, "config", "http.followRedirects", "true")

	// A plain setting in the repository is overridden.
	env, err := RemoteGitEnv(context.Background(), cfg, repo, remote)
	if err != nil {
		t.Fatalf("RemoteGitEnv() with a plain setting: %v", err)
	}
	if got := effectiveRedirects(t, repo, env, request); got != "false" {
		t.Errorf("effective http.followRedirects = %q, want false", got)
	}

	// A URL-specific setting beside it is what git would use for the remote.
	for _, key := range []string{
		"http.https://1.1.1.1/.followRedirects",
		"http.https://1.1.1.1/x.git/info.followRedirects",
		"http.https://*.example.com/.followRedirects",
	} {
		test.RunGit(t, repo, "config", key, "initial")
		if key == "http.https://1.1.1.1/.followRedirects" {
			if got := effectiveRedirects(t, repo, ssrf.GitEnv(remote), request); got != "initial" {
				t.Fatalf("effective http.followRedirects with %s = %q, want initial (the setting git would use)", key, got)
			}
		}
		if _, err := RemoteGitEnv(context.Background(), cfg, repo, remote); !errors.Is(err, errRedirectsAllowed) {
			t.Errorf("RemoteGitEnv() with %s = initial: %v, want %v", key, err, errRedirectsAllowed)
		}
		test.RunGit(t, repo, "config", "--unset", key)
	}

	// One set to false is no obstacle.
	test.RunGit(t, repo, "config", "http.https://1.1.1.1/.followRedirects", "false")
	if _, err := RemoteGitEnv(context.Background(), cfg, repo, remote); err != nil {
		t.Errorf("RemoteGitEnv() with a URL-specific false: %v", err)
	}
}

// TestRemoteGitEnvKeepsThePinnedAddress checks that git connects a checked
// http remote that names a host to the checked address. With no
// http.curloptResolve setting in git's configuration, the environment's pin
// is the one git uses for the remote. While git's configuration sets
// http.curloptResolve for the remote's URL, which git would use in place of
// the pin, or a plain or empty http.curloptResolve, the remote is refused.
func TestRemoteGitEnvKeepsThePinnedAddress(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Cleanup(ssrf.SetLookupHostForTesting(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
	}))

	cfg := config.DefaultConfig()
	cfg.DataPath = filepath.Join(t.TempDir(), "data")
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	remote, err := ssrf.ValidateGitRemote(context.Background(), "https://pinned.example/x.git", ssrf.GitRemotePolicy{})
	if err != nil {
		t.Fatal(err)
	}
	const pin = "pinned.example:443:1.1.1.1"
	request := remote.URL + "/info/refs"

	repo := filepath.Join(t.TempDir(), "repo.git")
	test.RunGit(t, filepath.Dir(repo), "init", "--bare", repo)

	env, err := RemoteGitEnv(context.Background(), cfg, repo, remote)
	if err != nil {
		t.Fatalf("RemoteGitEnv() with no http.curloptResolve setting: %v", err)
	}
	if got := effectiveSetting(t, repo, env, "http.curloptResolve", request); got != pin {
		t.Errorf("effective http.curloptResolve = %q, want the pin %q", got, pin)
	}

	for _, setting := range [][2]string{
		{"http.https://pinned.example/.curloptResolve", "pinned.example:443:10.0.0.1"},
		{"http.https://pinned.example/x.git.curloptResolve", "pinned.example:443:10.0.0.1"},
		{"http.https://*.example/.curloptResolve", "pinned.example:443:10.0.0.1"},
		{"http.curloptResolve", "pinned.example:443:10.0.0.1"},
		{"http.https://pinned.example/.curloptResolve", ""},
	} {
		test.RunGit(t, repo, "config", setting[0], setting[1])
		if setting == [2]string{"http.https://pinned.example/.curloptResolve", "pinned.example:443:10.0.0.1"} {
			if got := effectiveSetting(t, repo, ssrf.GitEnv(remote), "http.curloptResolve", request); got == pin {
				t.Fatalf("effective http.curloptResolve with %s set = the pin, want the URL's setting (the one git would use)", setting[0])
			}
		}
		if _, err := RemoteGitEnv(context.Background(), cfg, repo, remote); !errors.Is(err, errResolveConfigured) {
			t.Errorf("RemoteGitEnv() with %s = %q: %v, want %v", setting[0], setting[1], err, errResolveConfigured)
		}
		test.RunGit(t, repo, "config", "--unset-all", setting[0])
	}
}

// TestGitSSHCommandTrustsOnlyGelatoKnownHosts runs the ssh command git is
// given, through the shell as git runs it, with -G, and checks that ssh reads
// trusted host keys only from Gelato's own known_hosts file, with the
// configured checking.
func TestGitSSHCommandTrustsOnlyGelatoKnownHosts(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client not available")
	}

	for _, mode := range []string{config.StrictHostKeyCheckingYes, config.StrictHostKeyCheckingAcceptNew} {
		t.Run(mode, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.DataPath = filepath.Join(t.TempDir(), "data path")
			cfg.SSH.ClientStrictHostKeyChecking = mode
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			command := strings.TrimPrefix(gitSSHCommandEnv(cfg), "GIT_SSH_COMMAND=")
			out, err := exec.CommandContext(context.Background(), "sh", "-c", command+" -G example.test").Output() //nolint:gosec
			if err != nil {
				t.Fatalf("ssh -G: %v", err)
			}
			got := map[string]string{}
			for _, line := range strings.Split(string(out), "\n") {
				if k, v, ok := strings.Cut(line, " "); ok {
					got[k] = v
				}
			}
			want := map[string]string{
				"userknownhostsfile":   filepath.Join(cfg.DataPath, "ssh", "known_hosts"),
				"globalknownhostsfile": "/dev/null",
				"stricthostkeychecking": map[string]string{
					config.StrictHostKeyCheckingYes:       "true",
					config.StrictHostKeyCheckingAcceptNew: "accept-new",
				}[mode],
				"batchmode": "yes",
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("ssh -G %s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}
