package backend

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/ssrf"
)

// RemoteGitEnv returns the environment for a git command that reaches the
// given checked remotes: an import, a mirror sync or a remote push. It holds
// the settings the remotes' checks depend on (see ssrf.GitEnv) and the
// server's ssh client command. Every such command must run with it.
//
// It creates the directory that holds the ssh client's known_hosts file, so
// that ssh can record a host key on first contact.
func RemoteGitEnv(cfg *config.Config, remotes ...ssrf.ValidatedGitRemote) ([]string, error) {
	if err := os.MkdirAll(filepath.Dir(knownHostsPath(cfg)), 0o700); err != nil {
		return nil, err
	}
	return append(ssrf.GitEnv(remotes...), gitSSHCommandEnv(cfg)), nil
}

// knownHostsPath is the server's own known_hosts file for its ssh client.
func knownHostsPath(cfg *config.Config) string {
	return filepath.Join(cfg.DataPath, "ssh", "known_hosts")
}

// gitSSHCommandEnv is the GIT_SSH_COMMAND entry for the server's ssh client:
// its own known_hosts file under the data path, the configured host key
// policy, no prompts, and the client key.
func gitSSHCommandEnv(cfg *config.Config) string {
	// ssh splits an option value on whitespace even when the shell passed it
	// as one argument, but honours double quotes inside the value. Config
	// validation keeps double quotes and line breaks out of the data path,
	// since nothing escapes them inside ssh's quotes.
	knownHostsOpt := `UserKnownHostsFile="` + sshEscape(knownHostsPath(cfg)) + `"`

	// git runs the command through the shell, so each argument is
	// single-quoted.
	return "GIT_SSH_COMMAND=ssh" +
		" -o " + shellQuote(knownHostsOpt) +
		" -o StrictHostKeyChecking=" + cfg.SSH.ClientStrictHostKeyChecking +
		" -o BatchMode=yes" +
		" -i " + shellQuote(sshEscape(cfg.SSH.ClientKeyPath))
}

// sshEscape doubles % so that ssh's token expansion (%d, %u, ...) leaves a
// path alone. ssh expands tokens in files given with -i too.
func sshEscape(path string) string {
	return strings.ReplaceAll(path, "%", "%%")
}

// shellQuote wraps s in single quotes so the shell takes it literally.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
