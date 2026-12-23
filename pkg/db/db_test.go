package db

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenUnknownDriver(t *testing.T) {
	_, err := Open(context.TODO(), "invalid", "")
	if err == nil {
		t.Error("Open(invalid) => nil, want error")
	}
	if !strings.Contains(err.Error(), "unknown driver") {
		t.Errorf("Open(invalid) => %v, want error containing 'unknown driver'", err)
	}
}

func TestOpenSQLiteDataSources(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	const pragmas = "_pragma=busy_timeout(123)&_pragma=foreign_keys(1)"
	for _, tt := range []struct {
		name, dsn, wantDSN, file, wantErr string
	}{
		{name: "temporary", wantDSN: "file:?_txlock=immediate"},
		{name: "memory", dsn: ":memory:", wantDSN: ":memory:?_txlock=immediate"},
		{name: "leading question mark", dsn: "?literal.db", wantDSN: "file:%3Fliteral.db?_txlock=immediate", file: "?literal.db"},
		{name: "plain path with pragmas", dsn: "options.db?" + pragmas, wantDSN: "options.db?_txlock=immediate&" + pragmas, file: "options.db"},
		{name: "exclusive", dsn: "exclusive.db?_txlock=exclusive", wantDSN: "exclusive.db?_txlock=exclusive", file: "exclusive.db"},
		{name: "invalid mode", dsn: ":memory:?_txlock=invalid", wantDSN: ":memory:?_txlock=invalid", wantErr: "unknown _txlock"},
		{name: "malformed query", dsn: ":memory:?_txlock=%zz", wantDSN: ":memory:?_txlock=%zz", wantErr: "invalid URL escape"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := sqliteWriteDSN(tt.dsn); got != tt.wantDSN {
				t.Errorf("SQLite data source = %q, want %q", got, tt.wantDSN)
			}
			ctx := t.Context()
			dbx, err := Open(ctx, "sqlite", tt.dsn)
			if dbx != nil {
				t.Cleanup(func() { _ = dbx.Close() })
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Open = %v, want an error containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}

			if _, err := dbx.ExecContext(ctx, "CREATE TABLE sample (value INTEGER)"); err != nil {
				t.Fatal(err)
			}
			wantFile := tt.file
			if wantFile != "" {
				wantFile = filepath.Join(dir, wantFile)
			}
			var file string
			if err := dbx.GetContext(ctx, &file, "SELECT file FROM pragma_database_list WHERE name = 'main'"); err != nil || file != wantFile {
				t.Errorf("main database file = %q, %v, want %q", file, err, wantFile)
			}
			if tt.file == "options.db" {
				var timeout, foreignKeys int
				if err := dbx.GetContext(ctx, &timeout, "PRAGMA busy_timeout"); err != nil || timeout != 123 {
					t.Errorf("busy_timeout = %d, %v, want 123", timeout, err)
				}
				if err := dbx.GetContext(ctx, &foreignKeys, "PRAGMA foreign_keys"); err != nil || foreignKeys != 1 {
					t.Errorf("foreign_keys = %d, %v, want 1", foreignKeys, err)
				}
			}
		})
	}
}

// TestOpenDoesNotRepeatThePassword checks the error for a data source that the
// driver cannot read.
func TestOpenDoesNotRepeatThePassword(t *testing.T) {
	for _, dsn := range []string{"postgres://gelato:s3cret@db:54x2/gelato", "host=db password=a s3cret user=gelato"} {
		_, err := Open(context.Background(), "postgres", dsn)
		if err == nil {
			t.Fatal("Open() accepted the data source")
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("a password in %q", err)
		}
	}
}
