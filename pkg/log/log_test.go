package log

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/config"
)

func TestGoodNewLogger(t *testing.T) {
	for _, c := range []*config.Config{
		config.DefaultConfig(),
		{},
		{Log: config.LogConfig{Path: filepath.Join(t.TempDir(), "logfile.txt")}},
	} {
		_, f, err := NewLogger(c)
		if err != nil {
			t.Errorf("expected nil got %v", err)
		}
		if f != nil {
			if err := f.Close(); err != nil {
				t.Errorf("failed to close logger: %v", err)
			}
		}
	}
}

func TestNewLoggerCreatesMissingDir(t *testing.T) {
	t.Parallel()

	logPath := filepath.Join(t.TempDir(), "nested", "log", "gelato.log")
	logger, f, err := NewLogger(&config.Config{
		Log: config.LogConfig{Path: logPath},
	})
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if logger == nil {
		t.Fatal("expected non-nil logger")
	}
	if f == nil {
		t.Fatal("expected non-nil file")
	}

	logger.Info("log folder created")
	if err := f.Close(); err != nil {
		t.Fatalf("failed to close log file: %v", err)
	}

	info, err := os.Stat(filepath.Dir(logPath))
	if err != nil {
		t.Fatalf("expected log directory to exist: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("expected %s to be a directory", filepath.Dir(logPath))
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("failed to read log file: %v", err)
	}
	if !strings.Contains(string(data), "log folder created") {
		t.Fatalf("expected log file to contain entry, got %q", string(data))
	}
}

func TestNewLoggerErrorWhenParentIsFile(t *testing.T) {
	t.Parallel()

	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("blocker"), 0o600); err != nil {
		t.Fatalf("failed to write blocker file: %v", err)
	}

	logger, f, err := NewLogger(&config.Config{
		Log: config.LogConfig{Path: filepath.Join(blocker, "gelato.log")},
	})
	if err == nil {
		if f != nil {
			_ = f.Close()
		}
		t.Fatal("expected error when log parent path is a file, got nil")
	}
	if logger != nil {
		t.Fatalf("expected nil logger on error, got %v", logger)
	}
	if f != nil {
		_ = f.Close()
		t.Fatal("expected nil file on error")
	}
	if !strings.Contains(err.Error(), blocker) {
		t.Fatalf("expected error to name path %q, got %q", blocker, err.Error())
	}
}

func TestBadNewLogger(t *testing.T) {
	for _, c := range []*config.Config{
		nil,
		{Log: config.LogConfig{Path: "\x00"}},
	} {
		_, f, err := NewLogger(c)
		if err == nil {
			t.Errorf("expected error got nil")
		}
		if f != nil {
			if err := f.Close(); err != nil {
				t.Errorf("failed to close logger: %v", err)
			}
		}
	}
}
