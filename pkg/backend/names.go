package backend

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/utils"
)

// errNameImporting is returned by claimNames when an import holds one of the
// names.
var errNameImporting = errors.New("an import holds the repository name")

// nameClaim is the kind of operation that holds a repository name.
type nameClaim int

const (
	// claimChange is held by a create, delete or rename while it runs,
	// from before it touches the repository's row or directory until both
	// agree again. It takes no longer than the database and filesystem work
	// and the events that follow, so another operation on the name waits for
	// it.
	claimChange nameClaim = iota
	// claimImport is held by an import from the moment it claims the name
	// until it has finished or removed what it created, which can take as
	// long as remote_fetch.timeout. Another operation on the name is
	// refused rather than kept waiting.
	claimImport
	// claimUse is held by an operation that writes to an existing
	// repository without changing which repository its name refers to: a
	// push, a change to a branch, a tag or a setting, or a collaborator.
	// Any number of them hold a name at once. They wait for a create,
	// delete or rename of the name, which waits for them, and an import
	// refuses them.
	claimUse
)

// nameHold is a claim on repository paths. done is closed when it is
// released. users counts the operations sharing a claimUse hold.
type nameHold struct {
	kind  nameClaim
	users int
	done  chan struct{}
}

// repoNames records the repository paths an operation is working on, so
// that an operation that changes which repository a name refers to (import,
// create, delete or rename) never overlaps another operation on the name.
// In particular, while an import runs nothing else can delete, replace or
// rename the repository it is creating, so what the import removes when it
// fails is its own, and while a rename moves a repository's directory
// nothing writes to the repository under either name.
//
// Paths are the key, so backends on different data paths do not share
// names, and they are held with their letters folded (see holdKey), so that
// spellings a file system that ignores letter case maps to one directory
// share a hold. Only one server uses a data path (see LockDataPath).
var repoNames = struct {
	mu   sync.Mutex
	held map[string]*nameHold
}{held: make(map[string]*nameHold)}

// claimNames claims the repository paths for an operation of the given
// kind, and returns the function that releases them. While another
// operation holds one of them in a way that excludes this one, it waits,
// until ctx ends: it then returns ctx's error. While an import holds one,
// it returns errNameImporting at once.
func claimNames(ctx context.Context, kind nameClaim, paths ...string) (release func(), err error) {
	for i, p := range paths {
		paths[i] = holdKey(p)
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
			if kind == claimUse && held.kind == claimUse {
				continue
			}
			wait = held
		}
		if wait == nil {
			release := takeNames(kind, paths)
			repoNames.mu.Unlock()
			return release, nil
		}
		repoNames.mu.Unlock()

		select {
		case <-wait.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// takeNames records the hold on paths, none of which is held in a way that
// excludes it, and returns the function that releases it. repoNames.mu must
// be held.
func takeNames(kind nameClaim, paths []string) (release func()) {
	holds := make(map[string]*nameHold, len(paths))
	var exclusive *nameHold
	if kind != claimUse {
		exclusive = &nameHold{kind: kind, done: make(chan struct{})}
	}
	for _, p := range paths {
		if _, ok := holds[p]; ok {
			continue
		}
		hold := exclusive
		if hold == nil {
			hold = repoNames.held[p]
			if hold == nil {
				hold = &nameHold{kind: claimUse, done: make(chan struct{})}
			}
			hold.users++
		}
		repoNames.held[p] = hold
		holds[p] = hold
	}
	return func() {
		repoNames.mu.Lock()
		defer repoNames.mu.Unlock()
		closed := make(map[*nameHold]bool)
		for p, hold := range holds {
			if hold.kind == claimUse {
				hold.users--
				if hold.users > 0 {
					continue
				}
			}
			if repoNames.held[p] == hold {
				delete(repoNames.held, p)
			}
			if !closed[hold] {
				closed[hold] = true
				close(hold.done)
			}
		}
	}
}

// holdKey returns the key the repository path p is held under: the cleaned
// path with each letter replaced by the smallest letter in its case-folding
// orbit (see unicode.SimpleFold). Paths that differ only in letter case get
// one key, so on a data path that ignores letter case an operation on
// "manual.GIT" and one on "MANUAL.GIT", which share a directory, never run
// at once. On one that respects case they only wait for each other, or an
// import refuses the other spelling for as long as it runs.
func holdKey(p string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, filepath.Clean(p))
}

// repoName returns the name a repository given as name is stored under, and
// an error if that name is not a valid one. The name is cleaned up once
// (see utils.SanitizeRepo), as every request's name is, and ValidateRepo
// refuses a result that a further cleanup would change, such as "a.git"
// from "a.git.git". So the name checked, claimed, stored and given a
// directory is the same, and "a.git.git" does not become a second name for
// "a".
func repoName(name string) (string, error) {
	name = utils.SanitizeRepo(name)
	if err := utils.ValidateRepo(name); err != nil {
		return "", err
	}
	return name, nil
}

// HoldRepository holds the name of r, a repository the caller looked up, for
// an operation that writes to it: a push, a change to a branch or a tag, or
// a mirror sync. Until release is called, a create, delete or rename of the
// name waits, and the operation itself waits for one that is under way. It
// returns proto.ErrRepoNotFound if, once the name is held, the name no
// longer refers to r, because r was renamed or deleted in between, and
// proto.ErrRepoImporting while an import holds the name.
func (d *Backend) HoldRepository(ctx context.Context, r proto.Repository) (release func(), err error) {
	release, err = d.useName(ctx, r.Name())
	if err != nil {
		return nil, err
	}
	m, err := d.store.GetRepoByName(ctx, d.db, r.Name())
	if err != nil || m.ID != r.ID() {
		release()
		if err != nil && !errors.Is(db.WrapError(err), db.ErrRecordNotFound) {
			return nil, db.WrapError(err)
		}
		return nil, proto.ErrRepoNotFound
	}
	return release, nil
}

// heldRepository holds the repository name (see HoldRepository) and looks
// it up.
func (d *Backend) heldRepository(ctx context.Context, name string) (_ proto.Repository, release func(), err error) {
	name, err = resolveName(name)
	if err != nil {
		return nil, nil, err
	}
	release, err = d.useName(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	r, err := d.Repository(ctx, name)
	if err != nil {
		release()
		return nil, nil, err
	}
	return r, release, nil
}

// useName holds name, the stored name of an existing repository, for an
// operation that writes to it (see claimUse).
func (d *Backend) useName(ctx context.Context, name string) (release func(), err error) {
	release, err = claimNames(ctx, claimUse, d.repoPath(name))
	if errors.Is(err, errNameImporting) {
		return nil, proto.ErrRepoImporting
	}
	if err != nil {
		return nil, err
	}
	return release, nil
}
