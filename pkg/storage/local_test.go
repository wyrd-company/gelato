package storage

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// LocalStorage takes names relative to its root. A name that is absolute or
// resolves outside the root is refused by every operation, and nothing
// outside the root is read, created or changed.
func TestLocalStorageConfinesToRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	outside := filepath.Join(parent, "outside")
	if err := os.WriteFile(outside, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}

	names := []string{
		"../outside",
		"objects/../../outside",
		"objects/aa/../../../outside",
		outside,
	}
	// A leading slash is absolute only where paths have no volume name.
	if filepath.IsAbs("/outside") {
		names = append(names, "/outside")
	}

	l := NewLocalStorage(root)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			if _, err := l.Open(name); !errors.Is(err, ErrOutsideRoot) {
				t.Errorf("Open: got %v, want ErrOutsideRoot", err)
			}
			if _, err := l.Stat(name); !errors.Is(err, ErrOutsideRoot) {
				t.Errorf("Stat: got %v, want ErrOutsideRoot", err)
			}
			if _, err := l.Exists(name); !errors.Is(err, ErrOutsideRoot) {
				t.Errorf("Exists: got %v, want ErrOutsideRoot", err)
			}
			if _, err := l.Put(name, strings.NewReader("x")); !errors.Is(err, ErrOutsideRoot) {
				t.Errorf("Put: got %v, want ErrOutsideRoot", err)
			}
			if err := l.Delete(name); !errors.Is(err, ErrOutsideRoot) {
				t.Errorf("Delete: got %v, want ErrOutsideRoot", err)
			}
			if err := l.Rename("objects/a", name); !errors.Is(err, ErrOutsideRoot) {
				t.Errorf("Rename to: got %v, want ErrOutsideRoot", err)
			}
			if err := l.Rename(name, "objects/a"); !errors.Is(err, ErrOutsideRoot) {
				t.Errorf("Rename from: got %v, want ErrOutsideRoot", err)
			}
		})
	}

	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused write created the root: %v", err)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "unchanged" {
		t.Errorf("file outside the root changed: %q %v", b, err)
	}
}

// Where a leading slash carries no volume name, "/outside" is a relative
// name, and it lands under the root.
func TestLocalStorageKeepsRootedRelativeNamesUnderRoot(t *testing.T) {
	if filepath.IsAbs("/outside") {
		t.Skip("a leading slash is absolute here; TestLocalStorageConfinesToRoot covers it")
	}

	root := t.TempDir()
	l := NewLocalStorage(root)
	if _, err := l.Put("/outside", strings.NewReader("x")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "outside")); err != nil {
		t.Errorf("Put did not write under the root: %v", err)
	}
}

// Relative names round-trip through the root, in the shape of an LFS upload:
// stage under "incomplete", then rename into place.
func TestLocalStorageRoundTrip(t *testing.T) {
	root := t.TempDir()
	l := NewLocalStorage(root)

	if _, err := l.Put("incomplete/tmp", strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if err := l.Rename("incomplete/tmp", "objects/ab/cd/abcd"); err != nil {
		t.Fatal(err)
	}

	exists, err := l.Exists("objects/ab/cd/abcd")
	if err != nil || !exists {
		t.Fatalf("Exists: %v %v", exists, err)
	}

	f, err := l.Open("objects/ab/cd/abcd")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint: errcheck

	if got := f.Name(); !strings.HasPrefix(got, root) {
		t.Errorf("Name %q is not under root %q", got, root)
	}
}

// closeFailure is a file whose writes succeed and whose close fails, as a
// write the filesystem reports only at close does.
type closeFailure struct{ f *os.File }

func (c closeFailure) Write(p []byte) (int, error) { return c.f.Write(p) }

func (c closeFailure) Close() error {
	_ = c.f.Close()
	return errClose
}

var errClose = errors.New("close failed")

// TestLocalStoragePutReportsCloseError checks that Put returns the error of
// closing the file it wrote, so a short write reported at close is not
// taken for a stored object.
func TestLocalStoragePutReportsCloseError(t *testing.T) {
	create := createFile
	t.Cleanup(func() { createFile = create })
	createFile = func(name string) (io.WriteCloser, error) {
		f, err := os.Create(name)
		if err != nil {
			return nil, err
		}
		return closeFailure{f}, nil
	}

	s := NewLocalStorage(t.TempDir())
	if _, err := s.Put("objects/a", strings.NewReader("content")); !errors.Is(err, errClose) {
		t.Errorf("Put() error = %v, want %v", err, errClose)
	}
}
