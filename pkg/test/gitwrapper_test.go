package test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRecordGitWithShimOnPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the git stand-in is a shell script")
	}
	// Register restoration, then remove the variable so the shell cannot
	// inherit its export status.
	t.Setenv("WYRD_REAL_GIT", "")
	if err := os.Unsetenv("WYRD_REAL_GIT"); err != nil {
		t.Fatal(err)
	}
	want := realGit(t)

	shimDir := t.TempDir()
	shim := `#!/bin/sh
depth=${GELATO_TEST_GIT_SHIM_DEPTH:-0}
if [ "$depth" -ge 3 ]; then
  echo "git shim depth limit reached" >&2
  exit 1
fi
export GELATO_TEST_GIT_SHIM_DEPTH=$((depth + 1))
IFS=:
for dir in $PATH; do
  candidate=$dir/git
  if [ "$candidate" != "$0" ] && [ -x "$candidate" ] && [ -f "$candidate" ]; then
    exec "$candidate" "$@"
  fi
done
exit 127
`
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0o755); err != nil { //nolint:gosec
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GELATO_TEST_GIT_SHIM_DEPTH", "0")
	if got := realGit(t); got != want {
		t.Errorf("real git with shim on PATH = %q, want %q", got, want)
	}

	RecordGit(t, "push")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// A shell alias lets real Git report the environment it inherited.
	cmd := exec.CommandContext(ctx, "git", "-c", `alias.print-real-git=!printf '%s\n' "$WYRD_REAL_GIT"`, "print-real-git")
	cmd.Dir = shimDir
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("passing through the git stand-in: %v\n%s", err, out)
	}
	if got := strings.TrimSuffix(string(out), "\n"); got != want {
		t.Errorf("exported WYRD_REAL_GIT = %q, want %q", got, want)
	}
}

func TestWriteGitWrapperUsesOverride(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the git stand-in is a shell script")
	}
	git := realGit(t)
	override := filepath.Join(t.TempDir(), "git copy's link")
	if err := os.Symlink(git, override); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WYRD_REAL_GIT", override)

	bin := t.TempDir()
	WriteGitWrapper(t, bin, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "git"), "-c", `alias.print-real-git=!printf '%s\n' "$WYRD_REAL_GIT"`, "print-real-git") //nolint:gosec
	cmd.Dir = bin
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running the git stand-in with WYRD_REAL_GIT: %v\n%s", err, out)
	}
	if got := strings.TrimSuffix(string(out), "\n"); got != override {
		t.Errorf("exported WYRD_REAL_GIT = %q, want %q", got, override)
	}
}
