//go:build !windows

package backend

// lockDataPathFile takes the lock of the file, an flock(2) lock where the
// system has one (see tryLockFile).
func lockDataPathFile(file string) (release func(), ok bool, err error) {
	return tryLockFile(file)
}
