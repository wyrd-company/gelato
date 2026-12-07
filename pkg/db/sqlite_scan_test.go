package db

import (
	"database/sql"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSQLiteScan(t *testing.T) {
	ctx := t.Context()
	dbx, err := Open(ctx, "sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbx.Close() })

	t.Run("mixed row destinations", func(t *testing.T) {
		// Use the column types and scan destinations of LFS objects, webhook
		// events, repository changes and access tokens.
		if _, err := dbx.ExecContext(ctx, `CREATE TABLE scan_values (
			size INTEGER, event INTEGER, name TEXT, active BOOLEAN,
			repo_id INTEGER, new_name TEXT, created_at DATETIME, expires_at DATETIME
		)`); err != nil {
			t.Fatal(err)
		}
		const insert = `INSERT INTO scan_values VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
		const stamp = "2026-12-07 10:12:13.123456"
		if _, err := dbx.ExecContext(ctx, insert, int64(math.MaxInt64), 1, "répertoire", true, 0, "", stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if _, err := dbx.ExecContext(ctx, insert, int64(0), 0, "", false, nil, nil, stamp, nil); err != nil {
			t.Fatal(err)
		}

		type scanValues struct {
			Size      int64          `db:"size"`
			Event     int            `db:"event"`
			Name      string         `db:"name"`
			Active    bool           `db:"active"`
			RepoID    sql.NullInt64  `db:"repo_id"`
			NewName   sql.NullString `db:"new_name"`
			CreatedAt time.Time      `db:"created_at"`
			ExpiresAt sql.NullTime   `db:"expires_at"`
		}
		var got []scanValues
		if err := dbx.SelectContext(ctx, &got, "SELECT * FROM scan_values ORDER BY size DESC"); err != nil {
			t.Fatal(err)
		}
		wantTime := time.Date(2026, time.December, 7, 10, 12, 13, 123456000, time.UTC)
		want := []scanValues{
			{
				Size: math.MaxInt64, Event: 1, Name: "répertoire", Active: true,
				RepoID: sql.NullInt64{Valid: true}, NewName: sql.NullString{Valid: true},
				CreatedAt: wantTime, ExpiresAt: sql.NullTime{Time: wantTime, Valid: true},
			},
			{CreatedAt: wantTime},
		}
		if !slices.EqualFunc(got, want, func(got, want scanValues) bool {
			got.CreatedAt = got.CreatedAt.UTC()
			got.ExpiresAt.Time = got.ExpiresAt.Time.UTC()
			return got == want
		}) {
			t.Errorf("scanned rows = %+v, want %+v", got, want)
		}
	})

	t.Run("bool conversions", func(t *testing.T) {
		// The allow_keyless setting has TEXT affinity. Repository and user
		// flags have BOOLEAN affinity, which stores 0 and 1 as integers.
		for _, tc := range []struct {
			name    string
			value   any
			want    bool
			wantErr bool
		}{
			{name: "default setting", value: "true", want: true},
			{name: "enabled setting", value: "1", want: true},
			{name: "disabled setting", value: "0"},
			{name: "invalid text", value: "2", wantErr: true},
			{name: "invalid integer", value: int64(2), wantErr: true},
			{name: "null", wantErr: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var got bool
				err := dbx.GetContext(ctx, &got, "SELECT ? AS value", tc.value)
				if tc.wantErr {
					if err == nil || !strings.Contains(err.Error(), "Scan error on column") {
						t.Fatalf("scan %v into bool = %v, want a scan error", tc.value, err)
					}
					return
				}
				if err != nil || got != tc.want {
					t.Errorf("scan %#v into bool = %v, %v, want %v", tc.value, got, err, tc.want)
				}
			})
		}
	})
}
