package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"charm.land/log/v2"
	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq" // postgres driver
	"github.com/wyrd-company/gelato/pkg/config"
	_ "modernc.org/sqlite" // sqlite driver
)

// DB is the interface for a Gelato database.
type DB struct {
	*sqlx.DB
	logger           *log.Logger
	sqliteWriteQueue chan struct{}
}

// Open opens a database connection.
func Open(ctx context.Context, driverName string, dsn string) (*DB, error) {
	db, err := sqlx.ConnectContext(ctx, driverName, dsn)
	if err != nil {
		return nil, err
	}

	d := &DB{
		DB: db,
	}
	if driverName == "sqlite" {
		d.sqliteWriteQueue = make(chan struct{}, 1)
	}

	if config.IsVerbose() {
		logger := log.FromContext(ctx).WithPrefix("db")
		d.logger = logger
	}

	return d, nil
}

// Close implements db.DB.
func (d *DB) Close() error {
	return d.DB.Close()
}

// Tx is a database transaction.
type Tx struct {
	*sqlx.Tx
	logger *log.Logger
}

// Transaction implements db.DB.
func (d *DB) Transaction(fn func(tx *Tx) error) error {
	return d.TransactionContext(context.Background(), fn)
}

// WriteTransactionContext runs a write transaction. It queues concurrent calls
// on the same SQLite pool before taking a connection, so they do not contend
// for SQLite's single writer lock. Reads can continue on other connections.
func (d *DB) WriteTransactionContext(ctx context.Context, fn func(tx *Tx) error) error {
	if d.sqliteWriteQueue != nil {
		select {
		case d.sqliteWriteQueue <- struct{}{}:
			defer func() { <-d.sqliteWriteQueue }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return d.TransactionContext(ctx, fn)
}

// TransactionContext implements db.DB.
func (d *DB) TransactionContext(ctx context.Context, fn func(tx *Tx) error) error {
	txx, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	tx := &Tx{txx, d.logger}
	if err := fn(tx); err != nil {
		return rollback(tx, err)
	}

	// The commit decides whether the work is kept. A transaction the
	// database already rolled back, as when ctx is cancelled while fn runs,
	// kept nothing, so it fails: a caller that changed files alongside the
	// rows must undo them.
	if err := tx.Commit(); err != nil {
		if errors.Is(err, sql.ErrTxDone) {
			return fmt.Errorf("transaction was rolled back: %w", errors.Join(err, context.Cause(ctx)))
		}
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

func rollback(tx *Tx, err error) error {
	if rerr := tx.Rollback(); rerr != nil {
		if errors.Is(rerr, sql.ErrTxDone) {
			return err
		}
		return fmt.Errorf("failed to rollback: %s: %w", err.Error(), rerr)
	}

	return err
}
