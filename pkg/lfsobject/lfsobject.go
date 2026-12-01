// Package lfsobject keeps a repository's stored LFS files and their database
// records consistent. An object is present only when it is recorded and its
// stored file has the recorded size; anything else counts as missing, and
// storing the object again repairs it.
package lfsobject

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"strconv"

	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/storage"
	"github.com/wyrd-company/gelato/pkg/store"
)

var (
	// ErrMismatch is returned when content does not hash to its object ID
	// or does not have the expected size.
	ErrMismatch = errors.New("object does not match its ID or size")
	// ErrTooLarge is returned when content is larger than the limit given.
	ErrTooLarge = errors.New("object is larger than this server accepts")
)

// Root returns the directory that holds the LFS storage of the repository
// with the given ID.
func Root(dataPath string, repoID int64) string {
	return filepath.Join(dataPath, "lfs", strconv.FormatInt(repoID, 10))
}

// ObjectName returns the name, in a repository's LFS storage, of the object
// with the given ID.
func ObjectName(oid string) string {
	return path.Join("objects", lfs.Pointer{Oid: oid}.RelativePath())
}

// State is what a repository holds of one object.
type State struct {
	// Record is the object's record; Recorded says whether there is one.
	Record   models.LFSObject
	Recorded bool
	// Present is true when the object is recorded and its stored file has
	// the recorded size.
	Present bool
}

// Lookup returns the state of the object oid in the repository whose LFS
// storage is strg.
func Lookup(ctx context.Context, h db.Handler, st store.Store, strg storage.Storage, repoID int64, oid string) (State, error) {
	var s State
	rec, err := st.GetLFSObjectByOid(ctx, h, repoID, oid)
	if errors.Is(err, db.ErrRecordNotFound) {
		return s, nil
	}
	if err != nil {
		return s, db.WrapError(err)
	}
	s.Record, s.Recorded = rec, true

	info, err := strg.Stat(ObjectName(oid))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.Present = info.Mode().IsRegular() && info.Size() == rec.Size
	return s, nil
}

// Store writes content to a private staging file in strg, with no database
// transaction open, and checks it: it must hash to oid, have size bytes when
// size is not negative, and have at most limit bytes when limit is above
// zero. No more than that is read. Only then, in one short transaction, does
// it record the object with the size received (replacing a record of another
// size) and rename the staging file to the object's name, so a record never
// exists for a file that is not in place. It succeeds only once that
// transaction commits, and returns the number of bytes stored.
//
// A failure before the rename removes the staging file and leaves the
// object's name and record as they were. A failure to commit after the
// rename leaves the verified file at the object's name with no record:
// the object is not present, and storing it again repairs it.
//
// The error wraps ErrTooLarge or ErrMismatch when the content is refused.
// Any other error is from content, storage or the database.
func Store(ctx context.Context, dbx *db.DB, st store.Store, strg storage.Storage, repoID int64, oid string, size, limit int64, content io.Reader) (_ int64, err error) {
	suffix := make([]byte, 12)
	if _, err := rand.Read(suffix); err != nil {
		return 0, err
	}
	staging := path.Join("incomplete", fmt.Sprintf("%s%x", oid, suffix))
	published := false
	defer func() {
		if published {
			return
		}
		if derr := strg.Delete(staging); derr != nil && !errors.Is(derr, fs.ErrNotExist) {
			err = errors.Join(err, derr)
		}
	}()

	// Read one byte past the most that can be right, so too much content is
	// noticed without storing all of it.
	most := int64(-1)
	if size >= 0 {
		most = size
	}
	if limit > 0 && (most < 0 || limit < most) {
		most = limit
	}
	// At math.MaxInt64 nothing longer could be read anyway.
	if most >= 0 && most < math.MaxInt64 {
		content = io.LimitReader(content, most+1)
	}

	hash := sha256.New()
	n, err := strg.Put(staging, io.TeeReader(content, hash))
	if err != nil {
		return 0, err
	}
	if limit > 0 && n > limit {
		return 0, fmt.Errorf("%w: %s", ErrTooLarge, oid)
	}
	if (size >= 0 && n != size) || hex.EncodeToString(hash.Sum(nil)) != oid {
		return 0, fmt.Errorf("%w: %s", ErrMismatch, oid)
	}

	// The record is written first, so on SQLite the transaction holds the
	// write lock from its first statement and concurrent uploads wait their
	// turn instead of failing when a read would turn into a write.
	tx, err := dbx.BeginTxx(ctx, nil)
	if err != nil {
		return 0, db.WrapError(err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := st.PutLFSObject(ctx, tx, repoID, oid, n); err != nil {
		return 0, db.WrapError(err)
	}
	if err := strg.Rename(staging, ObjectName(oid)); err != nil {
		return 0, err
	}
	published = true

	// Success needs the commit itself to succeed: a transaction the
	// database already rolled back, as when the request is cancelled, has
	// recorded nothing. The file then stays in place with no record. It
	// is not present, and the next store of the object repairs it; it is
	// not removed, as another store of the same object may have put it
	// there and committed.
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("recording object: %w", db.WrapError(err))
	}
	committed = true
	return n, nil
}

// RemoveStaging removes the staging files of every repository's LFS storage
// under dataPath, with their directories, and returns how many files it
// removed. A server calls it at startup, before it serves any upload, so
// the files it removes are left by a process that stopped mid-upload. It
// reads dataPath as a name, not a pattern, and stays inside it: it does not
// follow an LFS directory, repository directory or staging directory that
// is a symbolic link.
func RemoveStaging(dataPath string) (int, error) {
	root := filepath.Join(dataPath, "lfs")
	info, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, nil
	}
	repos, err := os.ReadDir(root)
	if err != nil {
		return 0, err
	}
	removed := 0
	var errs []error
	for _, repo := range repos {
		if !repo.IsDir() {
			continue
		}
		dir := filepath.Join(root, repo.Name(), "incomplete")
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
			continue
		}
		removed += len(entries)
	}
	return removed, errors.Join(errs...)
}
