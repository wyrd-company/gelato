package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/wyrd-company/gelato/pkg/access"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/certauth"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/lfs"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test/testdb"
	"golang.org/x/crypto/ssh"
	_ "modernc.org/sqlite"
)

// transferFixture is a migrated database of its own, of the kind the
// environment selects, with a public repository owned by "owner", in a
// context wired the way the SSH server wires it.
type transferFixture struct {
	ctx   context.Context
	be    *backend.Backend
	store store.Store
	dbx   *db.DB
	repo  proto.Repository
	owner proto.User
	// root is the repository's LFS storage.
	root string
}

func newTransferFixture(t *testing.T) *transferFixture {
	t.Helper()
	ctx := context.Background()
	dp := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataPath = dp
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	cfg.LFS.Enabled = true
	cfg.LFS.SSHEnabled = true
	ctx = config.WithContext(ctx, cfg)

	dbx := testdb.Open(ctx, t, cfg)
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	ctx = db.WithContext(ctx, dbx)
	datastore := database.New(ctx, dbx)
	ctx = store.WithContext(ctx, datastore)
	be := backend.New(ctx, cfg, dbx, datastore)
	ctx = backend.WithContext(ctx, be)

	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := be.CreateRepository(ctx, "repo1", owner, proto.RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}

	return &transferFixture{
		ctx:   ctx,
		be:    be,
		store: datastore,
		dbx:   dbx,
		repo:  repo,
		owner: owner,
		root:  filepath.Join(dp, "lfs", strconv.FormatInt(repo.ID(), 10)),
	}
}

func (f *transferFixture) user(t *testing.T, name string) proto.User {
	t.Helper()
	u, err := f.be.CreateUser(f.ctx, name, proto.UserOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// certificateIdentity returns the synthetic user an SSH certificate with
// the given principals logs in as. It has no row in the users table.
func certificateIdentity(name string, principals ...string) proto.User {
	return certauth.NewIdentity(&ssh.Certificate{
		KeyId:           name,
		ValidPrincipals: append([]string{"user:" + name}, principals...),
	})
}

// noAccessLevel leaves the access level out of the session's context.
const noAccessLevel access.AccessLevel = -1

// session runs one transfer session for user, with level access to the
// repository, sending the version command and then cmds. It returns the
// answer to each command after the version, in order, and the quit answer
// last.
func (f *transferFixture) session(t *testing.T, user proto.User, level access.AccessLevel, op string, cmds ...string) []answer {
	t.Helper()
	ctx := proto.WithUserContext(f.ctx, user)
	ctx = proto.WithRepositoryContext(ctx, f.repo)
	if level != noAccessLevel {
		ctx = access.WithContext(ctx, level)
	}

	in := pkt("version 1\n") + flushPkt + strings.Join(cmds, "") + pkt("quit\n")
	var out bytes.Buffer
	// The SSH server recovers a panicking session and closes it; report one
	// as a failure here instead of ending the test binary.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("transfer session panicked: %v", r)
		}
	}()
	if err := LFSTransfer(ctx, ServiceCommand{
		Stdin:  strings.NewReader(in),
		Stdout: &out,
		Stderr: io.Discard,
		Args:   []string{f.repo.Name(), op},
	}); err != nil {
		t.Fatalf("transfer session: %v", err)
	}

	answers := parseAnswers(t, out.String())
	if len(answers) != len(cmds)+2 {
		t.Fatalf("got %d answers, want %d (version, %d commands, quit): %q", len(answers), len(cmds)+2, len(cmds), out.String())
	}
	if answers[0].status != 200 {
		t.Fatalf("version: got %v", answers[0])
	}
	return answers[1:]
}

const (
	flushPkt = "0000"
	delimPkt = "0001"
)

func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

func oidOf(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func putObject(oid string, size int, data string) string {
	return pkt("put-object "+oid+"\n") + pkt(fmt.Sprintf("size=%d\n", size)) + delimPkt + pkt(data) + flushPkt
}

func putData(data string) string { return putObject(oidOf(data), len(data), data) }

func batchCmd(oid string, size int) string {
	return pkt("batch\n") + delimPkt + pkt(fmt.Sprintf("%s %d\n", oid, size)) + flushPkt
}

func getObject(oid string) string { return pkt("get-object "+oid+"\n") + flushPkt }

func verifyObject(oid string, size int) string {
	return pkt("verify-object "+oid+"\n") + pkt(fmt.Sprintf("size=%d\n", size)) + flushPkt
}

func lockCmd(path string) string {
	return pkt("lock\n") + pkt("path="+path+"\n") + pkt("refname=refs/heads/main\n") + flushPkt
}

func unlockCmd(id int64) string { return pkt(fmt.Sprintf("unlock %d\n", id)) + flushPkt }

func listLocks() string { return pkt("list-lock\n") + flushPkt }

// answer is the server's answer to one command: its status and the lines
// that follow it, without their newlines.
type answer struct {
	status int
	lines  []string
}

func (a answer) String() string { return fmt.Sprintf("%d %q", a.status, a.lines) }

func (a answer) has(line string) bool {
	for _, l := range a.lines {
		if l == line {
			return true
		}
	}
	return false
}

// parseAnswers splits the server's output into answers, after the
// capability advertisement that ends at the first flush.
func parseAnswers(t *testing.T, out string) []answer {
	t.Helper()
	var answers []answer
	advertised := false
	for len(out) > 0 {
		if len(out) < 4 {
			t.Fatalf("truncated packet %q", out)
		}
		n, err := strconv.ParseUint(out[:4], 16, 16)
		if err != nil {
			t.Fatalf("bad packet length in %q", out)
		}
		switch n {
		case 0:
			out = out[4:]
			advertised = true
			continue
		case 1:
			out = out[4:]
			continue
		}
		payload := strings.TrimSuffix(out[4:n], "\n")
		out = out[n:]
		if !advertised {
			continue
		}
		if code, ok := strings.CutPrefix(payload, "status "); ok {
			status, err := strconv.Atoi(code)
			if err != nil {
				t.Fatalf("bad status %q", payload)
			}
			answers = append(answers, answer{status: status})
			continue
		}
		if len(answers) == 0 {
			t.Fatalf("data before any status: %q", payload)
		}
		answers[len(answers)-1].lines = append(answers[len(answers)-1].lines, payload)
	}
	return answers
}

func wantAnswer(t *testing.T, what string, got answer, status int, line string) {
	t.Helper()
	if got.status != status || (line != "" && !got.has(line)) {
		t.Errorf("%s: got %v, want %d %q", what, got, status, line)
	}
}

// assertNotStored checks that oid is neither stored nor recorded, and that
// no incomplete upload is left behind.
func (f *transferFixture) assertNotStored(t *testing.T, oid string) {
	t.Helper()
	p := filepath.Join(f.root, "objects", lfs.Pointer{Oid: oid}.RelativePath())
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("object stored at %s: %v", p, err)
	}
	if _, err := f.store.GetLFSObjectByOid(f.ctx, f.dbx, f.repo.ID(), oid); err == nil {
		t.Errorf("object %s recorded in the database", oid)
	}
	f.assertNoIncompleteUploads(t)
}

func (f *transferFixture) assertNoIncompleteUploads(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.root, "incomplete"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("incomplete upload left behind: %s", e.Name())
	}
}

func (f *transferFixture) lockCount(t *testing.T) int {
	t.Helper()
	locks, err := f.store.GetLFSLocks(f.ctx, f.dbx, f.repo.ID(), 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	return len(locks)
}

func (f *transferFixture) takeLock(t *testing.T, user proto.User, path string) int64 {
	t.Helper()
	if err := f.store.CreateLFSLockForUser(f.ctx, f.dbx, f.repo.ID(), user.ID(), path, "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	lock, err := f.store.GetLFSLockForPath(f.ctx, f.dbx, f.repo.ID(), path)
	if err != nil {
		t.Fatal(err)
	}
	return lock.ID
}

// TestLFSTransferWritesNeedWriteAccess checks that callers who can only read
// the repository cannot store an object, take a lock or remove a lock, in a
// session opened for either operation: a user, an anonymous caller and a
// certificate identity. The commands after a refused upload are still
// answered, so a refusal leaves the session usable.
func TestLFSTransferWritesNeedWriteAccess(t *testing.T) {
	f := newTransferFixture(t)
	reader := f.user(t, "reader")
	// The reader holds a lock from when they could write.
	readerLock := f.takeLock(t, reader, "assets/reader.bin")
	ownerLock := f.takeLock(t, f.owner, "assets/owner.bin")

	callers := map[string]proto.User{
		"user":        reader,
		"anonymous":   nil,
		"certificate": certificateIdentity("certreader", "repo:repo1:read"),
	}
	data := "lfs object\n"
	for name, user := range callers {
		for _, op := range []string{lfs.OperationDownload, lfs.OperationUpload} {
			t.Run(name+"/"+op, func(t *testing.T) {
				got := f.session(t, user, access.ReadOnlyAccess, op,
					putData(data),
					lockCmd("assets/new.bin"),
					unlockCmd(readerLock),
					unlockCmd(ownerLock),
				)
				wantAnswer(t, "put-object", got[0], 403, "error: forbidden: write access required")
				wantAnswer(t, "lock", got[1], 403, "error: forbidden: write access required")
				if name == "user" {
					wantAnswer(t, "unlock own lock", got[2], 403, "error: forbidden: write access required")
				} else {
					wantAnswer(t, "unlock", got[2], 404, "")
				}
				wantAnswer(t, "unlock another's lock", got[3], 404, "")
				wantAnswer(t, "quit", got[4], 200, "")
				f.assertNotStored(t, oidOf(data))
				if n := f.lockCount(t); n != 2 {
					t.Errorf("got %d locks, want the 2 taken before", n)
				}
			})
		}
	}
}

// TestLFSTransferReadsNeedReadAccess checks that a caller with no access to
// the repository, or a session with no access level, is refused every
// command, reads included.
func TestLFSTransferReadsNeedReadAccess(t *testing.T) {
	f := newTransferFixture(t)
	data := "lfs object\n"
	writer := f.session(t, f.owner, access.AdminAccess, lfs.OperationUpload, putData(data))
	wantAnswer(t, "put-object", writer[0], 200, "")
	f.takeLock(t, f.owner, "assets/owner.bin")

	for name, level := range map[string]access.AccessLevel{"no access": access.NoAccess, "no access level": noAccessLevel} {
		t.Run(name, func(t *testing.T) {
			got := f.session(t, f.user(t, strings.ReplaceAll(name, " ", "-")), level, lfs.OperationDownload,
				batchCmd(oidOf(data), len(data)),
				getObject(oidOf(data)),
				verifyObject(oidOf(data), len(data)),
				listLocks(),
			)
			for i, what := range []string{"batch", "get-object", "verify-object", "list-lock"} {
				wantAnswer(t, what, got[i], 403, "error: forbidden: read access required")
			}
		})
	}
}

// TestLFSTransferWritersStoreObjectsAndLock checks that a user with write
// access stores objects and takes, lists and removes their own locks, and
// that a lock is "ours" only to the user who holds it.
func TestLFSTransferWritersStoreObjectsAndLock(t *testing.T) {
	f := newTransferFixture(t)
	writer := f.user(t, "writer")
	data := "lfs object\n"

	got := f.session(t, writer, access.ReadWriteAccess, lfs.OperationUpload,
		batchCmd(oidOf(data), len(data)),
		putData(data),
		verifyObject(oidOf(data), len(data)),
		lockCmd("assets/writer.bin"),
	)
	wantAnswer(t, "batch", got[0], 200, oidOf(data)+" 11 upload")
	wantAnswer(t, "put-object", got[1], 200, "")
	wantAnswer(t, "verify-object", got[2], 200, "")
	wantAnswer(t, "lock", got[3], 201, "path=assets/writer.bin")
	f.assertNoIncompleteUploads(t)

	lock, err := f.store.GetLFSLockForPath(f.ctx, f.dbx, f.repo.ID(), "assets/writer.bin")
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(lock.ID, 10)

	got = f.session(t, writer, access.ReadWriteAccess, lfs.OperationUpload, listLocks())
	wantAnswer(t, "list-lock by the holder", got[0], 200, "owner "+id+" ours")
	got = f.session(t, f.owner, access.AdminAccess, lfs.OperationUpload, listLocks())
	wantAnswer(t, "list-lock by another user", got[0], 200, "owner "+id+" theirs")

	got = f.session(t, f.user(t, "reader"), access.ReadOnlyAccess, lfs.OperationDownload,
		batchCmd(oidOf(data), len(data)),
		getObject(oidOf(data)),
		listLocks(),
	)
	wantAnswer(t, "batch", got[0], 200, oidOf(data)+" 11 download")
	wantAnswer(t, "get-object", got[1], 200, "lfs object")
	wantAnswer(t, "list-lock", got[2], 200, "path "+id+" assets/writer.bin")

	got = f.session(t, writer, access.ReadWriteAccess, lfs.OperationUpload, unlockCmd(lock.ID))
	wantAnswer(t, "unlock", got[0], 200, "id="+id)
	if n := f.lockCount(t); n != 0 {
		t.Errorf("got %d locks after unlock, want 0", n)
	}
}

// TestLFSTransferLocksNeedAStoredUser checks callers who may write but have
// no user in the database: an anonymous caller (with anonymous write access)
// and a certificate identity. They store objects, but a lock belongs to a
// stored user, so their locks are refused with a clear message, and they
// cannot remove another user's lock.
func TestLFSTransferLocksNeedAStoredUser(t *testing.T) {
	f := newTransferFixture(t)
	ownerLock := f.takeLock(t, f.owner, "assets/owner.bin")

	callers := map[string]proto.User{
		"anonymous":         nil,
		"certificate":       certificateIdentity("certwriter", "repo:repo1:write"),
		"admin certificate": certificateIdentity("certadmin", "role:admin"),
	}
	for name, user := range callers {
		t.Run(name, func(t *testing.T) {
			data := "object for " + name + "\n"
			got := f.session(t, user, access.ReadWriteAccess, lfs.OperationUpload,
				putData(data),
				lockCmd("assets/"+strings.ReplaceAll(name, " ", "-")+".bin"),
				listLocks(),
				unlockCmd(ownerLock),
			)
			wantAnswer(t, "put-object", got[0], 200, "")
			wantAnswer(t, "lock", got[1], 403, "error: forbidden: locks need a user account on this server")
			wantAnswer(t, "list-lock", got[2], 200, "owner "+strconv.FormatInt(ownerLock, 10)+" theirs")
			wantAnswer(t, "unlock another's lock", got[3], 404, "")
			if _, err := f.store.GetLFSObjectByOid(f.ctx, f.dbx, f.repo.ID(), oidOf(data)); err != nil {
				t.Errorf("object not recorded: %v", err)
			}
			if n := f.lockCount(t); n != 1 {
				t.Errorf("got %d locks, want only the owner's", n)
			}
		})
	}
}

// TestLFSTransferRemovesIncompleteUploads checks that an upload that does not
// complete leaves no file behind: content that does not match its object ID
// or size, and a session that ends in the middle of the content.
func TestLFSTransferRemovesIncompleteUploads(t *testing.T) {
	f := newTransferFixture(t)
	data := "lfs object\n"

	got := f.session(t, f.owner, access.AdminAccess, lfs.OperationUpload,
		putObject(oidOf("other content\n"), len(data), data),
		putObject(oidOf(data), len(data)+1, data),
	)
	wantAnswer(t, "put-object, wrong content", got[0], 400, "")
	wantAnswer(t, "put-object, wrong size", got[1], 400, "")
	f.assertNotStored(t, oidOf("other content\n"))
	f.assertNotStored(t, oidOf(data))

	// The session ends partway through the content.
	ctx := proto.WithUserContext(f.ctx, f.owner)
	ctx = proto.WithRepositoryContext(ctx, f.repo)
	ctx = access.WithContext(ctx, access.AdminAccess)
	in := pkt("version 1\n") + flushPkt + pkt("put-object "+oidOf(data)+"\n") + pkt("size=11\n") + delimPkt + pkt("lfs ")
	_ = LFSTransfer(ctx, ServiceCommand{
		Stdin:  strings.NewReader(in),
		Stdout: io.Discard,
		Stderr: io.Discard,
		Args:   []string{f.repo.Name(), lfs.OperationUpload},
	})
	f.assertNotStored(t, oidOf(data))
}

// TestLFSTransferServesOnlyRecordedObjects checks a file stored with no
// record, as an upload that did not finish can leave: it is not offered or
// served, a reader's batch records nothing for it whatever size the reader
// names, and a writer's upload replaces it.
func TestLFSTransferServesOnlyRecordedObjects(t *testing.T) {
	f := newTransferFixture(t)
	data := "lfs object\n"
	oid := oidOf(data)
	p := filepath.Join(f.root, "objects", lfs.Pointer{Oid: oid}.RelativePath())
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("lfs"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := f.session(t, f.user(t, "reader"), access.ReadOnlyAccess, lfs.OperationDownload,
		batchCmd(oid, 999),
		batchCmd(oid, len(data)),
		getObject(oid),
	)
	wantAnswer(t, "batch", got[0], 200, oid+" 999 noop")
	wantAnswer(t, "batch", got[1], 200, oid+" 11 noop")
	wantAnswer(t, "get-object", got[2], 404, "")
	if _, err := f.store.GetLFSObjectByOid(f.ctx, f.dbx, f.repo.ID(), oid); err == nil {
		t.Fatal("a reader's batch recorded the object")
	}

	got = f.session(t, f.owner, access.AdminAccess, lfs.OperationUpload,
		batchCmd(oid, len(data)),
		putData(data),
	)
	wantAnswer(t, "batch", got[0], 200, oid+" 11 upload")
	wantAnswer(t, "put-object", got[1], 200, "")
	obj, err := f.store.GetLFSObjectByOid(f.ctx, f.dbx, f.repo.ID(), oid)
	if err != nil || obj.Size != int64(len(data)) {
		t.Fatalf("recorded object: %+v, %v; want size %d", obj, err, len(data))
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != data {
		t.Fatalf("stored file: %q, %v", b, err)
	}
}

// TestLFSTransferUploadBatchNeedsWriteAccess checks that a batch in a
// session opened for upload needs write access, for a user signed in with a
// plain key, an anonymous caller and a certificate identity who may only
// read: it is refused, whatever the object.
func TestLFSTransferUploadBatchNeedsWriteAccess(t *testing.T) {
	f := newTransferFixture(t)
	data := "lfs object\n"
	writer := f.session(t, f.owner, access.AdminAccess, lfs.OperationUpload, putData(data))
	wantAnswer(t, "put-object", writer[0], 200, "")

	callers := map[string]proto.User{
		"user":        f.user(t, "reader"),
		"anonymous":   nil,
		"certificate": certificateIdentity("certreader", "repo:repo1:read"),
	}
	for name, user := range callers {
		t.Run(name, func(t *testing.T) {
			got := f.session(t, user, access.ReadOnlyAccess, lfs.OperationUpload,
				batchCmd(oidOf(data), len(data)),
				batchCmd(oidOf("new object\n"), len("new object\n")),
			)
			wantAnswer(t, "batch, stored object", got[0], 403, "error: forbidden: write access required")
			wantAnswer(t, "batch, new object", got[1], 403, "error: forbidden: write access required")
		})
	}
}

// TestLFSTransferLockLookupsNeedReadAccess checks that looking a lock up by
// ID or by path needs read access to the repository: a user who holds a
// lock from when they had access, and a certificate identity, get no lock
// from either lookup, and listing locks by path is refused in a session.
func TestLFSTransferLockLookupsNeedReadAccess(t *testing.T) {
	f := newTransferFixture(t)
	former := f.user(t, "former")
	formerLock := f.takeLock(t, former, "assets/former.bin")
	f.takeLock(t, f.owner, "assets/owner.bin")

	callers := map[string]proto.User{
		"user":        former,
		"certificate": certificateIdentity("certformer", "repo:other:read"),
	}
	for name, user := range callers {
		t.Run(name, func(t *testing.T) {
			ctx := proto.WithUserContext(f.ctx, user)
			ctx = proto.WithRepositoryContext(ctx, f.repo)
			transfer := &lfsTransfer{
				ctx:    ctx,
				cfg:    config.FromContext(ctx),
				dbx:    f.dbx,
				store:  f.store,
				logger: log.New(io.Discard),
				repo:   f.repo,
				access: access.NoAccess,
			}
			locks := transfer.LockBackend(nil)
			if lock, err := locks.FromID(strconv.FormatInt(formerLock, 10)); lock != nil || !errors.Is(err, errReadAccess) {
				t.Errorf("FromID() = %v, %v; want no lock and %v", lock, err, errReadAccess)
			}
			for _, path := range []string{"assets/former.bin", "assets/owner.bin"} {
				if lock, err := locks.FromPath(path); lock != nil || !errors.Is(err, errReadAccess) {
					t.Errorf("FromPath(%q) = %v, %v; want no lock and %v", path, lock, err, errReadAccess)
				}
			}

			got := f.session(t, user, access.NoAccess, lfs.OperationDownload,
				listLocksForPath("assets/former.bin"),
				listLocksForPath("assets/owner.bin"),
			)
			wantAnswer(t, "list-lock by path, own lock", got[0], 403, "error: forbidden: read access required")
			wantAnswer(t, "list-lock by path, another's lock", got[1], 403, "error: forbidden: read access required")
		})
	}
}
