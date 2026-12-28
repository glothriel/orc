package sqlite

import (
	"context"
	"database/sql"
	"io/fs"
)

// Migrate runs the migration runner on a fresh database (tests).
func Migrate(ctx context.Context, path string, fsys fs.FS) error {
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return migrate(ctx, db, fsys)
}

// DSN is the DSN Open uses (tests).
func DSN(path string) string { return dsn(path) }
