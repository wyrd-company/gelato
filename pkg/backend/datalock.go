package backend

import (
	"fmt"
	"os"
	"path/filepath"
)

// repositoryLockFile is the file in a repository's directory whose lock is
// the repository's lock.
const repositoryLockFile = "gelato-remote.lock"

// dataPathLockFile is the file in the data path whose lock the server holds
// while it runs.
const dataPathLockFile = "gelato.lock"

// LockDataPath takes the lock of the data path, for as long as the server
// runs, and returns the function that releases it. It fails, naming the
// data path, when another server holds the lock. One server uses a data
// path, with its database, at a time: the holds on repository names (see
// claimNames) work within one process, and the recovery of the repository
// changes a server left unfinished (see RecoverRepositoryChanges) must not
// run while another server is making changes.
//
// The lock is an flock(2) lock where the system has one, and on Windows the
// lock file opened with no sharing. Elsewhere it holds only within one
// process. Whether it holds between machines on a network file system, such
// as NFS, depends on the file system and has not been checked.
func (d *Backend) LockDataPath() (release func(), err error) {
	if err := os.MkdirAll(d.cfg.DataPath, os.ModePerm); err != nil {
		return nil, err
	}
	release, ok, err := lockDataPathFile(filepath.Join(d.cfg.DataPath, dataPathLockFile))
	if err != nil {
		return nil, fmt.Errorf("lock the data path %s: %w", d.cfg.DataPath, err)
	}
	if !ok {
		return nil, fmt.Errorf("another Gelato server is using the data path %s", d.cfg.DataPath)
	}
	return release, nil
}
