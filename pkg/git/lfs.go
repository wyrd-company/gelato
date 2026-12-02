package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/git-lfs-transfer/transfer"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/lfsobject"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/storage"
	"github.com/wyrd-company/gelato/pkg/store"
)

// lfsTransfer implements transfer.Backend.
type lfsTransfer struct {
	ctx     context.Context
	cfg     *config.Config
	dbx     *db.DB
	store   store.Store
	logger  *log.Logger
	storage storage.Storage
	repo    proto.Repository
	// access is the caller's access level for repo. The processor runs any
	// command the client sends, whatever operation the session was opened
	// for, so each command checks the level it needs.
	access access.AccessLevel
}

var _ transfer.Backend = &lfsTransfer{}

var (
	// errReadAccess refuses a command that reads objects or locks.
	errReadAccess = fmt.Errorf("%w: read access required", transfer.ErrForbidden)
	// errWriteAccess refuses a command that stores objects or changes locks.
	errWriteAccess = fmt.Errorf("%w: write access required", transfer.ErrForbidden)
	// errNoLockOwner refuses a lock to a caller with no user account on this
	// server: an anonymous caller or a certificate identity. A lock belongs to
	// a stored user.
	errNoLockOwner = fmt.Errorf("%w: locks need a user account on this server", transfer.ErrForbidden)
	// errTooLarge refuses an object larger than lfs.max_object_bytes.
	errTooLarge = fmt.Errorf("%w: object is larger than this server accepts", transfer.ErrForbidden)
)

// authorize returns an error unless the caller has at least level access to
// the repository.
func (t *lfsTransfer) authorize(level access.AccessLevel) error {
	if t.access >= level {
		return nil
	}
	if level >= access.ReadWriteAccess {
		return errWriteAccess
	}
	return errReadAccess
}

// errInvalidOid is returned for an object ID that is not a SHA-256 hex
// digest. Object IDs name storage paths, so no other ID reaches storage.
//
// It wraps transfer.ErrParseError so the processor answers with a 400 instead
// of a generic internal error, and lfs.ErrInvalidOIDFormat so callers can
// still test for the cause.
var errInvalidOid = fmt.Errorf("%w: %w", transfer.ErrParseError, lfs.ErrInvalidOIDFormat)

// LFSTransfer is a Git LFS transfer service handler.
// ctx is expected to have proto.User, *backend.Backend, *log.Logger,
// *config.Config, *db.DB, store.Store, and the caller's access.AccessLevel
// for the repository. Without an access level every command is refused.
// The first arg in cmd.Args should be the repo path.
// The second arg in cmd.Args should be the LFS operation (download or upload).
func LFSTransfer(ctx context.Context, cmd ServiceCommand) error {
	if len(cmd.Args) < 2 {
		return errors.New("missing args")
	}

	op := cmd.Args[1]
	if op != lfs.OperationDownload && op != lfs.OperationUpload {
		return errors.New("invalid operation")
	}

	logger := log.FromContext(ctx).WithPrefix("lfs-transfer")
	handler := transfer.NewPktline(cmd.Stdin, cmd.Stdout, &lfsLogger{logger})
	repo := proto.RepositoryFromContext(ctx)
	if repo == nil {
		logger.Error("no repository in context")
		return proto.ErrRepoNotFound
	}

	// Advertise capabilities.
	for _, cap := range transfer.Capabilities {
		if err := handler.WritePacketText(cap); err != nil {
			logger.Errorf("error sending capability: %s: %v", cap, err)
			return err
		}
	}

	if err := handler.WriteFlush(); err != nil {
		logger.Error("error sending flush", "err", err)
		return err
	}

	cfg := config.FromContext(ctx)
	processor := transfer.NewProcessor(handler, &lfsTransfer{
		ctx:     ctx,
		cfg:     cfg,
		dbx:     db.FromContext(ctx),
		store:   store.FromContext(ctx),
		logger:  logger,
		storage: newLFSStorage(lfsobject.Root(cfg.DataPath, repo.ID())),
		repo:    repo,
		access:  access.FromContext(ctx),
	}, &lfsLogger{logger})

	return processor.ProcessCommands(op)
}

// newLFSStorage returns the LFS storage at root. Tests replace it.
var newLFSStorage = func(root string) storage.Storage {
	return storage.NewLocalStorage(root)
}

// lookup returns the state of the object oid in the repository.
func (t *lfsTransfer) lookup(oid string) (lfsobject.State, error) {
	return lfsobject.Lookup(t.ctx, t.dbx, t.store, t.storage, t.repo.ID(), oid)
}

// Batch implements transfer.Backend.
func (t *lfsTransfer) Batch(op string, pointers []transfer.BatchItem, _ transfer.Args) ([]transfer.BatchItem, error) {
	level := access.ReadOnlyAccess
	if op == lfs.OperationUpload {
		level = access.ReadWriteAccess
	}
	if err := t.authorize(level); err != nil {
		return pointers, err
	}

	for i := range pointers {
		p := transfer.Pointer{Oid: pointers[i].Oid, Size: pointers[i].Size}
		if !p.IsValid() {
			return pointers, errInvalidOid
		}
	}

	for i := range pointers {
		state, err := t.lookup(pointers[i].Oid)
		if err != nil {
			return pointers, err
		}

		// An object is present once it is recorded with the size asked for
		// and stored with that size. Anything else, such as a stored file
		// with no record, is not served, and the next upload replaces it.
		pointers[i].Present = state.Present && state.Record.Size == pointers[i].Size

		// The size limit applies only to content still to be stored.
		if op == lfs.OperationUpload && !pointers[i].Present && pointers[i].Size > t.cfg.LFS.ObjectLimit() {
			return pointers, errTooLarge
		}
	}

	return pointers, nil
}

// Download implements transfer.Backend.
func (t *lfsTransfer) Download(oid string, _ transfer.Args) (io.ReadCloser, int64, error) {
	if err := t.authorize(access.ReadOnlyAccess); err != nil {
		return nil, 0, err
	}

	p := transfer.Pointer{Oid: oid}
	if !p.IsValid() {
		return nil, 0, errInvalidOid
	}

	state, err := t.lookup(oid)
	if err != nil {
		return nil, 0, err
	}
	if !state.Present {
		// Only present objects are served; see Batch.
		return nil, 0, fs.ErrNotExist
	}

	obj, err := t.storage.Open(lfsobject.ObjectName(oid))
	if err != nil {
		return nil, 0, err
	}
	stat, err := obj.Stat()
	if err != nil {
		return nil, 0, err
	}
	return obj, stat.Size(), nil
}

// Upload implements transfer.Backend. An object already present with the
// size given is skipped; any other upload replaces what is stored and
// recorded for the object once its content matches; see lfsobject.Store.
// Whatever the outcome, the rest of the object is read, so the session's
// next packet is the client's next command and not object content.
func (t *lfsTransfer) Upload(oid string, size int64, r io.Reader, _ transfer.Args) (err error) {
	if r == nil {
		return fmt.Errorf("no reader: %w", transfer.ErrMissingData)
	}
	defer discard(r)

	if err := t.authorize(access.ReadWriteAccess); err != nil {
		return err
	}

	p := transfer.Pointer{Oid: oid}
	if !p.IsValid() {
		return errInvalidOid
	}
	state, err := t.lookup(oid)
	if err != nil {
		t.logger.Errorf("error looking up object: %v", err)
		return err
	}
	if state.Present && state.Record.Size == size {
		return nil
	}

	// The size limit applies only to content still to be stored.
	limit := t.cfg.LFS.ObjectLimit()
	if size > limit {
		return errTooLarge
	}

	if _, err := lfsobject.Store(t.ctx, t.dbx, t.store, t.storage, t.repo.ID(), oid, size, limit, r); err != nil {
		if errors.Is(err, lfsobject.ErrMismatch) {
			return fmt.Errorf("%w: %w", transfer.ErrCorruptData, err)
		}
		t.logger.Errorf("error storing object: %v", err)
		return err
	}
	return nil
}

// discard reads the rest of an upload, so the session's next packet is the
// client's next command and not object content. Reading an upload that was
// read to its end reads nothing more.
func discard(r io.Reader) {
	_, _ = io.Copy(io.Discard, r)
}

// Verify implements transfer.Backend.
func (t *lfsTransfer) Verify(oid string, size int64, _ transfer.Args) (transfer.Status, error) {
	if err := t.authorize(access.ReadOnlyAccess); err != nil {
		return nil, err
	}

	p := transfer.Pointer{Oid: oid}
	if !p.IsValid() {
		return transfer.NewStatus(transfer.StatusConflict, "invalid OID format"), nil
	}

	state, err := t.lookup(oid)
	if err != nil {
		t.logger.Errorf("error getting object: %v", err)
		return nil, err
	}
	if !state.Present {
		return transfer.NewStatus(transfer.StatusNotFound, "object not found"), nil
	}

	if state.Record.Size != size {
		t.logger.Errorf("size mismatch: %d != %d", state.Record.Size, size)
		return transfer.NewStatus(transfer.StatusConflict, "size mismatch"), nil
	}

	return transfer.SuccessStatus(), nil
}

type lfsLockBackend struct {
	*lfsTransfer
	args map[string]string
	user proto.User
}

var _ transfer.LockBackend = (*lfsLockBackend)(nil)

// LockBackend implements transfer.Backend. The processor calls the returned
// backend without checking it, so it is never nil; a caller with no user
// (anonymous) gets one that holds no locks.
func (t *lfsTransfer) LockBackend(args transfer.Args) transfer.LockBackend {
	return &lfsLockBackend{t, args, proto.UserFromContext(t.ctx)}
}

// ownerID returns the database ID of the caller, who owns the locks they
// take. Anonymous callers and certificate identities have no user in the
// database (a certificate identity's ID is negative), so they own no locks.
func (l *lfsLockBackend) ownerID() (int64, bool) {
	if l.user == nil || l.user.ID() <= 0 {
		return 0, false
	}
	return l.user.ID(), true
}

// Create implements transfer.LockBackend.
func (l *lfsLockBackend) Create(path string, refname string) (transfer.Lock, error) {
	if err := l.authorize(access.ReadWriteAccess); err != nil {
		return nil, err
	}

	userID, ok := l.ownerID()
	if !ok {
		return nil, errNoLockOwner
	}

	var lock LFSLock
	if err := l.dbx.TransactionContext(l.ctx, func(tx *db.Tx) error {
		if err := l.store.CreateLFSLockForUser(l.ctx, tx, l.repo.ID(), userID, path, refname); err != nil {
			return db.WrapError(err)
		}

		var err error
		lock.lock, err = l.store.GetLFSLockForUserPath(l.ctx, tx, l.repo.ID(), userID, path)
		if err != nil {
			return db.WrapError(err)
		}

		lock.owner, err = l.store.GetUserByID(l.ctx, tx, lock.lock.UserID)
		return db.WrapError(err)
	}); err != nil {
		// Return conflict (409) if the lock already exists.
		if errors.Is(err, db.ErrDuplicateKey) {
			return nil, transfer.ErrConflict
		}
		l.logger.Errorf("error creating lock: %v", err)
		return nil, err
	}

	lock.backend = l

	return &lock, nil
}

// FromID implements transfer.LockBackend.
func (l *lfsLockBackend) FromID(id string) (transfer.Lock, error) {
	if err := l.authorize(access.ReadOnlyAccess); err != nil {
		return nil, err
	}

	userID, ok := l.ownerID()
	if !ok {
		return nil, transfer.ErrNotFound
	}

	var lock LFSLock
	iid, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, err
	}

	if err := l.dbx.ReadTransactionContext(l.ctx, func(tx *db.Tx) error {
		var err error
		lock.lock, err = l.store.GetLFSLockForUserByID(l.ctx, tx, l.repo.ID(), userID, iid)
		if err != nil {
			return db.WrapError(err)
		}

		lock.owner, err = l.store.GetUserByID(l.ctx, tx, lock.lock.UserID)
		return db.WrapError(err)
	}); err != nil {
		if errors.Is(err, db.ErrRecordNotFound) {
			return nil, transfer.ErrNotFound
		}
		l.logger.Errorf("error getting lock: %v", err)
		return nil, err
	}

	lock.backend = l

	return &lock, nil
}

// FromPath implements transfer.LockBackend. It finds the lock on path
// whoever holds it, as the processor needs to list locks by path and to
// answer a lock on a held path with its holder.
func (l *lfsLockBackend) FromPath(path string) (transfer.Lock, error) {
	if err := l.authorize(access.ReadOnlyAccess); err != nil {
		return nil, err
	}

	var lock LFSLock

	if err := l.dbx.ReadTransactionContext(l.ctx, func(tx *db.Tx) error {
		var err error
		lock.lock, err = l.store.GetLFSLockForPath(l.ctx, tx, l.repo.ID(), path)
		if err != nil {
			return db.WrapError(err)
		}

		lock.owner, err = l.store.GetUserByID(l.ctx, tx, lock.lock.UserID)
		return db.WrapError(err)
	}); err != nil {
		if errors.Is(err, db.ErrRecordNotFound) {
			return nil, transfer.ErrNotFound
		}
		l.logger.Errorf("error getting lock: %v", err)
		return nil, err
	}

	lock.backend = l

	return &lock, nil
}

// Range implements transfer.LockBackend.
func (l *lfsLockBackend) Range(cursor string, limit int, fn func(transfer.Lock) error) (string, error) {
	if err := l.authorize(access.ReadOnlyAccess); err != nil {
		return "", err
	}

	var nextCursor string
	var locks []*LFSLock

	page, _ := strconv.Atoi(cursor)
	if page <= 0 {
		page = 1
	}

	if limit <= 0 {
		limit = lfs.DefaultLocksLimit
	} else if limit > 100 {
		limit = 100
	}

	if err := l.dbx.ReadTransactionContext(l.ctx, func(tx *db.Tx) error {
		l.logger.Debug("getting locks", "limit", limit, "page", page)
		mlocks, err := l.store.GetLFSLocks(l.ctx, tx, l.repo.ID(), page, limit)
		if err != nil {
			return db.WrapError(err)
		}

		if len(mlocks) == limit {
			nextCursor = strconv.Itoa(page + 1)
		}

		users := make(map[int64]models.User, 0)
		for _, mlock := range mlocks {
			owner, ok := users[mlock.UserID]
			if !ok {
				owner, err = l.store.GetUserByID(l.ctx, tx, mlock.UserID)
				if err != nil {
					return db.WrapError(err)
				}

				users[mlock.UserID] = owner
			}

			locks = append(locks, &LFSLock{lock: mlock, owner: owner, backend: l})
		}

		return nil
	}); err != nil {
		return "", err
	}

	for _, lock := range locks {
		if err := fn(lock); err != nil {
			return "", err
		}
	}

	return nextCursor, nil
}

// Unlock implements transfer.LockBackend. A caller can only remove their
// own lock, and only with write access, as over HTTP.
func (l *lfsLockBackend) Unlock(lock transfer.Lock) error {
	if err := l.authorize(access.ReadWriteAccess); err != nil {
		return err
	}

	userID, ok := l.ownerID()
	if !ok {
		return transfer.ErrNotFound
	}

	id, err := strconv.ParseInt(lock.ID(), 10, 64)
	if err != nil {
		return err
	}

	err = l.dbx.TransactionContext(l.ctx, func(tx *db.Tx) error {
		return db.WrapError(
			l.store.DeleteLFSLockForUserByID(l.ctx, tx, l.repo.ID(), userID, id),
		)
	})
	if err != nil {
		if errors.Is(err, db.ErrRecordNotFound) {
			return transfer.ErrNotFound
		}
		l.logger.Error("error unlocking lock", "err", err)
		return err
	}

	return nil
}

// LFSLock is a Git LFS lock object.
// It implements transfer.Lock.
type LFSLock struct {
	lock    models.LFSLock
	owner   models.User
	backend *lfsLockBackend
}

var _ transfer.Lock = (*LFSLock)(nil)

// AsArguments implements transfer.Lock.
func (l *LFSLock) AsArguments() []string {
	return []string{
		fmt.Sprintf("id=%s", l.ID()),
		fmt.Sprintf("path=%s", l.Path()),
		fmt.Sprintf("locked-at=%s", l.FormattedTimestamp()),
		fmt.Sprintf("ownername=%s", l.OwnerName()),
	}
}

// AsLockSpec implements transfer.Lock.
func (l *LFSLock) AsLockSpec(ownerID bool) ([]string, error) {
	id := l.ID()
	spec := []string{
		fmt.Sprintf("lock %s", id),
		fmt.Sprintf("path %s %s", id, l.Path()),
		fmt.Sprintf("locked-at %s %s", id, l.FormattedTimestamp()),
		fmt.Sprintf("ownername %s %s", id, l.OwnerName()),
	}

	if ownerID {
		// "ours" means the lock belongs to the caller, as the HTTP locks
		// verify route splits them.
		who := "theirs"
		if userID, ok := l.backend.ownerID(); ok && l.lock.UserID == userID {
			who = "ours"
		}

		spec = append(spec, fmt.Sprintf("owner %s %s", id, who))
	}

	return spec, nil
}

// FormattedTimestamp implements transfer.Lock.
func (l *LFSLock) FormattedTimestamp() string {
	return l.lock.CreatedAt.Format(time.RFC3339)
}

// ID implements transfer.Lock.
func (l *LFSLock) ID() string {
	return strconv.FormatInt(l.lock.ID, 10)
}

// OwnerName implements transfer.Lock.
func (l *LFSLock) OwnerName() string {
	return l.owner.Username
}

// Path implements transfer.Lock.
func (l *LFSLock) Path() string {
	return l.lock.Path
}

// Unlock implements transfer.Lock.
func (l *LFSLock) Unlock() error {
	return l.backend.Unlock(l)
}
