package migrate

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/wyrd-company/gelato/pkg/db"
)

const (
	optionalRepoOwnerName    = "optional repo owner"
	optionalRepoOwnerVersion = 4
)

// Let a repository have no owning user. A user authenticated by an OpenBao
// SSH certificate has no row in users, so the repository they create is
// stored with a NULL user_id. See wyrd-company/gelato#28.
var optionalRepoOwner = Migration{
	Name:    optionalRepoOwnerName,
	Version: optionalRepoOwnerVersion,
	Migrate: func(ctx context.Context, tx *db.Tx) error {
		switch tx.DriverName() {
		case "sqlite3", "sqlite":
			return setSqliteRepoOwnerRequired(ctx, tx, false)
		default:
			return migrateUp(ctx, tx, optionalRepoOwnerVersion, optionalRepoOwnerName)
		}
	},
	Rollback: func(ctx context.Context, tx *db.Tx) error {
		switch tx.DriverName() {
		case "sqlite3", "sqlite":
			// Give each unowned repository to the first admin, as migration 1
			// does for repositories it carries over, then require an owner.
			if _, err := tx.ExecContext(ctx, `UPDATE repos
				SET user_id = (SELECT id FROM users WHERE admin = true ORDER BY id LIMIT 1)
				WHERE user_id IS NULL`); err != nil {
				return err
			}
			return setSqliteRepoOwnerRequired(ctx, tx, true)
		default:
			return migrateDown(ctx, tx, optionalRepoOwnerVersion, optionalRepoOwnerName)
		}
	},
}

// repoOwnerColumn matches the user_id column definition in the stored
// CREATE TABLE statement for repos, with or without its NOT NULL constraint.
var repoOwnerColumn = regexp.MustCompile(`(?im)^(\s*user_id\s+INTEGER)(\s+NOT\s+NULL)?(\s*,)`)

// setSqliteRepoOwnerRequired adds or removes the NOT NULL constraint on
// repos.user_id.
//
// SQLite cannot alter a column's constraints, and rebuilding repos would
// delete the rows that reference it (collabs, lfs_objects, lfs_locks and
// webhooks) through their ON DELETE CASCADE foreign keys: foreign key
// enforcement cannot be turned off inside the migration's transaction.
// Instead this edits the stored table definition, the procedure SQLite
// documents for removing a NOT NULL constraint
// (https://www.sqlite.org/lang_altertable.html#otheralter), which leaves the
// table's rows and the rows referencing them untouched. Adding the
// constraint back is the same edit in reverse; the integrity check fails if
// any row breaks it.
func setSqliteRepoOwnerRequired(ctx context.Context, tx *db.Tx, required bool) error {
	var createSQL string
	if err := tx.GetContext(ctx, &createSQL,
		"SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'repos'"); err != nil {
		return fmt.Errorf("read repos table definition: %w", err)
	}

	matches := repoOwnerColumn.FindAllStringSubmatchIndex(createSQL, -1)
	if len(matches) != 1 {
		return fmt.Errorf("repos table definition has %d user_id INTEGER columns, want 1: %s", len(matches), createSQL)
	}

	replacement := "${1}${3}"
	if required {
		replacement = "${1} NOT NULL${3}"
	}
	newSQL := repoOwnerColumn.ReplaceAllString(createSQL, replacement)

	if newSQL != createSQL {
		var schemaVersion int64
		if err := tx.GetContext(ctx, &schemaVersion, "PRAGMA schema_version"); err != nil {
			return fmt.Errorf("read schema version: %w", err)
		}

		if _, err := tx.ExecContext(ctx, "PRAGMA writable_schema = ON"); err != nil {
			return fmt.Errorf("edit repos table definition: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE sqlite_master SET sql = ? WHERE type = 'table' AND name = 'repos'", newSQL); err != nil {
			return fmt.Errorf("edit repos table definition: %w", err)
		}
		// Bump the schema version so every connection reloads the schema,
		// and RESET turns schema editing off and reloads it on this one.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA schema_version = %d", schemaVersion+1)); err != nil {
			return fmt.Errorf("edit repos table definition: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA writable_schema = RESET"); err != nil {
			return fmt.Errorf("edit repos table definition: %w", err)
		}
	}

	return checkSqliteRepoOwner(ctx, tx, required)
}

// checkSqliteRepoOwner checks the database is sound and that repos.user_id
// is NOT NULL exactly when required.
func checkSqliteRepoOwner(ctx context.Context, tx *db.Tx, required bool) error {
	var problems []string
	if err := tx.SelectContext(ctx, &problems, "PRAGMA integrity_check"); err != nil {
		return fmt.Errorf("check database integrity: %w", err)
	}
	if len(problems) != 1 || problems[0] != "ok" {
		return fmt.Errorf("database integrity check failed: %v", problems)
	}

	var notNull bool
	if err := tx.GetContext(ctx, &notNull,
		`SELECT "notnull" FROM pragma_table_info('repos') WHERE name = 'user_id'`); err != nil {
		return fmt.Errorf("read repos.user_id constraint: %w", err)
	}
	if notNull != required {
		return errors.New("repos.user_id NOT NULL constraint did not change")
	}

	return nil
}
