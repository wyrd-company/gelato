package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
//
// For http remotes it also checks that git, run in dir (the repository the
// command runs in, or a directory outside any repository), will not follow
// HTTP redirects for them: see checkRedirectsOff.
func RemoteGitEnv(ctx context.Context, cfg *config.Config, dir string, remotes ...ssrf.ValidatedGitRemote) ([]string, error) {
	if err := os.MkdirAll(filepath.Dir(knownHostsPath(cfg)), 0o700); err != nil {
		return nil, err
	}
	env := append(ssrf.GitEnv(remotes...), gitSSHCommandEnv(cfg))
	if err := checkHTTPSettings(ctx, dir, env, remotes); err != nil {
		return nil, err
	}
	return env, nil
}

// errRedirectsAllowed is returned when git's configuration could follow HTTP
// redirects for a checked remote.
var errRedirectsAllowed = errors.New("git configuration may follow HTTP redirects: an http.<url>.followRedirects setting other than false is configured")

// errResolveConfigured is returned when git's configuration sets
// http.curloptResolve, which would take the place of a checked address.
var errResolveConfigured = errors.New("git configuration sets http.curloptResolve or http.<url>.curloptResolve, which the address check sets itself")

// checkHTTPSettings makes sure that, for the http remotes, git connects to
// the pinned addresses and does not follow HTTP redirects.
//
// The environment pins each checked address with a plain
// http.curloptResolve, but git prefers an http.<url>.curloptResolve setting
// whose URL matches a request, and an empty value clears the addresses
// before it. So while git's own configuration, as read in dir, sets
// http.curloptResolve or any http.<url>.curloptResolve, http remotes are
// refused, and the environment's pins are the only ones git uses.
//
// The environment also sets the plain http.followRedirects to false, which
// git likewise ranks below an http.<url>.followRedirects setting. So while
// git's configuration sets any http.<url>.followRedirects to something other
// than false, http remotes are refused. Then each remote's effective
// setting, as git config --get-urlmatch works it out for the requests of a
// fetch or push, must be false.
func checkHTTPSettings(ctx context.Context, dir string, env []string, remotes []ssrf.ValidatedGitRemote) error {
	var urls []string
	for _, r := range remotes {
		if r.Transport == ssrf.GitTransportHTTP {
			urls = append(urls, r.URL, r.URL+"/info/refs", r.URL+"/git-upload-pack", r.URL+"/git-receive-pack")
		}
	}
	if len(urls) == 0 {
		return nil
	}

	settings, err := gitConfigEntries(ctx, dir, `^http\.(.+\.)?(followredirects|curloptresolve)$`)
	if err != nil {
		return fmt.Errorf("reading http settings: %w", err)
	}
	for _, entry := range settings {
		key, value, _ := strings.Cut(entry, "\n")
		switch {
		case strings.HasSuffix(key, ".curloptresolve"):
			return errResolveConfigured
		case key != "http.followredirects" && !strings.EqualFold(strings.TrimSpace(value), "false"):
			return errRedirectsAllowed
		}
	}

	for _, u := range urls {
		cmd := exec.CommandContext(ctx, "git", "config", "--get-urlmatch", "http.followRedirects", u)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != "false" {
			return errRedirectsAllowed
		}
	}
	return nil
}

// gitConfigEntries returns the entries of git's configuration, as git run
// in dir reads it with its includes and the server's environment, whose
// keys match pattern, each as "<key>\n<value>", or "<key>" for a key
// written with no value. Keys are lower case but for any URL in them.
func gitConfigEntries(ctx context.Context, dir, pattern string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "config", "--includes", "-z", "--get-regexp", pattern)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		// Exit status 1 with no output: nothing matches.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(out) == 0 {
			return nil, nil
		}
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"), nil
}

// knownHostsPath is the server's own known_hosts file for its ssh client.
func knownHostsPath(cfg *config.Config) string {
	return filepath.Join(cfg.DataPath, "ssh", "known_hosts")
}

// gitSSHCommandEnv is the GIT_SSH_COMMAND entry for the server's ssh client:
// its own known_hosts file under the data path as the only file of trusted
// host keys (the system-wide files are not read), the configured host key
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
		" -o GlobalKnownHostsFile=/dev/null" +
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
