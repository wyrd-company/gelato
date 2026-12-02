package test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitEnv is the environment for test git commands: no user or system
// configuration, and a fixed author.
func gitEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Source", "GIT_AUTHOR_EMAIL=source@example.com",
		"GIT_COMMITTER_NAME=Source", "GIT_COMMITTER_EMAIL=source@example.com",
	)
}

// RunGit runs git with args in dir and returns its standard output, failing
// the test if git fails.
func RunGit(t testing.TB, dir string, args ...string) string {
	t.Helper()

	cmd := exec.Command("git", args...) //nolint:noctx
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		if exitErr, ok := err.(*exec.ExitError); ok { //nolint:errorlint
			stderr = string(exitErr.Stderr)
		}
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr)
	}
	return string(out)
}

// CommitToBareRepository adds a commit that writes content to file on the
// main branch of the bare repository at path, creating the repository if it
// does not exist, and returns the new commit's hash.
func CommitToBareRepository(t testing.TB, path, file, content string) string {
	t.Helper()
	return CommitFilesToBareRepository(t, path, map[string]string{file: content})
}

// CommitFilesToBareRepository adds one commit that writes each file's
// content on the main branch of the bare repository at path, creating the
// repository if it does not exist, and returns the new commit's hash.
func CommitFilesToBareRepository(t testing.TB, path string, files map[string]string) string {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		RunGit(t, filepath.Dir(path), "init", "--bare", "-b", "main", path)
	}

	work := t.TempDir()
	RunGit(t, work, "init", "-b", "main")
	if strings.TrimSpace(RunGit(t, work, "ls-remote", path, "refs/heads/main")) != "" {
		RunGit(t, work, "fetch", path, "refs/heads/main")
		RunGit(t, work, "reset", "--hard", "FETCH_HEAD")
	}
	for file, content := range files {
		if err := os.WriteFile(filepath.Join(work, file), []byte(content), 0o644); err != nil { //nolint:gosec
			t.Fatal(err)
		}
		RunGit(t, work, "add", file)
	}
	RunGit(t, work, "commit", "-m", fmt.Sprintf("write %d files", len(files)))
	RunGit(t, work, "push", path, "HEAD:refs/heads/main")
	return strings.TrimSpace(RunGit(t, work, "rev-parse", "HEAD"))
}
