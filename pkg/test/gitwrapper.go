package test

import (
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"io"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// WriteGitWrapper writes dir/git with the given shell body. Commands the
// body leaves unhandled run the real git with their original arguments.
func WriteGitWrapper(t testing.TB, dir, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the git stand-in is a shell script")
	}
	git := realGit(t)
	quotedGit := "'" + strings.ReplaceAll(git, "'", "'\"'\"'") + "'"
	script := "#!/bin/sh\nexport WYRD_REAL_GIT=" + quotedGit + "\n" +
		body + "\nexec \"$WYRD_REAL_GIT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil { //nolint:gosec
		t.Fatal(err)
	}
}

func realGit(t testing.TB) string {
	t.Helper()
	if override := os.Getenv("WYRD_REAL_GIT"); override != "" {
		path, err := filepath.Abs(override)
		if err != nil || !isGitBinary(path) {
			t.Fatalf("WYRD_REAL_GIT=%q must point to an executable Git binary", override)
		}
		return path
	}

	// Inspect the candidates without running them. A shim can dispatch right
	// back to a stand-in on PATH, even for a probe such as git --exec-path.
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(dir) {
			path := filepath.Join(dir, "git")
			if isGitBinary(path) {
				return path
			}
		}
	}
	t.Fatal("no executable Git binary found on PATH (set WYRD_REAL_GIT to its path)")
	return ""
}

func isGitBinary(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if _, err := exec.LookPath(path); err != nil {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close() //nolint:errcheck

	// Git is an ELF executable on Linux and a Mach-O executable on macOS.
	var header [4]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return false
	}
	if string(header[:]) == elf.ELFMAG {
		return true
	}
	magic := binary.BigEndian.Uint32(header[:])
	switch magic {
	case macho.Magic32, macho.Magic64, macho.MagicFat,
		bits.ReverseBytes32(macho.Magic32), bits.ReverseBytes32(macho.Magic64):
		return true
	}
	return false
}
