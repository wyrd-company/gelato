package backend

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/config"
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
				` -o StrictHostKeyChecking=accept-new -o BatchMode=yes -i '/data/ssh/client_ed25519'`,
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
				` -o StrictHostKeyChecking=yes -o BatchMode=yes -i '/data/ssh/client_ed25519'`,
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
				` -o StrictHostKeyChecking=accept-new -o BatchMode=yes -i '/Users/me/Library/Application Support/gelato/ssh/client_ed25519'`,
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
				` -o StrictHostKeyChecking=accept-new -o BatchMode=yes -i '/it'\''s/$HOME/` + "`id`" + `/100%%/key'`,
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

	env, err := RemoteGitEnv(cfg)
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
