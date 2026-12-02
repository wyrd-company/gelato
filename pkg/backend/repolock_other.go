//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package backend

import (
	"path/filepath"
	"sync"
)

// repositoryLocks holds, for each lock file, a channel with room for one
// value: whoever puts a value in it holds the lock.
var repositoryLocks sync.Map

// tryLockRepository takes the lock of the repository at path if no one holds
// it, and returns the function that releases it. ok is false when someone
// else holds it.
//
// Without flock(2) the lock holds only within this process, so a remote
// push from the update hook's worker does not wait for a mirror sync in the
// server.
func tryLockRepository(path string) (release func(), ok bool, err error) {
	return tryLockFile(filepath.Join(path, repositoryLockFile))
}

// tryLockFile takes the lock of the file if no one in this process holds
// it, and returns the function that releases it. ok is false when someone
// else holds it. Without flock(2) the lock holds only within this process.
func tryLockFile(file string) (release func(), ok bool, err error) {
	v, _ := repositoryLocks.LoadOrStore(filepath.Clean(file), make(chan struct{}, 1))
	lock := v.(chan struct{})
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, true, nil
	default:
		return nil, false, nil
	}
}
