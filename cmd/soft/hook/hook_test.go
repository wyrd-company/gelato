package hook

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
