//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package backend

import (
	"path/filepath"
	"sync"
)

// repositoryLocks holds, for each repository path, a channel with room for
// one value: whoever puts a value in it holds the repository's lock.
var repositoryLocks sync.Map

// tryLockRepository takes the lock of the repository at path if no one holds
// it, and returns the function that releases it. ok is false when someone
// else holds it.
//
// Without flock(2) the lock holds only within this process, so a remote
// push from the update hook's worker does not wait for a mirror sync in the
// server.
func tryLockRepository(path string) (release func(), ok bool, err error) {
	v, _ := repositoryLocks.LoadOrStore(filepath.Clean(path), make(chan struct{}, 1))
	lock := v.(chan struct{})
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, true, nil
	default:
		return nil, false, nil
	}
}
