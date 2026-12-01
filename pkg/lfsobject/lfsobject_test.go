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
