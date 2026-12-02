package storage

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrOutsideRoot is returned for a name that is absolute or resolves outside
// the storage root. Names given to LocalStorage are relative to its root.
var ErrOutsideRoot = errors.New("path is outside the storage root")

// LocalStorage is a storage implementation that stores objects on the local
// filesystem.
type LocalStorage struct {
	root string
}

var _ Storage = (*LocalStorage)(nil)

// NewLocalStorage creates a new LocalStorage.
func NewLocalStorage(root string) *LocalStorage {
	return &LocalStorage{root: root}
}

// Delete implements Storage.
func (l *LocalStorage) Delete(name string) error {
	name, err := l.fixPath(name)
	if err != nil {
		return err
	}
	return os.Remove(name)
}

// Open implements Storage.
func (l *LocalStorage) Open(name string) (Object, error) {
	name, err := l.fixPath(name)
	if err != nil {
		return nil, err
	}
	return os.Open(name)
}

// Stat implements Storage.
func (l *LocalStorage) Stat(name string) (fs.FileInfo, error) {
	name, err := l.fixPath(name)
	if err != nil {
		return nil, err
	}
	return os.Stat(name)
}

// Put implements Storage.
func (l *LocalStorage) Put(name string, r io.Reader) (n int64, err error) {
	name, err = l.fixPath(name)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(name), os.ModePerm); err != nil {
		return 0, err
	}

	f, err := createFile(name)
	if err != nil {
		return 0, err
	}
	// A write the filesystem reports only when the file is closed fails
	// the Put too.
	defer func() {
		if cerr := f.Close(); cerr != nil {
			err = errors.Join(err, cerr)
		}
	}()
	return io.Copy(f, r)
}

// createFile creates the file Put writes to. Tests replace it.
var createFile = func(name string) (io.WriteCloser, error) {
	return os.Create(name)
}

// Exists implements Storage.
func (l *LocalStorage) Exists(name string) (bool, error) {
	name, err := l.fixPath(name)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(name)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// Rename implements Storage.
func (l *LocalStorage) Rename(oldName, newName string) error {
	oldName, err := l.fixPath(oldName)
	if err != nil {
		return err
	}
	newName, err = l.fixPath(newName)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(newName), os.ModePerm); err != nil {
		return err
	}

	return os.Rename(oldName, newName)
}

// fixPath resolves name relative to the storage root and refuses a name that
// is absolute or resolves outside the root.
func (l LocalStorage) fixPath(name string) (string, error) {
	name = strings.ReplaceAll(name, "/", string(os.PathSeparator))
	if filepath.IsAbs(name) {
		return "", ErrOutsideRoot
	}

	resolved := filepath.Join(l.root, name)
	// Clean the path to resolve any ".." components.
	resolved = filepath.Clean(resolved)

	// The resolved path must still be under root.
	root := filepath.Clean(l.root)
	if !strings.HasPrefix(resolved, root+string(os.PathSeparator)) && resolved != root {
		return "", ErrOutsideRoot
	}

	return resolved, nil
}
