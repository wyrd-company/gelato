package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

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
