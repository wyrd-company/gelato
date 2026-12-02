package backend

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"github.com/wyrd-company/gelato/pkg/utils"
)

// errNameImporting is returned by claimNames when an import holds one of the
// names.
var errNameImporting = errors.New("an import holds the repository name")

// nameClaim is the kind of operation that holds a repository name.
type nameClaim int

const (
	// claimChange is held by a create, delete or rename while it runs. It
	// takes no longer than the database and filesystem work and the events
	// that follow, so another operation on the name waits for it.
	claimChange nameClaim = iota
	// claimImport is held by an import from the moment it claims the name
	// until it has finished or removed what it created, which can take as
	// long as remote_fetch.timeout. Another operation on the name is
	// refused rather than kept waiting.
	claimImport
)

// nameHold is a claim on repository paths. done is closed when it is
// released.
type nameHold struct {
	kind nameClaim
	done chan struct{}
}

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
	held map[string]*nameHold
}{held: make(map[string]*nameHold)}

// claimNames claims the repository paths for an operation of the given
// kind, and returns the function that releases them. While another
// create, delete or rename holds one of them, it waits, until ctx ends: it
// then returns ctx's error. While an import holds one, it returns
// errNameImporting at once.
func claimNames(ctx context.Context, kind nameClaim, paths ...string) (release func(), err error) {
	for i, p := range paths {
		paths[i] = filepath.Clean(p)
	}

	for {
		repoNames.mu.Lock()
		var wait *nameHold
		for _, p := range paths {
			held, ok := repoNames.held[p]
			if !ok {
				continue
			}
			if held.kind == claimImport {
				repoNames.mu.Unlock()
				return nil, errNameImporting
			}
			wait = held
		}
		if wait == nil {
			hold := &nameHold{kind: kind, done: make(chan struct{})}
			for _, p := range paths {
				repoNames.held[p] = hold
			}
			repoNames.mu.Unlock()
			return func() {
				repoNames.mu.Lock()
				defer repoNames.mu.Unlock()
				for _, p := range paths {
					if repoNames.held[p] == hold {
						delete(repoNames.held, p)
					}
				}
				close(hold.done)
			}, nil
		}
		repoNames.mu.Unlock()

		select {
		case <-wait.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// repoName returns the name a repository given as name is stored under, and
// an error if that name is not a valid one. The store and repoPath clean a
// name again (see utils.SanitizeRepo), and cleaning can change a name more
// than once: "a.git.git" becomes "a.git" and then "a". So the name is
// cleaned until it no longer changes, and that is the name checked,
// claimed, stored and given a directory.
func repoName(name string) (string, error) {
	for {
		clean := utils.SanitizeRepo(name)
		if clean == name {
			break
		}
		name = clean
	}
	if err := utils.ValidateRepo(name); err != nil {
		return "", err
	}
	return name, nil
}
