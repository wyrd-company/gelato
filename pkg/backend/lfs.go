package backend

import (
	"context"
	"crypto/rand"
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
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/storage"
	"github.com/wyrd-company/gelato/pkg/store"
)

// newLFSClient makes the client for an LFS endpoint. Tests replace it.
var newLFSClient = lfs.NewClient

// FetchMirrorLFSObjects fetches the LFS objects repo is missing from the LFS
// endpoint recorded in its configuration. It does nothing when LFS is off or
// the repository has no endpoint. The endpoint may predate the check at
// import, so it is checked against policy first.
func (d *Backend) FetchMirrorLFSObjects(ctx context.Context, repo proto.Repository, policy ssrf.GitRemotePolicy) error {
	if !d.cfg.LFS.Enabled {
		return nil
	}

	r, err := repo.Open()
	if err != nil {
		return err
	}
	rcfg, err := r.Config()
	if err != nil {
		return fmt.Errorf("reading git config: %w", err)
	}
	endpoint := rcfg.Section("lfs").Option("url")
	if endpoint == "" {
		return nil
	}

	if _, err := ssrf.ValidateGitRemote(endpoint, policy); err != nil {
		return fmt.Errorf("lfs endpoint not allowed: %w", err)
	}
	rules, err := urlRewriteRules(ctx, r.Path, true)
	if err != nil {
		return err
	}
	if err := refuseRewrittenURLs(rules, endpoint); err != nil {
		return fmt.Errorf("lfs endpoint not allowed: %w", err)
	}
	ep, err := lfs.NewEndpoint(endpoint)
	if err != nil {
		return fmt.Errorf("lfs endpoint: %w", err)
	}
	client := newLFSClient(ep)
	if client == nil {
		return fmt.Errorf("unsupported lfs endpoint %s", redactRemote(endpoint))
	}

	return StoreRepoMissingLFSObjects(ctx, repo, d.db, d.store, client)
}

// lfsBatchSize is how many objects StoreRepoMissingLFSObjects asks an LFS
// server for at once.
const lfsBatchSize = 20

// missingLFSObject is an object to fetch, and whether it is already
// recorded (its content is missing from storage).
type missingLFSObject struct {
	pointer  lfs.Pointer
	recorded bool
}

// StoreRepoMissingLFSObjects fetches and stores the LFS objects a repository
// points to that are not in its LFS storage yet. An object that is stored
// and recorded is skipped. Any other is fetched, and stored and recorded only
// once its content matches its pointer: a stored file with no record is
// replaced, and an object recorded but not stored is stored without a second
// record.
func StoreRepoMissingLFSObjects(ctx context.Context, repo proto.Repository, dbx *db.DB, store store.Store, lfsClient lfs.Client) error {
	cfg := config.FromContext(ctx)
	repoID := strconv.FormatInt(repo.ID(), 10)
	lfsRoot := filepath.Join(cfg.DataPath, "lfs", repoID)

	// TODO: support S3 storage
	strg := storage.NewLocalStorage(lfsRoot)
	r, err := repo.Open()
	if err != nil {
		return err
	}

	// Cancelling on return stops the git commands of the pointer search
	// early. The search's last send on pointerChan does not watch the
	// context, so an early return can still leave that goroutine waiting
	// (an older limit of pkg/lfs).
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	pointerChan := make(chan lfs.PointerBlob)
	errChan := make(chan error, 1)
	go lfs.SearchPointerBlobs(ctx, r, pointerChan, errChan)

	download := func(objects []missingLFSObject) error {
		pointers := make([]lfs.Pointer, len(objects))
		requested := make(map[string]missingLFSObject, len(objects))
		for i, o := range objects {
			pointers[i] = o.pointer
			requested[o.pointer.Oid] = o
		}
		stored := make(map[string]bool, len(objects))

		err := lfsClient.Download(ctx, pointers, func(p lfs.Pointer, content io.ReadCloser, objectError error) error {
			if content != nil {
				defer content.Close() //nolint: errcheck
			}
			if objectError != nil {
				return objectError
			}

			// The LFS server names the objects it returns. Store only an
			// object that was asked for, once, under the ID and size from
			// the repository's own pointer, and only if its content matches.
			want, ok := requested[p.Oid]
			if !ok || !want.pointer.IsValid() {
				return fmt.Errorf("%w: %q", errUnrequestedLFSObject, p.Oid)
			}
			if stored[p.Oid] {
				return fmt.Errorf("%w: %q", errRepeatedLFSObject, p.Oid)
			}
			if err := storeLFSObject(ctx, dbx, store, strg, repo.ID(), want, content); err != nil {
				return err
			}
			stored[p.Oid] = true
			return nil
		})
		if err != nil {
			return err
		}

		// The fetch succeeds only if every object asked for was stored.
		for _, o := range objects {
			if !stored[o.pointer.Oid] {
				return fmt.Errorf("%w: %q", errMissingLFSObject, o.pointer.Oid)
			}
		}
		return nil
	}

	seen := make(map[string]bool)
	var batch []missingLFSObject
	for pointer := range pointerChan {
		if seen[pointer.Oid] {
			continue
		}
		seen[pointer.Oid] = true

		obj, err := store.GetLFSObjectByOid(ctx, dbx, repo.ID(), pointer.Oid)
		if err != nil && !errors.Is(err, db.ErrRecordNotFound) {
			return db.WrapError(err)
		}
		recorded := err == nil && obj.ID != 0

		exist, err := strg.Exists(path.Join("objects", pointer.RelativePath()))
		if err != nil {
			return err
		}

		// An object is present once it is stored and recorded. A stored
		// file with no record is left from a write that did not finish, so
		// it counts as missing and is replaced.
		if exist && recorded {
			continue
		}

		batch = append(batch, missingLFSObject{pointer: pointer.Pointer, recorded: recorded})
		if len(batch) >= lfsBatchSize {
			if err := download(batch); err != nil {
				return err
			}
			batch = nil
		}
	}

	if err, ok := <-errChan; ok {
		return err
	}

	// The last batch is usually not a full one.
	if len(batch) > 0 {
		return download(batch)
	}
	return nil
}

var (
	// errUnrequestedLFSObject is returned when an LFS server returns an
	// object that was not asked for.
	errUnrequestedLFSObject = errors.New("LFS server returned an object that was not requested")
	// errRepeatedLFSObject is returned when an LFS server returns an object
	// more than once in a fetch.
	errRepeatedLFSObject = errors.New("LFS server returned an object more than once")
	// errMissingLFSObject is returned when an LFS server does not return an
	// object that was asked for.
	errMissingLFSObject = errors.New("LFS server did not return a requested object")
	// errLFSObjectMismatch is returned when an object's content does not
	// match its ID or size.
	errLFSObjectMismatch = errors.New("LFS object content does not match its ID")
)

// storeLFSObject writes the object's content to a private staging file
// under incomplete/, with no database transaction open, and checks that it
// has the size and SHA-256 hash the pointer names. Only then does it record
// the object (unless it is already recorded) and rename the staging file to
// the object's name, in one short transaction. Until then nothing is at the
// object's name that was not there before, and a failure removes only the
// staging file.
func storeLFSObject(ctx context.Context, dbx *db.DB, store store.Store, strg storage.Storage, repoID int64, o missingLFSObject, content io.Reader) (err error) {
	p := o.pointer
	suffix := make([]byte, 12)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	staging := path.Join("incomplete", fmt.Sprintf("%s%x", p.Oid, suffix))
	published := false
	defer func() {
		if published {
			return
		}
		if derr := strg.Delete(staging); derr != nil && !errors.Is(derr, fs.ErrNotExist) {
			err = errors.Join(err, derr)
		}
	}()

	hash := sha256.New()
	n, err := strg.Put(staging, io.TeeReader(content, hash))
	if err != nil {
		return err
	}
	if n != p.Size || hex.EncodeToString(hash.Sum(nil)) != p.Oid {
		return fmt.Errorf("%w: %s", errLFSObjectMismatch, p.Oid)
	}

	return dbx.TransactionContext(ctx, func(tx *db.Tx) error {
		if !o.recorded {
			if err := store.CreateLFSObject(ctx, tx, repoID, p.Oid, p.Size); err != nil {
				return db.WrapError(err)
			}
		}
		if err := strg.Rename(staging, path.Join("objects", p.RelativePath())); err != nil {
			return err
		}
		published = true
		return nil
	})
}
