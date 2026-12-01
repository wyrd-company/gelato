package git

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/git-lfs-transfer/transfer"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/lfs"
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

	repoID := strconv.FormatInt(repo.ID(), 10)
	cfg := config.FromContext(ctx)
	processor := transfer.NewProcessor(handler, &lfsTransfer{
		ctx:     ctx,
		cfg:     cfg,
		dbx:     db.FromContext(ctx),
		store:   store.FromContext(ctx),
		logger:  logger,
		storage: storage.NewLocalStorage(filepath.Join(cfg.DataPath, "lfs", repoID)),
		repo:    repo,
		access:  access.FromContext(ctx),
	}, &lfsLogger{logger})

	return processor.ProcessCommands(op)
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
		obj, err := t.store.GetLFSObjectByOid(t.ctx, t.dbx, t.repo.ID(), pointers[i].Oid)
		if err != nil && !errors.Is(err, db.ErrRecordNotFound) {
			return pointers, db.WrapError(err)
		}

		exists, err := t.storage.Exists(path.Join("objects", pointers[i].RelativePath()))
		if err != nil {
			return pointers, err
		}

		// An object is present once an upload has recorded it. A stored file
		// with no record is left from an upload that did not finish: it is
		// not served, and the next upload replaces it.
		pointers[i].Present = exists && obj.ID != 0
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

	if _, err := t.store.GetLFSObjectByOid(t.ctx, t.dbx, t.repo.ID(), oid); err != nil {
		if errors.Is(err, db.ErrRecordNotFound) {
			// Only recorded objects are served; see Batch.
			return nil, 0, fs.ErrNotExist
		}
		return nil, 0, db.WrapError(err)
	}

	cfg := config.FromContext(t.ctx)
	repoID := strconv.FormatInt(t.repo.ID(), 10)
	strg := storage.NewLocalStorage(filepath.Join(cfg.DataPath, "lfs", repoID))
	pointer := transfer.Pointer{Oid: oid}
	obj, err := strg.Open(path.Join("objects", pointer.RelativePath()))
	if err != nil {
		return nil, 0, err
	}
	stat, err := obj.Stat()
	if err != nil {
		return nil, 0, err
	}
	return obj, stat.Size(), nil
}

// Upload implements transfer.Backend.
func (t *lfsTransfer) Upload(oid string, size int64, r io.Reader, _ transfer.Args) (err error) {
	if r == nil {
		return fmt.Errorf("no reader: %w", transfer.ErrMissingData)
	}

	if err := t.authorize(access.ReadWriteAccess); err != nil {
		discard(r)
		return err
	}

	p := transfer.Pointer{Oid: oid}
	if !p.IsValid() {
		discard(r)
		return errInvalidOid
	}

	tempDir := "incomplete"
	randBytes := make([]byte, 12)
	if _, err := rand.Read(randBytes); err != nil {
		return err
	}

	tempName := fmt.Sprintf("%s%x", oid, randBytes)
	tempName = path.Join(tempDir, tempName)

	// Whatever stops the upload (an aborted stream, content that does not
	// match the object ID, a failed database write), the temp file goes.
	defer func() {
		if err == nil {
			return
		}
		if rerr := t.storage.Delete(tempName); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			t.logger.Errorf("error removing incomplete object: %v", rerr)
		}
	}()

	written, err := t.storage.Put(tempName, r)
	if err != nil {
		t.logger.Errorf("error putting object: %v", err)
		return err
	}

	pointer := transfer.Pointer{
		Oid: oid,
	}
	if size > 0 {
		pointer.Size = size
	} else {
		pointer.Size = written
	}

	if err := t.store.CreateLFSObject(t.ctx, t.dbx, t.repo.ID(), pointer.Oid, pointer.Size); err != nil {
		return db.WrapError(err)
	}

	// Rename takes names relative to the storage root, not the absolute path
	// the temp file happens to live at.
	expectedPath := path.Join("objects", pointer.RelativePath())
	if err := t.storage.Rename(tempName, expectedPath); err != nil {
		t.logger.Errorf("error renaming object: %v", err)
		_ = t.store.DeleteLFSObjectByOid(t.ctx, t.dbx, t.repo.ID(), pointer.Oid)
		return err
	}

	return nil
}

// discard reads the rest of an upload the server refuses, so the session's
// next packet is the client's next command and not the refused content.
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

	obj, err := t.store.GetLFSObjectByOid(t.ctx, t.dbx, t.repo.ID(), oid)
	if err != nil {
		if errors.Is(err, db.ErrRecordNotFound) {
			return transfer.NewStatus(transfer.StatusNotFound, "object not found"), nil
		}
		t.logger.Errorf("error getting object: %v", err)
		return nil, err
	}

	if obj.Size != size {
		t.logger.Errorf("size mismatch: %d != %d", obj.Size, size)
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

	if err := l.dbx.TransactionContext(l.ctx, func(tx *db.Tx) error {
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

// FromPath implements transfer.LockBackend.
func (l *lfsLockBackend) FromPath(path string) (transfer.Lock, error) {
	if err := l.authorize(access.ReadOnlyAccess); err != nil {
		return nil, err
	}

	userID, ok := l.ownerID()
	if !ok {
		return nil, transfer.ErrNotFound
	}

	var lock LFSLock

	if err := l.dbx.TransactionContext(l.ctx, func(tx *db.Tx) error {
		var err error
		lock.lock, err = l.store.GetLFSLockForUserPath(l.ctx, tx, l.repo.ID(), userID, path)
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

	if err := l.dbx.TransactionContext(l.ctx, func(tx *db.Tx) error {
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
