package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/test"
)

// lfsObject is the content of one LFS object and its pointer.
type lfsObject struct {
	content string
	pointer lfs.Pointer
}

func newLFSObject(content string) lfsObject {
	sum := sha256.Sum256([]byte(content))
	return lfsObject{content: content, pointer: lfs.Pointer{Oid: hex.EncodeToString(sum[:]), Size: int64(len(content))}}
}

// repositoryWithLFSPointers creates a repository whose main branch holds a
// pointer file for each object.
func repositoryWithLFSPointers(t *testing.T, be *Backend, name string, objects []lfsObject) proto.Repository {
	t.Helper()

	admin, err := be.CreateUser(context.Background(), name+"-owner", proto.UserOptions{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := be.CreateRepository(context.Background(), name, admin, proto.RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string, len(objects))
	for i, o := range objects {
		files[fmt.Sprintf("object-%02d.bin", i)] = o.pointer.String()
	}
	test.CommitFilesToBareRepository(t, be.repoPath(name), files)
	return repo
}

// fakeLFSClient answers download requests with the objects answer returns
// for each requested pointer.
type fakeLFSClient struct {
	requested []lfs.Pointer
	answer    func(requested lfs.Pointer) (lfs.Pointer, string)
	// body, when set, supplies the content instead of answer's string.
	body func(requested lfs.Pointer) io.ReadCloser
	// omit leaves out the objects it names; repeat returns them twice.
	omit, repeat map[string]bool
	// failAfter, when above zero, makes the object after that many fail.
	failAfter int
}

func (c *fakeLFSClient) Download(_ context.Context, objects []lfs.Pointer, callback lfs.DownloadCallback) error {
	c.requested = append(c.requested, objects...)
	served := 0
	for _, p := range objects {
		if c.omit[p.Oid] {
			continue
		}
		if c.failAfter > 0 && served == c.failAfter {
			return callback(p, nil, errors.New("object not available"))
		}
		times := 1
		if c.repeat[p.Oid] {
			times = 2
		}
		for range times {
			got, content := c.answer(p)
			body := io.NopCloser(strings.NewReader(content))
			if c.body != nil {
				body = c.body(p)
			}
			if err := callback(got, body, nil); err != nil {
				return err
			}
		}
		served++
	}
	return nil
}

func (c *fakeLFSClient) Upload(context.Context, []lfs.Pointer, lfs.UploadCallback) error {
	return errors.New("not supported")
}

// storedLFSFiles lists the files under the repository's LFS folder, relative
// to it.
func storedLFSFiles(t *testing.T, cfg *config.Config, repo proto.Repository) []string {
	t.Helper()

	root := filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID(), 10))
	var files []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files
}

// lfsBatch is the number of objects StoreRepoMissingLFSObjects requests at
// once; a full batch is what makes it ask.
const lfsBatch = 20

func lfsObjects(prefix string, n int) []lfsObject {
	objects := make([]lfsObject, n)
	for i := range objects {
		objects[i] = newLFSObject(fmt.Sprintf("%s object %d\n", prefix, i))
	}
	return objects
}

// TestStoreRepoMissingLFSObjectsStoresRequestedObjects checks that objects
// the LFS server returns as asked are stored under their IDs.
func TestStoreRepoMissingLFSObjectsStoresRequestedObjects(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("good", lfsBatch)
	repo := repositoryWithLFSPointers(t, be, "lfs-good", objects)
	byOid := make(map[string]lfsObject, len(objects))
	for _, o := range objects {
		byOid[o.pointer.Oid] = o
	}

	client := &fakeLFSClient{answer: func(p lfs.Pointer) (lfs.Pointer, string) { return p, byOid[p.Oid].content }}
	if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client); err != nil {
		t.Fatalf("StoreRepoMissingLFSObjects() = %v", err)
	}
	if got := len(storedLFSFiles(t, cfg, repo)); got != len(objects) {
		t.Errorf("stored %d objects, want %d", got, len(objects))
	}
	for _, o := range objects {
		if _, err := be.store.GetLFSObjectByOid(be.ctx, be.db, repo.ID(), o.pointer.Oid); err != nil {
			t.Errorf("object %s not recorded: %v", o.pointer.Oid, err)
		}
	}
}

// TestStoreRepoMissingLFSObjectsRefusesOtherObjects checks that an object
// the LFS server returns is stored only when it is one that was asked for,
// under its ID, with content that matches the ID. Anything else fails the
// fetch and is not stored or recorded.
func TestStoreRepoMissingLFSObjectsRefusesOtherObjects(t *testing.T) {
	other := newLFSObject("an object nobody asked for\n")

	for _, tc := range []struct {
		name   string
		answer func(objects map[string]lfsObject) func(lfs.Pointer) (lfs.Pointer, string)
	}{
		{"ID that is not an object ID", func(map[string]lfsObject) func(lfs.Pointer) (lfs.Pointer, string) {
			return func(p lfs.Pointer) (lfs.Pointer, string) {
				return lfs.Pointer{Oid: "not-an-object-id", Size: 4}, "data"
			}
		}},
		{"path as an ID", func(map[string]lfsObject) func(lfs.Pointer) (lfs.Pointer, string) {
			return func(p lfs.Pointer) (lfs.Pointer, string) {
				return lfs.Pointer{Oid: "../../../../repos/x", Size: 4}, "data"
			}
		}},
		{"object that was not asked for", func(map[string]lfsObject) func(lfs.Pointer) (lfs.Pointer, string) {
			return func(lfs.Pointer) (lfs.Pointer, string) { return other.pointer, other.content }
		}},
		{"content that does not match the ID", func(map[string]lfsObject) func(lfs.Pointer) (lfs.Pointer, string) {
			return func(p lfs.Pointer) (lfs.Pointer, string) { return p, strings.Repeat("x", int(p.Size)) }
		}},
		{"size that does not match", func(objects map[string]lfsObject) func(lfs.Pointer) (lfs.Pointer, string) {
			return func(p lfs.Pointer) (lfs.Pointer, string) { return p, objects[p.Oid].content + "more" }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, cfg := newImportBackend(t)
			objects := lfsObjects("asked", lfsBatch)
			repo := repositoryWithLFSPointers(t, be, "lfs-other", objects)
			byOid := make(map[string]lfsObject, len(objects))
			for _, o := range objects {
				byOid[o.pointer.Oid] = o
			}

			client := &fakeLFSClient{answer: tc.answer(byOid)}
			if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client); err == nil {
				t.Error("StoreRepoMissingLFSObjects() succeeded, want an error")
			}
			if len(client.requested) == 0 {
				t.Fatal("no objects were requested")
			}
			if files := storedLFSFiles(t, cfg, repo); len(files) != 0 {
				t.Errorf("stored %q, want nothing", files)
			}
			if _, err := os.Stat(filepath.Join(cfg.DataPath, "repos", "x")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("file outside the LFS folder: %v", err)
			}
			objs, err := be.store.GetLFSObjects(be.ctx, be.db, repo.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(objs) != 0 {
				t.Errorf("recorded %d objects, want none", len(objs))
			}
		})
	}
}

// answerWith returns a fake LFS server answer that returns each requested
// object with its content.
func answerWith(objects []lfsObject) func(lfs.Pointer) (lfs.Pointer, string) {
	byOid := make(map[string]lfsObject, len(objects))
	for _, o := range objects {
		byOid[o.pointer.Oid] = o
	}
	return func(p lfs.Pointer) (lfs.Pointer, string) { return p, byOid[p.Oid].content }
}

// requestedOids returns the IDs a fake LFS client was asked for, in order.
func requestedOids(c *fakeLFSClient) []string {
	oids := make([]string, len(c.requested))
	for i, p := range c.requested {
		oids[i] = p.Oid
	}
	return oids
}

// TestStoreRepoMissingLFSObjectsFetchesEveryMissingObject checks that every
// missing object is requested and stored, including a last batch of fewer
// than a full batch.
func TestStoreRepoMissingLFSObjectsFetchesEveryMissingObject(t *testing.T) {
	for _, n := range []int{3, lfsBatch + 1} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			be, cfg := newImportBackend(t)
			objects := lfsObjects("every", n)
			repo := repositoryWithLFSPointers(t, be, "lfs-every", objects)

			client := &fakeLFSClient{answer: answerWith(objects)}
			if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client); err != nil {
				t.Fatalf("StoreRepoMissingLFSObjects() = %v", err)
			}
			if got := len(client.requested); got != n {
				t.Errorf("requested %d objects, want %d", got, n)
			}
			if got := len(storedLFSFiles(t, cfg, repo)); got != n {
				t.Errorf("stored %d objects, want %d", got, n)
			}
			recorded, err := be.store.GetLFSObjects(be.ctx, be.db, repo.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(recorded) != n {
				t.Errorf("recorded %d objects, want %d", len(recorded), n)
			}
		})
	}
}

// TestStoreRepoMissingLFSObjectsSkipsStoredObjects checks that a second
// fetch, with every object already stored and recorded, asks the LFS server
// for nothing and succeeds.
func TestStoreRepoMissingLFSObjectsSkipsStoredObjects(t *testing.T) {
	be, _ := newImportBackend(t)
	objects := lfsObjects("stored", lfsBatch+1)
	repo := repositoryWithLFSPointers(t, be, "lfs-stored", objects)

	first := &fakeLFSClient{answer: answerWith(objects)}
	if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, first); err != nil {
		t.Fatalf("first StoreRepoMissingLFSObjects() = %v", err)
	}

	second := &fakeLFSClient{answer: answerWith(objects)}
	if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, second); err != nil {
		t.Errorf("second StoreRepoMissingLFSObjects() = %v, want nil", err)
	}
	if len(second.requested) != 0 {
		t.Errorf("second fetch requested %d objects, want none", len(second.requested))
	}
}

// TestStoreRepoMissingLFSObjectsRefetchesMissingFile checks that an object
// that is recorded but missing from storage is fetched and stored again,
// without a second record.
func TestStoreRepoMissingLFSObjectsRefetchesMissingFile(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("refetch", lfsBatch+1)
	repo := repositoryWithLFSPointers(t, be, "lfs-refetch", objects)

	if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, &fakeLFSClient{answer: answerWith(objects)}); err != nil {
		t.Fatalf("first StoreRepoMissingLFSObjects() = %v", err)
	}
	stored := storedLFSFiles(t, cfg, repo)
	if len(stored) == 0 {
		t.Fatal("first fetch stored nothing")
	}
	recordedBefore, err := be.store.GetLFSObjects(be.ctx, be.db, repo.ID())
	if err != nil {
		t.Fatal(err)
	}
	lost := stored[0]
	root := filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID(), 10))
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(lost))); err != nil {
		t.Fatal(err)
	}

	client := &fakeLFSClient{answer: answerWith(objects)}
	if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client); err != nil {
		t.Fatalf("StoreRepoMissingLFSObjects() after losing a file = %v, want nil", err)
	}
	if got := requestedOids(client); len(got) != 1 || got[0] != path.Base(lost) {
		t.Errorf("requested %v, want only %s", got, path.Base(lost))
	}
	if got := len(storedLFSFiles(t, cfg, repo)); got != len(stored) {
		t.Errorf("stored %d objects, want %d", got, len(stored))
	}
	recorded, err := be.store.GetLFSObjects(be.ctx, be.db, repo.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(recorded) != len(recordedBefore) {
		t.Errorf("recorded %d objects, want %d", len(recorded), len(recordedBefore))
	}
}

// TestStoreRepoMissingLFSObjectsReplacesUnrecordedFile checks that a stored
// file with no record, left by a write that did not finish, counts as
// missing: the object is fetched again, and stored and recorded only once
// its content matches the pointer.
func TestStoreRepoMissingLFSObjectsReplacesUnrecordedFile(t *testing.T) {
	for _, tc := range []struct {
		name     string
		leftover func(o lfsObject) string
	}{
		{"partial content", func(o lfsObject) string { return o.content[:len(o.content)/2] }},
		{"other content of the same size", func(o lfsObject) string { return strings.Repeat("x", len(o.content)) }},
		{"matching content", func(o lfsObject) string { return o.content }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, cfg := newImportBackend(t)
			objects := lfsObjects("leftover", 3)
			repo := repositoryWithLFSPointers(t, be, "lfs-leftover", objects)

			left := objects[1]
			root := filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID(), 10))
			leftPath := filepath.Join(root, "objects", filepath.FromSlash(left.pointer.RelativePath()))
			if err := os.MkdirAll(filepath.Dir(leftPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(leftPath, []byte(tc.leftover(left)), 0o644); err != nil { //nolint:gosec
				t.Fatal(err)
			}

			client := &fakeLFSClient{answer: answerWith(objects)}
			if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client); err != nil {
				t.Fatalf("StoreRepoMissingLFSObjects() = %v", err)
			}
			if got := requestedOids(client); !slices.Contains(got, left.pointer.Oid) {
				t.Errorf("requested %v, want it to include the unrecorded object %s", got, left.pointer.Oid)
			}
			got, err := os.ReadFile(leftPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != left.content {
				t.Errorf("stored content = %q, want %q", got, left.content)
			}
			recorded, err := be.store.GetLFSObjects(be.ctx, be.db, repo.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(recorded) != len(objects) {
				t.Errorf("recorded %d objects, want %d", len(recorded), len(objects))
			}
		})
	}
}

// TestStoreRepoMissingLFSObjectsRefusesWrongSize checks that an object whose
// content matches its ID but not the size in the repository's pointer is
// neither stored nor recorded.
func TestStoreRepoMissingLFSObjectsRefusesWrongSize(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("sized", lfsBatch)
	content := make(map[string]string, len(objects))
	for i := range objects {
		content[objects[i].pointer.Oid] = objects[i].content
		// The pointer names one byte more than the content has.
		objects[i].pointer.Size++
	}
	repo := repositoryWithLFSPointers(t, be, "lfs-sized", objects)

	client := &fakeLFSClient{answer: func(p lfs.Pointer) (lfs.Pointer, string) { return p, content[p.Oid] }}
	if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client); err == nil {
		t.Error("StoreRepoMissingLFSObjects() succeeded, want an error")
	}
	if len(client.requested) == 0 {
		t.Fatal("no objects were requested")
	}
	if files := storedLFSFiles(t, cfg, repo); len(files) != 0 {
		t.Errorf("stored %q, want nothing", files)
	}
	recorded, err := be.store.GetLFSObjects(be.ctx, be.db, repo.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 0 {
		t.Errorf("recorded %d objects, want none", len(recorded))
	}
}

// TestStoreRepoMissingLFSObjectsAsksForEachObjectOnce checks that an object
// two pointer files name is requested and recorded once.
func TestStoreRepoMissingLFSObjectsAsksForEachObjectOnce(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("once", lfsBatch)
	repo := repositoryWithLFSPointers(t, be, "lfs-once", objects)
	// A second pointer file for the first object, with different bytes (an
	// extra line), so it is a different blob naming the same object.
	test.CommitToBareRepository(t, be.repoPath("lfs-once"), "again.bin", objects[0].pointer.String()+"ext-0-note x\n")

	client := &fakeLFSClient{answer: answerWith(objects)}
	if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client); err != nil {
		t.Fatalf("StoreRepoMissingLFSObjects() = %v", err)
	}
	if got := len(client.requested); got != len(objects) {
		t.Errorf("requested %d objects, want %d (each once)", got, len(objects))
	}
	if got := len(storedLFSFiles(t, cfg, repo)); got != len(objects) {
		t.Errorf("stored %d objects, want %d", got, len(objects))
	}
}

// lfsObjectPath is where the object for p is stored for repo.
func lfsObjectPath(cfg *config.Config, repo proto.Repository, p lfs.Pointer) string {
	return filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID(), 10), "objects", filepath.FromSlash(p.RelativePath()))
}

// pausedLFSDownload starts fetching repo's one object o from an LFS server
// that sends the object's content only as the test supplies it. send passes
// the next part of the content and returns once the fetch has read it;
// finish ends the content and returns the fetch's result.
func pausedLFSDownload(t *testing.T, be *Backend, repo proto.Repository, o lfsObject) (send func(string), finish func() error) {
	t.Helper()

	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	client := &fakeLFSClient{answer: answerWith([]lfsObject{o}), body: func(lfs.Pointer) io.ReadCloser { return pr }}
	done := make(chan error, 1)
	go func() { done <- StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client) }()

	// A pipe write returns once the reader has taken the bytes. The fetch
	// must take them; if it ends or stalls first, the test fails.
	send = func(b string) {
		t.Helper()
		wrote := make(chan error, 1)
		go func() { _, err := pw.Write([]byte(b)); wrote <- err }()
		select {
		case err := <-wrote:
			if err != nil {
				t.Fatal(err)
			}
		case err := <-done:
			t.Fatalf("fetch ended before it read the object: %v", err)
		case <-time.After(30 * time.Second):
			t.Fatal("fetch did not read the object within 30s")
		}
	}
	finish = func() error {
		t.Helper()
		_ = pw.Close()
		select {
		case err := <-done:
			return err
		case <-time.After(30 * time.Second):
			t.Fatal("fetch did not end within 30s of the object's end")
			return nil
		}
	}
	return send, finish
}

// TestStoreRepoMissingLFSObjectsPublishesOnlyVerifiedObjects checks that,
// while an object is being downloaded, nothing is at the object's name: the
// object becomes readable there only once its size and hash are checked.
// The object here is recorded but missing from storage, the case in which
// readers would serve whatever is at that name.
func TestStoreRepoMissingLFSObjectsPublishesOnlyVerifiedObjects(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("paused", 1)
	o := objects[0]
	repo := repositoryWithLFSPointers(t, be, "lfs-paused", objects)
	if err := be.store.CreateLFSObject(be.ctx, be.db, repo.ID(), o.pointer.Oid, o.pointer.Size); err != nil {
		t.Fatal(err)
	}

	send, finish := pausedLFSDownload(t, be, repo, o)
	half := len(o.content) / 2
	send(o.content[:half])
	if _, err := os.Stat(lfsObjectPath(cfg, repo, o.pointer)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("object's name during the download: %v, want nothing there", err)
	}
	send(o.content[half:])

	if err := finish(); err != nil {
		t.Fatalf("StoreRepoMissingLFSObjects() = %v", err)
	}
	got, err := os.ReadFile(lfsObjectPath(cfg, repo, o.pointer))
	if err != nil || string(got) != o.content {
		t.Errorf("stored object = %q, %v; want %q", got, err, o.content)
	}
}

// TestStoreRepoMissingLFSObjectsDownloadsOutsideTransaction checks that an
// object is downloaded and verified with no database transaction open, and
// that it is recorded and moved to its name together afterwards. While the
// download is paused midway, the fetch holds no database connection (a
// transaction holds one from its start, before it writes anything), another
// write to the database completes, no connection to the test's PostgreSQL
// database is in a transaction, and the object is neither recorded nor at
// its name.
func TestStoreRepoMissingLFSObjectsDownloadsOutsideTransaction(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("boundary", 1)
	o := objects[0]
	repo := repositoryWithLFSPointers(t, be, "lfs-boundary", objects)
	name := lfsObjectPath(cfg, repo, o.pointer)
	recorded := func() bool {
		t.Helper()
		_, err := be.store.GetLFSObjectByOid(be.ctx, be.db, repo.ID(), o.pointer.Oid)
		if err != nil && !errors.Is(err, db.ErrRecordNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}

	send, finish := pausedLFSDownload(t, be, repo, o)
	half := len(o.content) / 2
	send(o.content[:half])

	if n := be.db.Stats().InUse; n != 0 {
		t.Errorf("%d database connections in use during the download, want 0", n)
	}
	wrote := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(be.ctx, 10*time.Second)
		defer cancel()
		_, err := be.CreateUser(ctx, "writer", proto.UserOptions{})
		wrote <- err
	}()
	select {
	case err := <-wrote:
		if err != nil {
			t.Errorf("database write during the download: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Error("database write during the download did not finish within 15s")
	}
	if be.db.DriverName() == "postgres" {
		var open int
		if err := be.db.GetContext(be.ctx, &open, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND state LIKE 'idle in transaction%'`); err != nil {
			t.Fatal(err)
		}
		if open != 0 {
			t.Errorf("%d connections in a transaction during the download, want 0", open)
		}
	}
	if recorded() {
		t.Error("object recorded during the download")
	}
	if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("object's name during the download: %v, want nothing there", err)
	}

	send(o.content[half:])
	if err := finish(); err != nil {
		t.Fatalf("StoreRepoMissingLFSObjects() = %v", err)
	}
	if !recorded() {
		t.Error("object not recorded after the download")
	}
	if got, err := os.ReadFile(name); err != nil || string(got) != o.content {
		t.Errorf("stored object = %q, %v; want %q", got, err, o.content)
	}
}

// TestStoreRepoMissingLFSObjectsMismatchKeepsExistingFile checks that a
// download whose content does not match leaves a file already at the
// object's name as it was.
func TestStoreRepoMissingLFSObjectsMismatchKeepsExistingFile(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("kept", 1)
	o := objects[0]
	repo := repositoryWithLFSPointers(t, be, "lfs-kept", objects)
	name := lfsObjectPath(cfg, repo, o.pointer)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(o.content), 0o644); err != nil { //nolint:gosec
		t.Fatal(err)
	}

	client := &fakeLFSClient{answer: func(p lfs.Pointer) (lfs.Pointer, string) { return p, strings.Repeat("x", int(p.Size)) }}
	if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client); err == nil {
		t.Error("StoreRepoMissingLFSObjects() succeeded with content that does not match, want an error")
	}
	got, err := os.ReadFile(name)
	if err != nil || string(got) != o.content {
		t.Errorf("file at the object's name = %q, %v; want it unchanged (%q)", got, err, o.content)
	}
}

// TestStoreRepoMissingLFSObjectsRequiresEveryObjectOnce checks that a fetch
// fails when the LFS server leaves out an object that was asked for, or
// returns one twice.
func TestStoreRepoMissingLFSObjectsRequiresEveryObjectOnce(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		client     func(objects []lfsObject) *fakeLFSClient
	}{
		{"object left out", "did not return", func(objects []lfsObject) *fakeLFSClient {
			return &fakeLFSClient{answer: answerWith(objects), omit: map[string]bool{objects[1].pointer.Oid: true}}
		}},
		{"object returned twice", "more than once", func(objects []lfsObject) *fakeLFSClient {
			return &fakeLFSClient{answer: answerWith(objects), repeat: map[string]bool{objects[1].pointer.Oid: true}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, _ := newImportBackend(t)
			objects := lfsObjects("every", 3)
			repo := repositoryWithLFSPointers(t, be, "lfs-every", objects)
			err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, tc.client(objects))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("StoreRepoMissingLFSObjects() = %v, want an error saying %q", err, tc.want)
			}
		})
	}
}

// TestDeleteRepositoryRemovesLFSStorage checks that deleting a repository
// removes all of its LFS storage: stored and recorded objects, a stored file
// with no record, a staging file, and the directories that held them.
func TestDeleteRepositoryRemovesLFSStorage(t *testing.T) {
	be, cfg := newImportBackend(t)
	objects := lfsObjects("delete", 2)
	repo := repositoryWithLFSPointers(t, be, "lfs-delete", objects)
	other := repositoryWithLFSPointers(t, be, "lfs-keep", objects)
	for _, r := range []proto.Repository{repo, other} {
		if err := StoreRepoMissingLFSObjects(be.ctx, r, be.db, be.store, &fakeLFSClient{answer: answerWith(objects)}); err != nil {
			t.Fatal(err)
		}
	}

	root := filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID(), 10))
	unrecorded := newLFSObject("stored with no record\n")
	for _, name := range []string{
		filepath.Join("objects", filepath.FromSlash(unrecorded.pointer.RelativePath())),
		filepath.Join("incomplete", unrecorded.pointer.Oid+"0011"),
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(unrecorded.content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	admin, err := be.User(be.ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := be.DeleteRepository(proto.WithUserContext(be.ctx, admin), repo.Name()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("LFS storage of the deleted repository: %v, want it gone; holds %q", err, storedLFSFiles(t, cfg, repo))
	}
	if got := len(storedLFSFiles(t, cfg, other)); got != len(objects) {
		t.Errorf("the other repository holds %d LFS files, want %d", got, len(objects))
	}
}

// TestStoreRepoMissingLFSObjectsRepairsSizeMismatches checks objects whose
// record and stored file disagree with each other or with the pointer: a
// record of another size than the pointer's (as an older version could
// make), and a stored file of another size than its record. Each is fetched
// again, stored, and recorded once with the pointer's size.
func TestStoreRepoMissingLFSObjectsRepairsSizeMismatches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, be *Backend, repo proto.Repository, name string, o lfsObject)
	}{
		{"record of another size", func(t *testing.T, be *Backend, repo proto.Repository, name string, o lfsObject) {
			if err := be.store.CreateLFSObject(be.ctx, be.db, repo.ID(), o.pointer.Oid, 999); err != nil {
				t.Fatal(err)
			}
			writeFile(t, name, o.content)
		}},
		{"file of another size", func(t *testing.T, be *Backend, repo proto.Repository, name string, o lfsObject) {
			if err := be.store.CreateLFSObject(be.ctx, be.db, repo.ID(), o.pointer.Oid, o.pointer.Size); err != nil {
				t.Fatal(err)
			}
			writeFile(t, name, o.content[:3])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, cfg := newImportBackend(t)
			objects := lfsObjects("mismatch", 1)
			o := objects[0]
			repo := repositoryWithLFSPointers(t, be, "lfs-mismatch", objects)
			name := lfsObjectPath(cfg, repo, o.pointer)
			tc.setup(t, be, repo, name, o)

			client := &fakeLFSClient{answer: answerWith(objects)}
			if err := StoreRepoMissingLFSObjects(be.ctx, repo, be.db, be.store, client); err != nil {
				t.Fatalf("StoreRepoMissingLFSObjects() = %v", err)
			}
			if got := requestedOids(client); len(got) != 1 || got[0] != o.pointer.Oid {
				t.Errorf("requested %v, want %s", got, o.pointer.Oid)
			}
			if got, err := os.ReadFile(name); err != nil || string(got) != o.content {
				t.Errorf("stored object = %q, %v; want %q", got, err, o.content)
			}
			recorded, err := be.store.GetLFSObjects(be.ctx, be.db, repo.ID())
			if err != nil {
				t.Fatal(err)
			}
			if len(recorded) != 1 || recorded[0].Size != o.pointer.Size {
				t.Errorf("records = %+v, want one of size %d", recorded, o.pointer.Size)
			}
		})
	}
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
