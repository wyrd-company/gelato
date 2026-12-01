package backend

import (
	"context"
	"errors"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/utils"
	"golang.org/x/crypto/ssh"
)

// Readable looks a repository up once and returns it with the user's access
// level for it.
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
	name = utils.SanitizeRepo(name)
	r, err := d.Repository(ctx, name)
	if err != nil {
		if !errors.Is(err, proto.ErrRepoNotFound) {
			d.logger.Error("cannot read repository to decide access", "repo", name, "err", err)
			return nil, access.NoAccess
		}
		r = nil
	}

	level := levelFor(proto.WithRepositoryContext(ctx, r), name)
	if r == nil || level < access.ReadOnlyAccess {
		return nil, level
	}

	return r, level
}
