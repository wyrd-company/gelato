package backend

import (
	"errors"
	"path/filepath"
	"sync"
)

// errNameImporting is returned by claimNames when an import holds one of the
// names.
var errNameImporting = errors.New("an import holds the repository name")

// nameClaim is the kind of operation that holds a repository name.
type nameClaim int

const (
	// claimChange is held by a create, delete or rename while it runs. It
	// takes no longer than the database and filesystem work, so another
	// operation on the name waits for it.
	claimChange nameClaim = iota
	// claimImport is held by an import from the moment it claims the name
	// until it has finished or removed what it created, which can take as
	// long as remote_fetch.timeout. Another operation on the name is
	// refused rather than kept waiting.
	claimImport
)

// repoNames records the repository paths an operation that changes which
// repository a name refers to (import, create, delete or rename) is working
// on, so that such operations on one name do not overlap. In particular,
// while an import runs nothing else can delete, replace or rename the
// repository it is creating, so what the import removes when it fails is
// its own.
//
// Paths are the key, so backends on different data paths do not share
// names. Only the server process changes repository names.
var repoNames = struct {
	mu   sync.Mutex
	cond *sync.Cond
	held map[string]nameClaim
}{held: make(map[string]nameClaim)}

func init() {
	repoNames.cond = sync.NewCond(&repoNames.mu)
}

// claimNames claims the repository paths for an operation of the given
// kind, and returns the function that releases them. While another
// create, delete or rename holds one of them, it waits. While an import
// holds one, it returns errNameImporting at once.
func claimNames(kind nameClaim, paths ...string) (release func(), err error) {
	for i, p := range paths {
		paths[i] = filepath.Clean(p)
	}

	repoNames.mu.Lock()
	defer repoNames.mu.Unlock()
	for {
		busy := false
		for _, p := range paths {
			held, ok := repoNames.held[p]
			if !ok {
				continue
			}
			if held == claimImport {
				return nil, errNameImporting
			}
			busy = true
		}
		if !busy {
			break
		}
		repoNames.cond.Wait()
	}

	for _, p := range paths {
		repoNames.held[p] = kind
	}
	return func() {
		repoNames.mu.Lock()
		defer repoNames.mu.Unlock()
		for _, p := range paths {
			delete(repoNames.held, p)
		}
		repoNames.cond.Broadcast()
	}, nil
}
