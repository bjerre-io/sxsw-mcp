package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Writing without locks (docver sxsw-web, changes/portable-queries.md): read, decide, then
// write everything as one batch that checks that nothing has changed since. It asks for
// nothing that Cloudflare's D1 doesn't have.

// Stmt is one statement of a batch.
type Stmt struct {
	SQL  string
	Args []any
	// Must change a row: if it finds none, nothing of the batch is kept.
	Must bool
}

var (
	// ErrLost: something changed between reading and writing. Nothing was written.
	ErrLost = errors.New("changed meanwhile")
	// ErrBusy: that happened at every try.
	ErrBusy = errors.New("others are changing this at the same time")
)

// tries of a Change. Of several at the same time one gets through in each round.
const tries = 10

// DB is the database with a limit for each statement.
type DB struct {
	Pool  *pgxpool.Pool
	Limit time.Duration
	// Hold is for tests: it runs between reading and writing.
	Hold func()
}

// Read runs f in a READ ONLY transaction.
func (d DB) Read(ctx context.Context, f func(pgx.Tx) error) error {
	return ReadTx(ctx, d.Pool, d.Limit, f)
}

// Batch writes all of the statements or none.
func (d DB) Batch(ctx context.Context, ss ...Stmt) error {
	if len(ss) == 0 {
		return nil
	}
	if d.Hold != nil {
		d.Hold()
	}
	err := WriteTx(ctx, d.Pool, d.Limit, func(tx pgx.Tx) error {
		for _, s := range ss {
			tag, err := tx.Exec(ctx, s.SQL, s.Args...)
			if err != nil {
				return err
			}
			if s.Must && tag.RowsAffected() == 0 {
				return ErrLost
			}
		}
		return nil
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23503", "23505", "40001", "40P01":
			// A row this one refers to is gone, or somebody else has just made the same one
			// (reading again tells which); or two batches waited for each other.
			return fmt.Errorf("%w: %w", ErrLost, err)
		}
	}
	return err
}

// Change reads and decides in f, which can't write, and writes the statements it returns
// as one batch; none is fine. When something it read has changed by then, it runs f again.
// So f must read the version it checks before all else, and set, not add to, what it hands
// out by its closure.
func (d DB) Change(ctx context.Context, f func(pgx.Tx) ([]Stmt, error)) error {
	for n := 1; ; n++ {
		var ss []Stmt
		if err := d.Read(ctx, func(tx pgx.Tx) (err error) { ss, err = f(tx); return err }); err != nil {
			return err
		}
		err := d.Batch(ctx, ss...)
		if !errors.Is(err, ErrLost) {
			return err
		}
		if n == tries {
			return fmt.Errorf("%w: %w", ErrBusy, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rand.N(time.Duration(n) * 4 * time.Millisecond)):
		}
	}
}
