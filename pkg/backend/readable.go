package backend

import (
	"context"
	"errors"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// Readable looks a repository up once and returns it with the user's access
// level for it.
//
// name is the name the caller acts on: the name of the directory it serves,
// or the name it creates. Access is decided for exactly that name. A
// repository is returned only when it is stored under that name, and a name
// that does not exist keeps the level for a missing repository only when it
// is the name a repository created from it would be stored under (see
// AccessLevelForUser). The name is not cleaned up here: a caller that cleans
// a name must pass the cleaned name it then acts on.
//
// The repository is nil when it does not exist, when the user may not read
// it, and when it cannot be read: a caller cannot tell these apart from the
// repository alone, and must not tell them apart in its answer. The level is
// returned in every case so that a writer can decide whether a missing name
// may be created; it is no access for a repository that exists and is not
// readable, and for one that cannot be read.
func (d *Backend) Readable(ctx context.Context, name string, user proto.User) (proto.Repository, access.AccessLevel) {
	return d.readable(ctx, name, func(ctx context.Context, name string) access.AccessLevel {
		return d.AccessLevelForUser(ctx, name, user)
	})
}

// ReadableByPublicKey is Readable for the holder of a public key, whose
// access level is decided as by AccessLevelByPublicKey.
func (d *Backend) ReadableByPublicKey(ctx context.Context, name string, pk ssh.PublicKey) (proto.Repository, access.AccessLevel) {
	return d.readable(ctx, name, func(ctx context.Context, name string) access.AccessLevel {
		return d.AccessLevelByPublicKey(ctx, name, pk)
	})
}

// BaseAccessLevelByPublicKey is the access level the holder of a public key
// has before any repository is considered: their level for a repository that
// does not exist.
func (d *Backend) BaseAccessLevelByPublicKey(ctx context.Context, pk ssh.PublicKey) access.AccessLevel {
	return d.AccessLevelByPublicKey(proto.WithRepositoryContext(ctx, nil), "", pk)
}

// readable looks the repository up, then decides the access level with the
// repository it found in the context, so the decision is about that lookup.
func (d *Backend) readable(ctx context.Context, name string, levelFor func(context.Context, string) access.AccessLevel) (proto.Repository, access.AccessLevel) {
	r, err := d.Repository(ctx, name)
	if err != nil {
		if !errors.Is(err, proto.ErrRepoNotFound) {
			d.logger.Error("cannot read repository to decide access", "repo", name, "err", err)
			return nil, access.NoAccess
		}
		r = nil
	}

	// The lookup cleans the name up, so it can find a repository stored
	// under another name than the one the caller acts on. That repository
	// is not the one asked for.
	if r != nil && r.Name() != name {
		return nil, access.NoAccess
	}

	level := levelFor(proto.WithRepositoryContext(ctx, r), name)
	if r == nil || level < access.ReadOnlyAccess {
		return nil, level
	}

	return r, level
}
