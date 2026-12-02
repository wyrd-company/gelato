package lfsobject

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/db"
	"github.com/wyrd-company/gelato/pkg/db/migrate"
	"github.com/wyrd-company/gelato/pkg/storage"
	"github.com/wyrd-company/gelato/pkg/store"
	"github.com/wyrd-company/gelato/pkg/store/database"
	"github.com/wyrd-company/gelato/pkg/test/testdb"
)

// storeFixture is a migrated database of the kind the environment selects,
// with one repository, and that repository's LFS storage.
type storeFixture struct {
	dbx    *db.DB
	st     store.Store
	repoID int64
	root   string
}

func newStoreFixture(t *testing.T) *storeFixture {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	ctx := config.WithContext(context.Background(), cfg)
	dbx := testdb.Open(ctx, t, cfg)
	if err := migrate.Migrate(ctx, dbx); err != nil {
		t.Fatal(err)
	}
	st := database.New(ctx, dbx)
	if err := st.CreateRepo(ctx, dbx, "repo", 0, "", "", false, false, false); err != nil {
		t.Fatal(err)
	}
	repo, err := st.GetRepoByName(ctx, dbx, "repo")
	if err != nil {
		t.Fatal(err)
	}
	return &storeFixture{dbx: dbx, st: st, repoID: repo.ID, root: Root(cfg.DataPath, repo.ID)}
}

func oidOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// renameHook is LFS storage that runs after after each rename.
type renameHook struct {
	storage.Storage
	after func()
}

func (r renameHook) Rename(oldName, newName string) error {
	err := r.Storage.Rename(oldName, newName)
	r.after()
	return err
}

// TestStoreSucceedsOnlyOnceRecorded checks that Store reports success only
// when the transaction recording the object commits. Here the request is
// cancelled after the object's file is in place and the database has rolled
// the transaction back: Store returns an error, the object is not present,
// and storing it again makes it present.
func TestStoreSucceedsOnlyOnceRecorded(t *testing.T) {
	f := newStoreFixture(t)
	content := "object whose request ends\n"
	oid := oidOf(content)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	strg := renameHook{storage.NewLocalStorage(f.root), func() {
		cancel()
		// Wait for database/sql to roll the transaction back and release
		// its connection.
		deadline := time.Now().Add(10 * time.Second)
		for f.dbx.Stats().InUse != 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}}
	n, err := Store(ctx, f.dbx, f.st, strg, f.repoID, oid, int64(len(content)), 0, strings.NewReader(content))
	if err == nil {
		t.Fatalf("Store() = %d, nil; want an error", n)
	}

	plain := storage.NewLocalStorage(f.root)
	state, err := Lookup(context.Background(), f.dbx, f.st, plain, f.repoID, oid)
	if err != nil {
		t.Fatal(err)
	}
	if state.Recorded || state.Present {
		t.Errorf("after the cancelled store: %+v, want not recorded or present", state)
	}

	if _, err := Store(context.Background(), f.dbx, f.st, plain, f.repoID, oid, int64(len(content)), 0, strings.NewReader(content)); err != nil {
		t.Fatalf("second Store() = %v", err)
	}
	state, err = Lookup(context.Background(), f.dbx, f.st, plain, f.repoID, oid)
	if err != nil || !state.Present {
		t.Errorf("after storing again: %+v, %v; want present", state, err)
	}
	if got, err := os.ReadFile(filepath.Join(f.root, filepath.FromSlash(ObjectName(oid)))); err != nil || string(got) != content {
		t.Errorf("stored object = %q, %v; want %q", got, err, content)
	}
	if entries, err := os.ReadDir(filepath.Join(f.root, "incomplete")); err == nil && len(entries) != 0 {
		t.Errorf("staging files left: %d", len(entries))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
