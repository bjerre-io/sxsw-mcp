// sxsw-import: one-time copy of the D1 database into Postgres (sxsw-design.md
// "Migration from D1"). Reads a SQLite file loaded from `cf d1 export`, converts types,
// and inserts everything in one transaction into an empty schema. Any value that doesn't
// convert stops the import: nothing is fixed silently. Prints per-table counts and a
// hash of the key columns from both sides.
//
//	sxsw-import -sqlite /dev/shm/sxsw.sqlite -db 'host=10.42.0.3 dbname=sxsw user=dan ...'
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "modernc.org/sqlite"
)

// How each column converts: bool (0/1), date (YYYY-MM-DD), time (HH:MM[:SS]),
// ts (SQLite datetime, UTC); everything else as is.
var kinds = map[string]string{
	"austin_local": "bool", "class_of_year": "bool", "official": "bool", "on_map": "bool",
	"announced": "date", "event_date": "date", "showcase_date": "date", "session_date": "date",
	"first_seen": "date", "checked_at": "date",
	"start_time": "time", "end_time": "time",
	"run_at": "ts", "updated_at": "ts",
}

var keyCols = map[string][]string{
	"artists": {"year", "name"}, "speakers": {"year", "name", "session_title"},
	"parties": {"year", "source_key"}, "films": {"year", "title"}, "venues": {"year", "name"},
	"prompts": {"year", "name"}, "ai_resources": {"year", "name"}, "refresh_log": {"run_at", "category"},
}

func main() {
	src := flag.String("sqlite", "", "SQLite file with the D1 data")
	dsn := flag.String("db", "", "Postgres connection string")
	flag.Parse()
	if *src == "" || *dsn == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(context.Background(), *src, *dsn); err != nil {
		fmt.Fprintln(os.Stderr, "sxsw-import:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, src, dsn string) error {
	lite, err := sql.Open("sqlite", "file:"+src+"?mode=ro")
	if err != nil {
		return err
	}
	defer lite.Close()
	pool, err := store.Open(ctx, dsn) // migrates
	if err != nil {
		return err
	}
	defer pool.Close()
	return Import(ctx, lite, pool, os.Stdout)
}

func Import(ctx context.Context, lite *sql.DB, pool *pgxpool.Pool, out interface{ Write([]byte) (int, error) }) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	names := make([]string, 0, len(keyCols))
	for t := range keyCols {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+from(t)).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("%s already has %d rows: import only into an empty database", t, n)
		}
		if err := copyTable(ctx, lite, tx, t); err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
	}
	fmt.Fprintf(out, "%-14s %6s %6s  %-16s %-16s\n", "table", "d1", "pg", "d1 keys", "pg keys")
	for _, t := range names {
		ln, lh, err := liteSummary(lite, t)
		if err != nil {
			return err
		}
		pn, ph, err := pgSummary(ctx, tx, t)
		if err != nil {
			return err
		}
		mark := ""
		if ln != pn || lh != ph {
			mark = "  MISMATCH"
		}
		fmt.Fprintf(out, "%-14s %6d %6d  %-16s %-16s%s\n", t, ln, pn, lh, ph, mark)
		if mark != "" {
			return fmt.Errorf("%s differs after the copy; nothing committed", t)
		}
	}
	return tx.Commit(ctx)
}

// from is a table without what the migrations put in it (00015's prompts).
func from(table string) string {
	name := pgx.Identifier{table}.Sanitize()
	if table == "prompts" {
		name += " WHERE name NOT IN ('artist_research', 'artist_summary')"
	}
	return name
}

func copyTable(ctx context.Context, lite *sql.DB, tx pgx.Tx, table string) error {
	rows, err := lite.Query("SELECT * FROM " + table + " ORDER BY id")
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	var keep []int // drop id: Postgres generates it
	var names []string
	for i, c := range cols {
		if c != "id" {
			keep = append(keep, i)
			names = append(names, c)
		}
	}
	var data [][]any
	line := 0
	for rows.Next() {
		line++
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		row := make([]any, 0, len(keep))
		for _, i := range keep {
			v, err := convert(cols[i], raw[i])
			if err != nil {
				return fmt.Errorf("row %d, %s = %v: %w", line, cols[i], raw[i], err)
			}
			row = append(row, v)
		}
		data = append(data, row)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{table}, names, pgx.CopyFromRows(data))
	return err
}

func convert(col string, v any) (any, error) {
	if b, ok := v.([]byte); ok {
		v = string(b)
	}
	if v == nil {
		if kinds[col] == "bool" {
			return false, nil
		}
		return nil, nil
	}
	s, isStr := v.(string)
	switch kinds[col] {
	case "bool":
		switch v {
		case int64(0):
			return false, nil
		case int64(1):
			return true, nil
		}
		return nil, fmt.Errorf("not 0 or 1")
	case "date":
		if !isStr {
			return nil, fmt.Errorf("not text")
		}
		if s == "" {
			return nil, nil
		}
		return time.Parse("2006-01-02", s)
	case "time":
		if !isStr {
			return nil, fmt.Errorf("not text")
		}
		if s == "" {
			return nil, nil
		}
		for _, f := range []string{"15:04", "15:04:05"} {
			if t, err := time.Parse(f, s); err == nil {
				return t.Format("15:04:05"), nil
			}
		}
		return nil, fmt.Errorf("not HH:MM")
	case "ts":
		if !isStr {
			return nil, fmt.Errorf("not text")
		}
		return time.ParseInLocation("2006-01-02 15:04:05", s, time.UTC)
	}
	return v, nil
}

// Count and a hash of the key columns, each side normalised to text the same way.
func liteSummary(lite *sql.DB, t string) (int, string, error) {
	rows, err := lite.Query("SELECT " + strings.Join(keyCols[t], ", ") + " FROM " + t)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		vals := make([]any, len(keyCols[t]))
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return 0, "", err
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			if keyCols[t][i] == "run_at" && v != nil {
				ts, _ := time.ParseInLocation("2006-01-02 15:04:05", v.(string), time.UTC)
				v = ts.UTC().Format(time.RFC3339)
			}
			parts[i] = fmt.Sprint(v)
		}
		keys = append(keys, strings.Join(parts, "\x1f"))
	}
	return len(keys), hash(keys), rows.Err()
}

func pgSummary(ctx context.Context, tx pgx.Tx, t string) (int, string, error) {
	rows, err := tx.Query(ctx, "SELECT "+strings.Join(keyCols[t], ", ")+" FROM "+from(t))
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return 0, "", err
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			if ts, ok := v.(time.Time); ok {
				v = ts.UTC().Format(time.RFC3339)
			}
			if v == nil {
				v = nil
			}
			parts[i] = fmt.Sprint(v)
		}
		keys = append(keys, strings.Join(parts, "\x1f"))
	}
	return len(keys), hash(keys), rows.Err()
}

func hash(keys []string) string {
	sort.Strings(keys)
	h := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return fmt.Sprintf("%x", h[:8])
}
