package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSQLiteWriteTransactionsWaitForRunningWriter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dbx, err := Open(ctx, "sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	if _, err := dbx.ExecContext(ctx, "CREATE TABLE writes (value INTEGER);"); err != nil {
		t.Fatal(err)
	}

	firstReady, releaseFirst := make(chan struct{}), make(chan struct{})
	finishFirst := sync.OnceFunc(func() { close(releaseFirst) })
	defer finishFirst()
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- dbx.WriteTransactionContext(ctx, func(tx *Tx) error {
			if _, err := tx.ExecContext(ctx, "INSERT INTO writes VALUES (1)"); err != nil {
				return err
			}
			close(firstReady)
			select {
			case <-releaseFirst:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-firstReady:
	case err := <-firstDone:
		t.Fatalf("first writer finished before holding the transaction open: %v", err)
	case <-ctx.Done():
		t.Fatal("first writer did not start")
	}

	t.Run("cancel a waiting writer", func(t *testing.T) {
		waitCtx, cancelWait := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancelWait()
		err := dbx.TransactionContext(waitCtx, func(*Tx) error {
			return errors.New("queued writer ran while the first writer was active")
		})
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Errorf("waiting writer returned %v, want its own deadline error", err)
		}
	})

	t.Run("cancel a waiting standalone statement", func(t *testing.T) {
		waitCtx, cancelWait := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancelWait()
		_, err := dbx.ExecContext(waitCtx, "INSERT INTO writes VALUES (99)")
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Errorf("waiting statement returned %v, want its own deadline error", err)
		}
	})

	secondAttempt, secondReady := make(chan struct{}), make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		close(secondAttempt)
		secondDone <- dbx.TransactionContext(ctx, func(tx *Tx) error {
			close(secondReady)
			_, err := tx.ExecContext(ctx, "INSERT INTO writes VALUES (2)")
			return err
		})
	}()
	<-secondAttempt
	standaloneDone := make(chan error, 1)
	go func() {
		_, err := dbx.ExecContext(ctx, "INSERT INTO writes VALUES (3)")
		standaloneDone <- err
	}()

	var count int
	err = dbx.ReadTransactionContext(ctx, func(tx *Tx) error {
		return tx.GetContext(ctx, &count, "SELECT COUNT(*) FROM writes")
	})
	if err != nil || count != 0 {
		t.Errorf("read during the first transaction = %d, %v, want 0 rows", count, err)
	}
	select {
	case <-secondReady:
		t.Error("second writer entered before the first transaction committed")
	case <-time.After(50 * time.Millisecond):
	}
	finishFirst()

	for _, result := range []<-chan error{firstDone, secondDone, standaloneDone} {
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("queued write: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("writer did not finish after releasing the first transaction")
		}
	}
	if err := dbx.GetContext(ctx, &count, "SELECT COUNT(*) FROM writes"); err != nil || count != 3 {
		t.Errorf("read after the writes = %d, %v, want 3 rows", count, err)
	}
}

func TestSQLiteWriteTransactionWaitsForExternalWriter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const timeout = 100 * time.Millisecond
	path := "file:" + filepath.Join(t.TempDir(), "test.db")
	dsn := path + "?_pragma=busy_timeout(100)&_pragma=foreign_keys(1)&_txlock=deferred"
	dbx, err := Open(ctx, "sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	if _, err := dbx.ExecContext(ctx, "CREATE TABLE writes (value INTEGER)"); err != nil {
		t.Fatal(err)
	}

	// A second pool bypasses the first pool's queue, like another process.
	other, err := Open(ctx, "sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	hold, err := other.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback() }()
	if _, err := hold.ExecContext(ctx, "INSERT INTO writes VALUES (1)"); err != nil {
		t.Fatal(err)
	}

	write := func(tx *Tx) error {
		var count int
		if err := tx.GetContext(ctx, &count, "SELECT COUNT(*) FROM writes"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO writes VALUES (?)", count+1)
		return err
	}
	start := time.Now()
	err = dbx.TransactionContext(ctx, func(tx *Tx) error {
		t.Error("write transaction reached its callback while another writer held the lock")
		return write(tx)
	})
	if elapsed := time.Since(start); elapsed < timeout {
		t.Errorf("write transaction returned after %s, want at least the busy timeout of %s", elapsed, timeout)
	}
	if err == nil || !strings.Contains(err.Error(), "SQLITE_BUSY") {
		t.Fatalf("write transaction returned %v, want SQLITE_BUSY after waiting", err)
	}
	if err := hold.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := dbx.TransactionContext(ctx, write); err != nil {
		t.Fatal(err)
	}
	var values []int
	if err := dbx.SelectContext(ctx, &values, "SELECT value FROM writes ORDER BY value"); err != nil {
		t.Fatal(err)
	}
	if len(values) != 2 || values[0] != 1 || values[1] != 2 {
		t.Errorf("values = %v, want [1 2]", values)
	}
}

// A transaction that the database rolls back because its context was
// cancelled, after its statements ran, is reported as failed, so the caller
// knows nothing was kept.
func TestTransactionRolledBackOnCancelFails(t *testing.T) {
	ctx := context.Background()
	dbx, err := Open(ctx, "sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })
	if _, err := dbx.ExecContext(ctx, "CREATE TABLE kept (name TEXT);"); err != nil {
		t.Fatal(err)
	}

	txCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	err = dbx.TransactionContext(txCtx, func(tx *Tx) error {
		if _, err := tx.ExecContext(txCtx, "INSERT INTO kept (name) VALUES ('row');"); err != nil {
			return err
		}
		// Cancel, and wait until the database has rolled the transaction
		// back, as happens when a request ends while it runs.
		cancel()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := tx.ExecContext(context.Background(), "SELECT 1;"); errors.Is(err, sql.ErrTxDone) {
				return nil
			}
			time.Sleep(time.Millisecond)
		}
		return errors.New("the transaction was not rolled back")
	})
	if err == nil {
		t.Fatal("TransactionContext = nil for a transaction that was rolled back, want an error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("TransactionContext = %v, want it to wrap %v", err, context.Canceled)
	}

	var n int
	if err := dbx.GetContext(ctx, &n, "SELECT COUNT(*) FROM kept;"); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d rows kept, want none", n)
	}
}
