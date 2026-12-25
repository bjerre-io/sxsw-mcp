// Package store opens the database and applies the schema (goose, embedded).
package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Open connects and migrates to the latest schema.
func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("database URL: %w", err)
	}
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// OpenRead connects the query tool's own login (sxsw_read), which may SELECT the tracker's
// tables and nothing of a person's. SQL written by anybody runs on it: a role switched to
// for a transaction can be switched back from inside a SELECT, a login can't. It connects
// when first used. password: "" for the one in dsn, if any.
func OpenRead(ctx context.Context, dsn, password string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("read database URL: %w", err)
	}
	if password != "" {
		cfg.ConnConfig.Password = password
	}
	cfg.MaxConns = 2
	// Nothing a query sets or locks for its session is there for the next one.
	cfg.AfterRelease = func(*pgx.Conn) bool { return false }
	return pgxpool.NewWithConfig(ctx, cfg)
}

// ReadTx runs f in a READ ONLY transaction in which no statement takes longer than limit.
func ReadTx(ctx context.Context, db *pgxpool.Pool, limit time.Duration, f func(pgx.Tx) error) error {
	return limited(ctx, db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, limit, f)
}

// WriteTx runs f in a transaction with the same limit, and keeps what it did unless it fails.
func WriteTx(ctx context.Context, db *pgxpool.Pool, limit time.Duration, f func(pgx.Tx) error) error {
	return limited(ctx, db, pgx.TxOptions{}, limit, f)
}

func limited(ctx context.Context, db *pgxpool.Pool, o pgx.TxOptions, limit time.Duration, f func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, db, o, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", limit.Milliseconds())); err != nil {
			return err
		}
		return f(tx)
	})
}

func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	return migrate(ctx, db)
}

func migrate(ctx context.Context, db *sql.DB) error {
	goose.SetBaseFS(migrations)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	if err := goose.UpContext(ctx, db, "migrations"); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// DiscogsStyles is the sound model's 400 classes, one "Genre---Style" per line: the
// genres and styles the style vote and set_artist_genre accept.
//
//go:embed seed/discogs_styles.txt
var DiscogsStyles string
