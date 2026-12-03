// Package store holds the Postgres/TimescaleDB schema and repositories.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

// mustSub returns the sub-filesystem at dir, panicking on error (dir is a compile-time constant).
func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(fmt.Sprintf("store: sub %q: %v", dir, err))
	}
	return sub
}

// Migrate applies all pending schema migrations.
func Migrate(ctx context.Context, pool *pgxpool.Pool) (err error) {
	db := stdlib.OpenDBFromPool(pool)
	defer func() {
		// Closing the pool-backed handle only releases the wrapper; surface a failure
		// without masking an earlier migration error.
		if cerr := db.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close migration db handle: %w", cerr))
		}
	}()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		return fmt.Errorf("goose provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("migrate up: %w", err)
	}
	return nil
}
