package git

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/models"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/storage"
	"github.com/wyrd-company/gelato/pkg/store"
)

// objectPath is where the repository stores the object oid.
func (f *transferFixture) objectPath(oid string) string {
	return filepath.Join(f.root, "objects", filepath.FromSlash(lfs.Pointer{Oid: oid}.RelativePath()))
}

// storeFile writes content at the object's name, with no record.
func (f *transferFixture) storeFile(t *testing.T, oid, content string) {
	t.Helper()
	p := f.objectPath(oid)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// record records the object oid with the given size.
func (f *transferFixture) record(t *testing.T, oid string, size int) {
	t.Helper()
	if err := f.store.CreateLFSObject(f.ctx, f.dbx, f.repo.ID(), oid, int64(size)); err != nil {
		t.Fatal(err)
	}
}

// assertStored checks that the object is stored with content and recorded
// with its size, once, and that no incomplete upload is left behind.
func (f *transferFixture) assertStored(t *testing.T, content string) {
	t.Helper()
	oid := oidOf(content)
	if got, err := os.ReadFile(f.objectPath(oid)); err != nil || string(got) != content {
		t.Errorf("stored object = %q, %v; want %q", got, err, content)
	}
	obj, err := f.store.GetLFSObjectByOid(f.ctx, f.dbx, f.repo.ID(), oid)
	if err != nil || obj.Size != int64(len(content)) {
		t.Errorf("record = %+v, %v; want size %d", obj, err, len(content))
	}
	objs, err := f.store.GetLFSObjects(f.ctx, f.dbx, f.repo.ID())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, o := range objs {
		if o.Oid == oid {
			n++
		}
	}
	if n != 1 {
		t.Errorf("object recorded %d times, want once", n)
	}
	f.assertNoIncompleteUploads(t)
}

// writers are the callers who may write to the repository and reach an LFS
// transfer session over SSH: a user signed in with a plain key, and a user
// signed in with a certificate.
func (f *transferFixture) writers(t *testing.T) map[string]proto.User {
	t.Helper()
	return map[string]proto.User{
		"user":        f.user(t, "writer"),
		"certificate": certificateIdentity("certwriter", "repo:repo1:write"),
	}
}

// TestLFSTransferUploadRepairsObjects checks objects whose record and
// stored file disagree: a record with no file, a record of another size
// than the stored object (as an older version could make), and a stored
// file of another size than its record. Such an object is not offered,
// served or verified; an upload batch asks for it; and an upload by a user
// or a certificate identity with write access stores it and corrects its
// record.
func TestLFSTransferUploadRepairsObjects(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *transferFixture, data string)
	}{
		{"record with no file", func(t *testing.T, f *transferFixture, data string) {
			f.record(t, oidOf(data), len(data))
		}},
		{"record of another size", func(t *testing.T, f *transferFixture, data string) {
			f.record(t, oidOf(data), 999)
			f.storeFile(t, oidOf(data), data)
		}},
		{"file of another size", func(t *testing.T, f *transferFixture, data string) {
			f.record(t, oidOf(data), len(data))
			f.storeFile(t, oidOf(data), data[:3])
		}},
	} {
		f := newTransferFixture(t)
		reader := f.user(t, "reader")
		for who, writer := range f.writers(t) {
			t.Run(tc.name+"/"+who, func(t *testing.T) {
				data := "object for " + tc.name + " by " + who + "\n"
				oid, size := oidOf(data), len(data)
				tc.setup(t, f, data)

				got := f.session(t, reader, access.ReadOnlyAccess, lfs.OperationDownload,
					batchCmd(oid, size),
					getObject(oid),
					verifyObject(oid, size),
				)
				wantAnswer(t, "download batch", got[0], 200, oid+" "+strconv.Itoa(size)+" noop")
				wantAnswer(t, "get-object", got[1], 404, "")
				wantAnswer(t, "verify-object", got[2], 404, "")

				got = f.session(t, writer, access.ReadWriteAccess, lfs.OperationUpload,
					batchCmd(oid, size),
					putData(data),
					verifyObject(oid, size),
				)
				wantAnswer(t, "upload batch", got[0], 200, oid+" "+strconv.Itoa(size)+" upload")
				wantAnswer(t, "put-object", got[1], 200, "")
				wantAnswer(t, "verify-object", got[2], 200, "")
				f.assertStored(t, data)
			})
		}
	}
}

// TestLFSTransferUploadSkipsPresentObjects checks that uploading an object
// that is already present, by a user or a certificate identity with write
// access, succeeds and leaves it as it was.
func TestLFSTransferUploadSkipsPresentObjects(t *testing.T) {
	f := newTransferFixture(t)
	for who, writer := range f.writers(t) {
		t.Run(who, func(t *testing.T) {
			data := "present object for " + who + "\n"
			got := f.session(t, writer, access.ReadWriteAccess, lfs.OperationUpload,
				putData(data),
				batchCmd(oidOf(data), len(data)),
				putData(data),
				verifyObject(oidOf(data), len(data)),
			)
			wantAnswer(t, "first put-object", got[0], 200, "")
			wantAnswer(t, "upload batch", got[1], 200, oidOf(data)+" "+strconv.Itoa(len(data))+" noop")
			wantAnswer(t, "second put-object", got[2], 200, "")
			wantAnswer(t, "verify-object", got[3], 200, "")
			f.assertStored(t, data)
		})
	}
}

func listLocksForPath(path string) string {
	return pkt("list-lock\n") + pkt("path="+path+"\n") + flushPkt
}

// TestLFSTransferLocksHeldByOthers checks a path another user has locked: a
// writer's lock on it answers 409 naming the holder, as over HTTP, and
// listing locks by that path shows the lock to every caller who may read,
// as "theirs" to anyone but the holder. Callers are users signed in with a
// plain key and certificate identities.
func TestLFSTransferLocksHeldByOthers(t *testing.T) {
	f := newTransferFixture(t)
	lockID := strconv.FormatInt(f.takeLock(t, f.owner, "assets/held.bin"), 10)

	got := f.session(t, f.user(t, "writer"), access.ReadWriteAccess, lfs.OperationUpload,
		lockCmd("assets/held.bin"),
		listLocksForPath("assets/held.bin"),
	)
	wantAnswer(t, "lock", got[0], 409, "id="+lockID)
	wantAnswer(t, "lock", got[0], 409, "ownername=owner")
	wantAnswer(t, "list-lock by path", got[1], 200, "path "+lockID+" assets/held.bin")
	wantAnswer(t, "list-lock by path", got[1], 200, "owner "+lockID+" theirs")

	got = f.session(t, f.owner, access.ReadWriteAccess, lfs.OperationUpload, listLocksForPath("assets/held.bin"))
	wantAnswer(t, "list-lock by path, holder", got[0], 200, "owner "+lockID+" ours")

	readers := map[string]proto.User{
		"user":        f.user(t, "reader"),
		"certificate": certificateIdentity("certreader", "repo:repo1:read"),
		"anonymous":   nil,
	}
	for who, reader := range readers {
		got := f.session(t, reader, access.ReadOnlyAccess, lfs.OperationDownload, listLocksForPath("assets/held.bin"))
		wantAnswer(t, "list-lock by path, "+who, got[0], 200, "path "+lockID+" assets/held.bin")
	}
	if n := f.lockCount(t); n != 1 {
		t.Errorf("got %d locks, want only the owner's", n)
	}
}

// failingStorage is LFS storage whose writes fail before reading anything.
type failingStorage struct{ storage.Storage }

func (failingStorage) Put(string, io.Reader) (int64, error) {
	return 0, errors.New("disk unavailable")
}

// failingLookup is a store whose LFS object lookups fail.
type failingLookup struct{ store.Store }

func (failingLookup) GetLFSObjectByOid(context.Context, db.Handler, int64, string) (models.LFSObject, error) {
	return models.LFSObject{}, errors.New("database unavailable")
}

// TestLFSTransferUploadFailureKeepsSessionInStep checks that an upload that
// fails for a storage or database reason still reads the rest of the
// object, so the next command in the session is answered as sent, for a
// user signed in with a plain key and a certificate identity.
func TestLFSTransferUploadFailureKeepsSessionInStep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		breakIt func(t *testing.T, f *transferFixture)
	}{
		{"storage", func(t *testing.T, _ *transferFixture) {
			newStorage := newLFSStorage
			t.Cleanup(func() { newLFSStorage = newStorage })
			newLFSStorage = func(root string) storage.Storage { return failingStorage{newStorage(root)} }
		}},
		{"database", func(_ *testing.T, f *transferFixture) {
			f.ctx = store.WithContext(f.ctx, failingLookup{f.store})
		}},
	} {
		f := newTransferFixture(t)
		for who, writer := range f.writers(t) {
			t.Run(tc.name+"/"+who, func(t *testing.T) {
				broken := *f
				tc.breakIt(t, &broken)
				data := "object that cannot be stored\n" + strings.Repeat("x", 100)
				got := broken.session(t, writer, access.ReadWriteAccess, lfs.OperationUpload,
					putData(data),
					listLocks(),
				)
				wantAnswer(t, "put-object", got[0], 500, "internal error")
				wantAnswer(t, "list-lock", got[1], 200, "")
				wantAnswer(t, "quit", got[2], 200, "")
				f.assertNotStored(t, oidOf(data))
			})
		}
	}
}

// countingStorage is LFS storage that counts the bytes its writes read.
type countingStorage struct {
	storage.Storage
	n *int64
}

func (c countingStorage) Put(name string, r io.Reader) (int64, error) {
	n, err := c.Storage.Put(name, r)
	*c.n += n
	return n, err
}

// TestLFSTransferUploadSizeLimit checks lfs.max_object_bytes over SSH, for a
// user signed in with a plain key and a certificate identity: an upload
// batch naming a larger object is refused, an upload declaring a larger size
// is refused without storing anything, an upload sending more than it
// declares stores no more than one byte past the declared size, and the
// session stays in step after each.
func TestLFSTransferUploadSizeLimit(t *testing.T) {
	f := newTransferFixture(t)
	const limit = 16
	config.FromContext(f.ctx).LFS.MaxObjectBytes = limit
	var written int64
	newStorage := newLFSStorage
	t.Cleanup(func() { newLFSStorage = newStorage })
	newLFSStorage = func(root string) storage.Storage { return countingStorage{newStorage(root), &written} }

	for who, writer := range f.writers(t) {
		t.Run(who, func(t *testing.T) {
			written = 0
			atLimit := strings.Repeat(who[:1], limit)
			tooLarge := strings.Repeat(who[:1], 4*limit)
			declared := atLimit[:limit/2]
			got := f.session(t, writer, access.ReadWriteAccess, lfs.OperationUpload,
				batchCmd(oidOf(tooLarge), len(tooLarge)),
				putData(tooLarge),
				putObject(oidOf(declared), len(declared), tooLarge),
				putData(atLimit),
			)
			wantAnswer(t, "upload batch", got[0], 403, "error: forbidden: object is larger than this server accepts")
			wantAnswer(t, "put-object over the limit", got[1], 403, "error: forbidden: object is larger than this server accepts")
			wantAnswer(t, "put-object sending more than declared", got[2], 400, "")
			wantAnswer(t, "put-object at the limit", got[3], 200, "")
			f.assertNotStored(t, oidOf(tooLarge))
			f.assertNotStored(t, oidOf(declared))
			f.assertStored(t, atLimit)
			if want := int64(len(declared) + 1 + len(atLimit)); written > want {
				t.Errorf("wrote %d bytes to storage, want at most %d", written, want)
			}
		})
	}
}

// TestLFSTransferUploadSizeLimitAcknowledgesStoredObjects checks, for a user
// signed in with a plain key and a certificate identity, that an object
// already stored is acknowledged after lfs.max_object_bytes is lowered below
// its size: an upload batch answers noop and put-object succeeds. An object
// that is not stored is still refused.
func TestLFSTransferUploadSizeLimitAcknowledgesStoredObjects(t *testing.T) {
	f := newTransferFixture(t)
	for who, writer := range f.writers(t) {
		t.Run(who, func(t *testing.T) {
			config.FromContext(f.ctx).LFS.MaxObjectBytes = config.DefaultLFSMaxObjectBytes
			stored := strings.Repeat(who[:1], 64)
			other := strings.Repeat(who[:1]+"o", 32)
			got := f.session(t, writer, access.ReadWriteAccess, lfs.OperationUpload, putData(stored))
			wantAnswer(t, "put-object", got[0], 200, "")

			config.FromContext(f.ctx).LFS.MaxObjectBytes = 16
			got = f.session(t, writer, access.ReadWriteAccess, lfs.OperationUpload,
				batchCmd(oidOf(stored), len(stored)),
				putData(stored),
				batchCmd(oidOf(other), len(other)),
			)
			wantAnswer(t, "upload batch, stored object", got[0], 200, oidOf(stored)+" 64 noop")
			wantAnswer(t, "put-object, stored object", got[1], 200, "")
			wantAnswer(t, "upload batch, object not stored", got[2], 403, "error: forbidden: object is larger than this server accepts")
			f.assertStored(t, stored)
		})
	}
}
