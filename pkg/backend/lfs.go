package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/storage"
	"github.com/wyrd-company/gelato/pkg/store"
)

// StoreRepoMissingLFSObjects stores missing LFS objects for a repository.
func StoreRepoMissingLFSObjects(ctx context.Context, repo proto.Repository, dbx *db.DB, store store.Store, lfsClient lfs.Client) error {
	cfg := config.FromContext(ctx)
	repoID := strconv.FormatInt(repo.ID(), 10)
	lfsRoot := filepath.Join(cfg.DataPath, "lfs", repoID)

	// TODO: support S3 storage
	strg := storage.NewLocalStorage(lfsRoot)
	pointerChan := make(chan lfs.PointerBlob)
	errChan := make(chan error, 1)
	r, err := repo.Open()
	if err != nil {
		return err
	}

	go lfs.SearchPointerBlobs(ctx, r, pointerChan, errChan)

	download := func(pointers []lfs.Pointer) error {
		requested := make(map[string]lfs.Pointer, len(pointers))
		for _, p := range pointers {
			requested[p.Oid] = p
		}

		return lfsClient.Download(ctx, pointers, func(p lfs.Pointer, content io.ReadCloser, objectError error) error {
			if content != nil {
				defer content.Close() //nolint: errcheck
			}
			if objectError != nil {
				return objectError
			}

			// The LFS server names the objects it returns. Store only an
			// object that was asked for, under the ID and size from the
			// repository's own pointer, and only if its content matches.
			want, ok := requested[p.Oid]
			if !ok || !want.IsValid() {
				return fmt.Errorf("%w: %q", errUnrequestedLFSObject, p.Oid)
			}
			return storeLFSObject(ctx, dbx, store, strg, repo.ID(), want, content)
		})
	}

	var batch []lfs.Pointer
	for pointer := range pointerChan {
		obj, err := store.GetLFSObjectByOid(ctx, dbx, repo.ID(), pointer.Oid)
		if err != nil && !errors.Is(err, db.ErrRecordNotFound) {
			return db.WrapError(err)
		}

		exist, err := strg.Exists(path.Join("objects", pointer.RelativePath()))
		if err != nil {
			return err
		}

		if exist && obj.ID == 0 {
			if err := store.CreateLFSObject(ctx, dbx, repo.ID(), pointer.Oid, pointer.Size); err != nil {
				return db.WrapError(err)
			}
		} else {
			batch = append(batch, pointer.Pointer)
			// Limit batch requests to 20 objects
			if len(batch) >= 20 {
				if err := download(batch); err != nil {
					return err
				}

				batch = nil
			}
		}
	}

	if err, ok := <-errChan; ok {
		return err
	}

	return nil
}

var (
	// errUnrequestedLFSObject is returned when an LFS server returns an
	// object that was not asked for.
	errUnrequestedLFSObject = errors.New("LFS server returned an object that was not requested")
	// errLFSObjectMismatch is returned when an object's content does not
	// match its ID or size.
	errLFSObjectMismatch = errors.New("LFS object content does not match its ID")
)

// storeLFSObject records the object and writes its content to storage under
// its ID. If the content does not hash to the ID or has another size, the
// object is neither stored nor recorded.
func storeLFSObject(ctx context.Context, dbx *db.DB, store store.Store, strg storage.Storage, repoID int64, p lfs.Pointer, content io.Reader) error {
	name := path.Join("objects", p.RelativePath())
	return dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		if err := store.CreateLFSObject(ctx, tx, repoID, p.Oid, p.Size); err != nil {
			return db.WrapError(err)
		}

		hash := sha256.New()
		n, err := strg.Put(name, io.TeeReader(content, hash))
		if err == nil && (n != p.Size || hex.EncodeToString(hash.Sum(nil)) != p.Oid) {
			err = fmt.Errorf("%w: %s", errLFSObjectMismatch, p.Oid)
		}
		if err != nil {
			// The object was missing before this download, so what is at
			// its name now is this download's.
			if derr := strg.Delete(name); derr != nil && !errors.Is(derr, fs.ErrNotExist) {
				err = errors.Join(err, derr)
			}
			return err
		}
		return nil
	})
}
