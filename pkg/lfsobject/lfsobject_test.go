package lfsobject

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRemoveStaging checks that RemoveStaging removes the staging files of
// every repository, with their directories, and leaves stored objects.
func TestRemoveStaging(t *testing.T) {
	dataPath := t.TempDir()
	write := func(name string) string {
		t.Helper()
		p := filepath.Join(dataPath, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("content"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("lfs/1/incomplete/a")
	write("lfs/1/incomplete/b")
	write("lfs/2/incomplete/c")
	kept := write("lfs/1/objects/aa/bb/aabb")

	removed, err := RemoveStaging(dataPath)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 3 {
		t.Errorf("removed %d files, want 3", removed)
	}
	for _, dir := range []string{"lfs/1/incomplete", "lfs/2/incomplete"} {
		if _, err := os.Stat(filepath.Join(dataPath, filepath.FromSlash(dir))); !os.IsNotExist(err) {
			t.Errorf("%s: %v, want it gone", dir, err)
		}
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("stored object: %v, want it kept", err)
	}

	if removed, err := RemoveStaging(t.TempDir()); err != nil || removed != 0 {
		t.Errorf("RemoveStaging() with no LFS storage = %d, %v; want 0, nil", removed, err)
	}
}

// TestRemoveStagingTakesThePathLiterally checks that RemoveStaging reads
// the data path as a name, not a pattern, and stays inside it: with
// brackets and an asterisk in the path, the staging files go; a repository
// directory or a staging directory that is a symbolic link to somewhere
// else is left alone, with what it points to.
func TestRemoveStagingTakesThePathLiterally(t *testing.T) {
	dataPath := filepath.Join(t.TempDir(), "data [a] *")
	outside := t.TempDir()
	write := func(p string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("content"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write(filepath.Join(dataPath, "lfs", "1", "incomplete", "a"))
	keptRepo := write(filepath.Join(outside, "repo", "incomplete", "b"))
	keptStaging := write(filepath.Join(outside, "staging", "c"))
	if err := os.Symlink(filepath.Join(outside, "repo"), filepath.Join(dataPath, "lfs", "2")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataPath, "lfs", "3"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "staging"), filepath.Join(dataPath, "lfs", "3", "incomplete")); err != nil {
		t.Fatal(err)
	}

	removed, err := RemoveStaging(dataPath)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Errorf("removed %d files, want 1", removed)
	}
	if _, err := os.Stat(filepath.Join(dataPath, "lfs", "1", "incomplete")); !os.IsNotExist(err) {
		t.Errorf("staging directory: %v, want it gone", err)
	}
	for _, p := range []string{keptRepo, keptStaging} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s outside the data path: %v, want it kept", p, err)
		}
	}
}

// TestRemoveStagingKeepsALinkedLFSRoot checks that RemoveStaging stays
// inside the data path when its LFS directory is a symbolic link to
// somewhere else: what the link points to, staging files included, is left
// alone.
func TestRemoveStagingKeepsALinkedLFSRoot(t *testing.T) {
	dataPath := t.TempDir()
	outside := t.TempDir()
	staged := filepath.Join(outside, "1", "incomplete", "a")
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dataPath, "lfs")); err != nil {
		t.Fatal(err)
	}

	removed, err := RemoveStaging(dataPath)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Errorf("removed %d files, want 0", removed)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("staging file outside the data path: %v, want it kept", err)
	}
}
