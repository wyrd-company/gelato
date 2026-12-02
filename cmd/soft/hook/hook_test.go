package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/hooks"
)

// helperExecutable returns the test binary, which runs as a custom hook
// through TestCustomHookHelperProcess.
func helperExecutable(t *testing.T) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Skip("test binary is not executable on this platform")
	}
	t.Setenv("GELATO_TEST_HOOK_HELPER", "1")
	return executable
}

func TestRunCustomHookPropagatesExitError(t *testing.T) {
	executable := helperExecutable(t)
	t.Setenv("GELATO_TEST_HOOK_HELPER_EXIT", "1")

	var stderr bytes.Buffer
	err := runCustomHook(
		context.Background(),
		executable,
		strings.NewReader("old new refs/heads/main\n"),
		io.Discard,
		&stderr,
		"-test.run=^TestCustomHookHelperProcess$",
	)
	if err == nil {
		t.Fatal("runCustomHook returned nil for a failing custom hook")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("runCustomHook error = %T %v, want exec.ExitError", err, err)
	}
	if !strings.Contains(stderr.String(), "hook helper: old new refs/heads/main") {
		t.Fatalf("custom hook output = %q, want the hook's stderr with its input", stderr.String())
	}
}

func TestRunCustomHookReturnsNilForPassingHook(t *testing.T) {
	executable := helperExecutable(t)
	t.Setenv("GELATO_TEST_HOOK_HELPER_EXIT", "0")

	err := runCustomHook(
		context.Background(),
		executable,
		strings.NewReader(""),
		io.Discard,
		io.Discard,
		"-test.run=^TestCustomHookHelperProcess$",
	)
	if err != nil {
		t.Fatalf("runCustomHook(passing) error = %v", err)
	}
}

func TestRunCustomHookIgnoresMissingDirectoryOrNonExecutableHook(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-hook")
	if err := runCustomHook(context.Background(), missing, nil, io.Discard, io.Discard); err != nil {
		t.Fatalf("runCustomHook(missing) error = %v", err)
	}

	dir := t.TempDir()
	if err := runCustomHook(context.Background(), dir, nil, io.Discard, io.Discard); err != nil {
		t.Fatalf("runCustomHook(directory) error = %v", err)
	}

	nonExecutable := filepath.Join(t.TempDir(), "non-executable-hook")
	if err := os.WriteFile(nonExecutable, []byte("#!/bin/sh\nexit 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runCustomHook(context.Background(), nonExecutable, nil, io.Discard, io.Discard); err != nil {
		t.Fatalf("runCustomHook(non-executable) error = %v", err)
	}
}

// TestCustomHookHelperProcess is the custom hook run by the tests above. It
// copies its input to stderr and exits with GELATO_TEST_HOOK_HELPER_EXIT.
func TestCustomHookHelperProcess(t *testing.T) {
	if os.Getenv("GELATO_TEST_HOOK_HELPER") != "1" {
		return
	}
	input, _ := io.ReadAll(os.Stdin)
	_, _ = os.Stderr.WriteString("hook helper: " + string(input))
	if os.Getenv("GELATO_TEST_HOOK_HELPER_EXIT") == "1" {
		os.Exit(1)
	}
	os.Exit(0)
}

// recordingHooks records the calls to Gelato's built-in hooks. The built-in
// update hook is where Gelato sends webhooks, publishes repository events and
// starts the remote push.
type recordingHooks struct {
	preReceive  [][]hooks.HookArg
	update      []hooks.HookArg
	postReceive [][]hooks.HookArg
	postUpdate  [][]string
}

func (r *recordingHooks) PreReceive(_ context.Context, _ io.Writer, _ io.Writer, _ string, args []hooks.HookArg) {
	r.preReceive = append(r.preReceive, args)
}

func (r *recordingHooks) Update(_ context.Context, _ io.Writer, _ io.Writer, _ string, arg hooks.HookArg) {
	r.update = append(r.update, arg)
}

func (r *recordingHooks) PostReceive(_ context.Context, _ io.Writer, _ io.Writer, _ string, args []hooks.HookArg) {
	r.postReceive = append(r.postReceive, args)
}

func (r *recordingHooks) PostUpdate(_ context.Context, _ io.Writer, _ io.Writer, _ string, args ...string) {
	r.postUpdate = append(r.postUpdate, args)
}

const (
	oldSha = "1111111111111111111111111111111111111111"
	newSha = "2222222222222222222222222222222222222222"
)

// hookCase is one run of runHook with a custom hook script.
type hookCase struct {
	builtin *recordingHooks
	path    string
	stdout  bytes.Buffer
	stderr  bytes.Buffer
	log     bytes.Buffer
}

// newHookCase writes script as the custom hook called name, or no custom
// hook when script is empty.
func newHookCase(t *testing.T, name, script string) *hookCase {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("custom hooks are shell scripts")
	}
	c := &hookCase{builtin: &recordingHooks{}, path: filepath.Join(t.TempDir(), "hooks", name)}
	if script != "" {
		if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(c.path, []byte(script), 0o755); err != nil { //nolint:gosec // The custom hook must be executable.
			t.Fatal(err)
		}
	}
	return c
}

func (c *hookCase) run(name string, stdin string, args ...string) error {
	return runHook(context.Background(), hookRun{
		hooks:          c.builtin,
		logger:         log.NewWithOptions(&c.log, log.Options{Formatter: log.JSONFormatter}),
		name:           name,
		repo:           "repo1",
		customHookPath: c.path,
		args:           args,
		stdin:          strings.NewReader(stdin),
		stdout:         &c.stdout,
		stderr:         &c.stderr,
	})
}

const (
	failingHook = "#!/bin/sh\necho \"policy: refused $*\" >&2\ncat >&2\nexit 1\n"
	passingHook = "#!/bin/sh\necho \"policy: accepted $*\" >&2\ncat >&2\nexit 0\n"
)

func TestRunHookUpdateDeclinedByCustomHookSkipsBuiltin(t *testing.T) {
	c := newHookCase(t, hooks.UpdateHook, failingHook)
	err := c.run(hooks.UpdateHook, "", "refs/heads/main", oldSha, newSha)
	if !errors.Is(err, ErrCustomHookFailed) {
		t.Fatalf("runHook error = %v, want ErrCustomHookFailed", err)
	}
	if len(c.builtin.update) != 0 {
		t.Fatalf("built-in update hook ran for a declined update: %v", c.builtin.update)
	}
	if !strings.Contains(c.stderr.String(), "policy: refused refs/heads/main "+oldSha+" "+newSha) {
		t.Fatalf("pusher output = %q, want the custom hook's output", c.stderr.String())
	}
}

func TestRunHookUpdateAllowedByCustomHookRunsBuiltin(t *testing.T) {
	for _, script := range []string{"", passingHook} {
		c := newHookCase(t, hooks.UpdateHook, script)
		if err := c.run(hooks.UpdateHook, "", "refs/heads/main", oldSha, newSha); err != nil {
			t.Fatalf("runHook error = %v", err)
		}
		want := []hooks.HookArg{{RefName: "refs/heads/main", OldSha: oldSha, NewSha: newSha}}
		if !reflect.DeepEqual(c.builtin.update, want) {
			t.Fatalf("built-in update calls = %v, want %v", c.builtin.update, want)
		}
	}
}

func TestRunHookPreReceiveDeclinedByCustomHookSkipsBuiltin(t *testing.T) {
	c := newHookCase(t, hooks.PreReceiveHook, failingHook)
	err := c.run(hooks.PreReceiveHook, oldSha+" "+newSha+" refs/heads/main\n")
	if !errors.Is(err, ErrCustomHookFailed) {
		t.Fatalf("runHook error = %v, want ErrCustomHookFailed", err)
	}
	if len(c.builtin.preReceive) != 0 {
		t.Fatalf("built-in pre-receive hook ran for a declined push: %v", c.builtin.preReceive)
	}
	if !strings.Contains(c.stderr.String(), oldSha+" "+newSha+" refs/heads/main") {
		t.Fatalf("pusher output = %q, want the custom hook's input echoed", c.stderr.String())
	}
}

func TestRunHookPreReceiveAllowedByCustomHookRunsBuiltin(t *testing.T) {
	c := newHookCase(t, hooks.PreReceiveHook, passingHook)
	if err := c.run(hooks.PreReceiveHook, oldSha+" "+newSha+" refs/heads/main\n"); err != nil {
		t.Fatalf("runHook error = %v", err)
	}
	want := [][]hooks.HookArg{{{RefName: "refs/heads/main", OldSha: oldSha, NewSha: newSha}}}
	if !reflect.DeepEqual(c.builtin.preReceive, want) {
		t.Fatalf("built-in pre-receive calls = %v, want %v", c.builtin.preReceive, want)
	}
}

// Post hooks run after Git has updated the refs, so they cannot decline the
// push. A failing custom post hook still runs the built-in hook, reports its
// output and returns a failure for Git to report.
func TestRunHookPostHooksReportCustomHookFailure(t *testing.T) {
	c := newHookCase(t, hooks.PostReceiveHook, failingHook)
	err := c.run(hooks.PostReceiveHook, oldSha+" "+newSha+" refs/heads/main\n")
	if !errors.Is(err, ErrCustomHookFailed) {
		t.Fatalf("post-receive error = %v, want ErrCustomHookFailed", err)
	}
	if len(c.builtin.postReceive) != 1 {
		t.Fatalf("built-in post-receive calls = %d, want 1", len(c.builtin.postReceive))
	}
	if !strings.Contains(c.stderr.String(), "policy: refused") {
		t.Fatalf("post-receive output = %q, want the custom hook's output", c.stderr.String())
	}

	c = newHookCase(t, hooks.PostUpdateHook, failingHook)
	err = c.run(hooks.PostUpdateHook, "", "refs/heads/main")
	if !errors.Is(err, ErrCustomHookFailed) {
		t.Fatalf("post-update error = %v, want ErrCustomHookFailed", err)
	}
	if !reflect.DeepEqual(c.builtin.postUpdate, [][]string{{"refs/heads/main"}}) {
		t.Fatalf("built-in post-update calls = %v, want one for refs/heads/main", c.builtin.postUpdate)
	}
	if !strings.Contains(c.stderr.String(), "policy: refused refs/heads/main") {
		t.Fatalf("post-update output = %q, want the custom hook's output", c.stderr.String())
	}
}

// A custom hook that cannot start declines the update with the fixed error.
// The pusher's output names no server path; the server log has the details.
func TestRunHookCustomHookThatCannotStart(t *testing.T) {
	c := newHookCase(t, hooks.UpdateHook, "#!/nonexistent/interpreter\n")
	err := c.run(hooks.UpdateHook, "", "refs/heads/main", oldSha, newSha)
	if !errors.Is(err, ErrCustomHookFailed) || err.Error() != "custom hook failed" {
		t.Fatalf("runHook error = %v, want %q", err, "custom hook failed")
	}
	if len(c.builtin.update) != 0 {
		t.Fatalf("built-in update hook ran for a declined update: %v", c.builtin.update)
	}
	dir := filepath.Dir(filepath.Dir(c.path))
	for _, out := range []string{c.stdout.String(), c.stderr.String()} {
		if strings.Contains(out, dir) {
			t.Fatalf("pusher output names the server path: %q", out)
		}
	}
	// The same server log entry names the hook's path and the error that
	// stopped it from starting.
	var found bool
	for _, line := range strings.Split(strings.TrimSpace(c.log.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("server log line %q: %v", line, err)
		}
		if entry["msg"] != "failed to run custom hook" {
			continue
		}
		found = true
		if entry["path"] != c.path {
			t.Fatalf("server log entry path = %v, want %q", entry["path"], c.path)
		}
		cause, _ := entry["err"].(string)
		if !strings.Contains(cause, syscall.ENOENT.Error()) {
			t.Fatalf("server log entry err = %q, want the error that stopped the hook (%q)", cause, syscall.ENOENT.Error())
		}
	}
	if !found {
		t.Fatalf("server log = %q, want a custom hook failure entry", c.log.String())
	}
}
