package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"charm.land/log/v2"
	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq" // postgres driver
	"github.com/wyrd-company/gelato/pkg/config"
	_ "modernc.org/sqlite" // sqlite driver
)

// DB is a Gelato database. Use ExecContext for standalone writes and a
// write transaction for writes that return rows.
type DB struct {
	*sqlx.DB
	logger           *log.Logger
	sqliteWriteQueue chan struct{}
}

// Open opens a database connection. The driver's own error for a data source
// it cannot read would repeat it, with any password in it.
func Open(ctx context.Context, driverName string, dsn string) (*DB, error) {
	if err := config.CheckDataSource(driverName, dsn); err != nil {
		return nil, fmt.Errorf("the data source %w", err)
	}
	if driverName == "sqlite" {
		dsn = sqliteWriteDSN(dsn)
	}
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

	if config.FromContext(ctx).IsVerbose() {
		logger := log.FromContext(ctx).WithPrefix("db")
		d.logger = logger
	}

	return d, nil
}

// Acquire SQLite's write lock before the first statement. A deferred
// transaction that already holds a read lock may fail to upgrade without
// invoking the busy handler.
func sqliteWriteDSN(dsn string) string {
	if dsn == "" {
		dsn = "file:"
	} else if strings.HasPrefix(dsn, "?") {
		// The driver treats a leading question mark as part of the filename.
		dsn = "file:" + url.PathEscape(dsn)
	}
	path, query, _ := strings.Cut(dsn, "?")
	params, err := url.ParseQuery(query)
	if err != nil {
		// Let the driver report malformed options.
		return dsn
	}
	switch strings.ToLower(params.Get("_txlock")) {
	case "", "deferred":
		// The driver uses the first value. Keep the other options verbatim.
		dsn = path + "?_txlock=immediate"
		if query != "" {
			dsn += "&" + query
		}
		return dsn
	default:
		return dsn
	}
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

// Transaction runs a transaction that may write with a background context.
func (d *DB) Transaction(fn func(tx *Tx) error) error {
	return d.TransactionContext(context.Background(), fn)
}

// WriteTransactionContext runs a write transaction using the same queue as
// TransactionContext.
func (d *DB) WriteTransactionContext(ctx context.Context, fn func(tx *Tx) error) error {
	return d.TransactionContext(ctx, fn)
}

// TransactionContext runs a transaction that may write. SQLite writers queue
// before taking a connection, leaving other connections available to readers.
// Use the supplied Tx for statements inside fn.
func (d *DB) TransactionContext(ctx context.Context, fn func(tx *Tx) error) error {
	release, err := d.acquireWrite(ctx)
	if err != nil {
		return err
	}
	defer release()
	return d.transactionContext(ctx, nil, fn)
}

// acquireWrite serializes standalone statements and transactions on the
// same SQLite pool. The caller releases the slot after the write finishes.
func (d *DB) acquireWrite(ctx context.Context) (func(), error) {
	if d.sqliteWriteQueue == nil {
		return func() {}, nil
	}
	select {
	case d.sqliteWriteQueue <- struct{}{}:
		return func() { <-d.sqliteWriteQueue }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ReadTransactionContext runs a transaction for queries. On SQLite it skips
// the writer queue and uses a deferred BEGIN.
func (d *DB) ReadTransactionContext(ctx context.Context, fn func(tx *Tx) error) error {
	var opts *sql.TxOptions
	if d.sqliteWriteQueue != nil {
		opts = &sql.TxOptions{ReadOnly: true}
	}
	return d.transactionContext(ctx, opts, fn)
}

func (d *DB) transactionContext(ctx context.Context, opts *sql.TxOptions, fn func(tx *Tx) error) error {
	txx, err := d.DB.BeginTxx(ctx, opts)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	tx := &Tx{txx, d.logger}
	defer func() { _ = tx.Rollback() }()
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
