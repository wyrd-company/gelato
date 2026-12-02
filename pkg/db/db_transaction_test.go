package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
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
		err := dbx.WriteTransactionContext(waitCtx, func(*Tx) error {
			return errors.New("queued writer ran while the first writer was active")
		})
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Errorf("waiting writer returned %v, want its own deadline error", err)
		}
	})

	secondAttempt, secondReady := make(chan struct{}), make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		close(secondAttempt)
		secondDone <- dbx.WriteTransactionContext(ctx, func(tx *Tx) error {
			close(secondReady)
			_, err := tx.ExecContext(ctx, "INSERT INTO writes VALUES (2)")
			return err
		})
	}()
	<-secondAttempt

	var count int
	if err := dbx.GetContext(ctx, &count, "SELECT COUNT(*) FROM writes"); err != nil || count != 0 {
		t.Errorf("read during the first transaction = %d, %v, want 0 rows", count, err)
	}
	select {
	case <-secondReady:
		t.Error("second writer entered before the first transaction committed")
	case <-time.After(50 * time.Millisecond):
	}
	finishFirst()

	for _, result := range []<-chan error{firstDone, secondDone} {
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("write transaction: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("writer did not finish after releasing the first transaction")
		}
	}
	if err := dbx.GetContext(ctx, &count, "SELECT COUNT(*) FROM writes"); err != nil || count != 2 {
		t.Errorf("read after both transactions = %d, %v, want 2 rows", count, err)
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
