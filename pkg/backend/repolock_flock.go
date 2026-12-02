//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package backend

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// repositoryLockFile is the file in a repository's directory whose lock is
// the repository's lock.
const repositoryLockFile = "gelato-remote.lock"

// tryLockRepository takes the lock of the repository at path if no one holds
// it, and returns the function that releases it. ok is false when someone
// else holds it. Whoever holds the lock runs git commands that fetch into,
// prune or push from the repository: a mirror sync in the server, or a
// remote push in the worker the update hook starts, which is a process of
// its own.
//
// The lock is an flock(2) lock on a file in the repository's directory, so
// it holds between processes as well as within one, and it is released
// when its holder exits, however it exits.
func tryLockRepository(path string) (release func(), ok bool, err error) {
	f, err := os.OpenFile(filepath.Join(path, repositoryLockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // file descriptors fit in an int
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	// Closing the file releases the lock.
	return func() { _ = f.Close() }, true, nil
}
