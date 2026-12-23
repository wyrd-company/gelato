package backend

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/lfsobject"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/ssrf"
	"github.com/wyrd-company/gelato/pkg/storage"
	"github.com/wyrd-company/gelato/pkg/store"
)

// newLFSClient makes the client for an LFS endpoint. Tests replace it.
var newLFSClient = lfs.NewClient

// SetLFSClientForTesting makes the backend build its LFS clients with build
// until the returned function is called. It lets tests in other packages
// serve LFS objects from a local server.
func SetLFSClientForTesting(build func(lfs.Endpoint) lfs.Client) (restore func()) {
	orig := newLFSClient
	newLFSClient = build
	return func() { newLFSClient = orig }
}

// FetchMirrorLFSObjects fetches the LFS objects repo is missing from the LFS
// endpoint recorded in its configuration. It does nothing when LFS is off or
// the repository has no endpoint. The endpoint may predate the check at
// import, so it is checked against policy first. Object failures are
// reported after storing the objects the server could provide.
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

	if _, err := ssrf.ValidateGitRemote(ctx, endpoint, policy); err != nil {
		return fmt.Errorf("lfs endpoint not allowed: %w", err)
	}
	rules, err := urlRewriteRules(ctx, r.Path)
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

	return storeRepoMissingLFSObjects(ctx, repo, d.db, d.store, client, true)
}

// lfsBatchSize is how many objects StoreRepoMissingLFSObjects asks an LFS
// server for at once.
const lfsBatchSize = 20

// StoreRepoMissingLFSObjects fetches and stores the LFS objects a repository
// points to that are not in its LFS storage yet. An object that is present
// (see lfsobject.Lookup) with its pointer's size is skipped. Any other is
// fetched, and stored and recorded only once its content matches its
// pointer: a stored file with no record or of another size is replaced, and
// a record of another size is corrected.
func StoreRepoMissingLFSObjects(ctx context.Context, repo proto.Repository, dbx *db.DB, store store.Store, lfsClient lfs.Client) error {
	return storeRepoMissingLFSObjects(ctx, repo, dbx, store, lfsClient, false)
}

func storeRepoMissingLFSObjects(ctx context.Context, repo proto.Repository, dbx *db.DB, store store.Store, lfsClient lfs.Client, continueOnObjectError bool) (err error) {
	cfg := config.FromContext(ctx)

	// TODO: support S3 storage
	strg := storage.NewLocalStorage(lfsobject.Root(cfg.DataPath, repo.ID()))
	r, err := repo.Open()
	if err != nil {
		return err
	}

	// Cancelling on return stops the pointer search, its git commands
	// included, when this returns before reading every pointer.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	pointerChan := make(chan lfs.PointerBlob)
	errChan := make(chan error, 1)
	go lfs.SearchPointerBlobs(ctx, r, pointerChan, errChan)

	var objectErrors []error
	defer func() {
		if len(objectErrors) > 0 {
			err = errors.Join(append(objectErrors, err)...)
		}
	}()
	reportObjectError := func(oid string, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		err = fmt.Errorf("LFS object %q: %w", oid, err)
		if !continueOnObjectError {
			return err
		}
		objectErrors = append(objectErrors, err)
		return nil
	}

	download := func(pointers []lfs.Pointer) error {
		requested := make(map[string]lfs.Pointer, len(pointers))
		for _, p := range pointers {
			requested[p.Oid] = p
		}
		handled := make(map[string]bool, len(pointers))

		err := lfsClient.Download(ctx, pointers, func(p lfs.Pointer, content io.ReadCloser, objectError error) error {
			if content != nil {
				defer content.Close() //nolint: errcheck
			}
			if err := ctx.Err(); err != nil {
				return err
			}

			// The LFS server names the objects it returns. Store only an
			// object that was asked for, once, under the ID and size from
			// the repository's own pointer, and only if its content matches.
			want, ok := requested[p.Oid]
			if !ok || !want.IsValid() {
				return reportObjectError(p.Oid, errUnrequestedLFSObject)
			}
			if handled[p.Oid] {
				return reportObjectError(p.Oid, errRepeatedLFSObject)
			}
			handled[p.Oid] = true
			if objectError == nil {
				objectError = storeLFSObject(ctx, dbx, store, strg, repo.ID(), want, content)
			}
			if objectError != nil {
				return reportObjectError(p.Oid, objectError)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		// Report omitted objects as well as the failures already reported
		// by the callback.
		for _, p := range pointers {
			if !handled[p.Oid] {
				if err := reportObjectError(p.Oid, errMissingLFSObject); err != nil {
					return err
				}
			}
		}
		return nil
	}

	seen := make(map[string]bool)
	var batch []lfs.Pointer
	for pointer := range pointerChan {
		if seen[pointer.Oid] {
			continue
		}
		seen[pointer.Oid] = true

		state, err := lfsobject.Lookup(ctx, dbx, store, strg, repo.ID(), pointer.Oid)
		if err != nil {
			return err
		}

		// An object is present once it is recorded with the pointer's size
		// and stored with that size. Anything else, a stored file with no
		// record included, counts as missing and is replaced.
		if state.Present && state.Record.Size == pointer.Size {
			continue
		}

		batch = append(batch, pointer.Pointer)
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
	// The search may have stopped early because ctx ended; then it has not
	// found every pointer, and nothing is complete.
	if err := ctx.Err(); err != nil {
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

// storeLFSObject stores the object's content once it matches its pointer;
// see lfsobject.Store.
func storeLFSObject(ctx context.Context, dbx *db.DB, store store.Store, strg storage.Storage, repoID int64, p lfs.Pointer, content io.Reader) error {
	_, err := lfsobject.Store(ctx, dbx, store, strg, repoID, p.Oid, p.Size, 0, content)
	if errors.Is(err, lfsobject.ErrMismatch) {
		return errLFSObjectMismatch
	}
	return err
}
