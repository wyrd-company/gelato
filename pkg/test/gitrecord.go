package test

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// GitCall is a git command that a RecordGit stand-in recorded: the
// directory it ran in, its arguments, and the configuration given to it in
// GIT_CONFIG_COUNT, GIT_CONFIG_KEY_<n> and GIT_CONFIG_VALUE_<n>, in order.
type GitCall struct {
	Dir    string
	Args   []string
	Config [][2]string
}

// Has reports whether the call was given the configuration entry key=value.
func (c GitCall) Has(key, value string) bool {
	for _, kv := range c.Config {
		if kv[0] == key && kv[1] == value {
			return true
		}
	}
	return false
}

// RecordGit puts a stand-in for git in front of the real one on PATH for the
// rest of the test. A git command whose subcommand is one of subcommands is
// recorded and fails without running, so nothing reaches a remote; any other
// command runs the real git. "remote update" counts as the subcommand
// "remote-update". It returns a function that returns the commands recorded
// so far.
func RecordGit(t testing.TB, subcommands ...string) func() []GitCall {
	t.Helper()
	return RecordGitWithStatus(t, 1, subcommands...)
}

// RecordGitWithStatus is RecordGit with the recorded commands exiting with
// status, and printing nothing, instead of failing.
func RecordGitWithStatus(t testing.TB, status int, subcommands ...string) func() []GitCall {
	t.Helper()
	return RecordGitAnswering(t, status, "", subcommands...)
}

// RecordGitAnswering is RecordGit with the recorded commands printing output
// and exiting with status instead of failing.
func RecordGitAnswering(t testing.TB, status int, output string, subcommands ...string) func() []GitCall {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("the git stand-in is a shell script")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	bin, calls := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
sub=
next=
skip=
for a in "$@"; do
  if [ -n "$sub" ]; then next=$a; break; fi
  if [ -n "$skip" ]; then skip=; continue; fi
  case "$a" in
    -c|-C|--git-dir|--work-tree|--namespace|--exec-path|--config-env) skip=1 ;;
    -*) ;;
    *) sub=$a ;;
  esac
done
if [ "$sub" = remote ] && [ "$next" = update ]; then sub=remote-update; fi
case ' ` + strings.Join(subcommands, " ") + ` ' in
*" $sub "*)
  f=$(mktemp '` + calls + `/call-XXXXXX')
  { printf 'dir %s\n' "$(pwd -P)"; for a in "$@"; do printf 'arg %s\n' "$a"; done; env | grep '^GIT_CONFIG_'; } > "$f"
  echo "git $sub: recorded, not run" >&2
  cat '` + filepath.Join(bin, "output") + `'
  exit ` + strconv.Itoa(status) + ` ;;
esac
exec '` + realGit + `' "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil { //nolint:gosec
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "output"), []byte(output), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	return func() []GitCall {
		t.Helper()
		files, err := filepath.Glob(filepath.Join(calls, "call-*"))
		if err != nil {
			t.Fatal(err)
		}
		var recorded []GitCall
		for _, name := range files {
			recorded = append(recorded, readGitCall(t, name))
		}
		return recorded
	}
}

// readGitCall reads a call the RecordGit stand-in wrote.
func readGitCall(t testing.TB, name string) GitCall {
	t.Helper()

	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck

	var call GitCall
	env := map[string]string{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if dir, ok := strings.CutPrefix(line, "dir "); ok {
			call.Dir = dir
		} else if arg, ok := strings.CutPrefix(line, "arg "); ok {
			call.Args = append(call.Args, arg)
		} else if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(env["GIT_CONFIG_COUNT"])
	for i := range n {
		call.Config = append(call.Config, [2]string{env["GIT_CONFIG_KEY_"+strconv.Itoa(i)], env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)]})
	}
	return call
}
