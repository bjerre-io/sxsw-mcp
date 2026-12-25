// Package tools: the MCP tools and prompts over the SXSW tables.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bjerre-io/sxsw-mcp/internal/enrich"
	"github.com/bjerre-io/sxsw-mcp/internal/sound"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	statementTimeout = "5s"
	queryRowCap      = 500
	listCap          = 200
)

// Tables a tool may name, and the column that reads as each row's title.
var tables = map[string]string{
	"artists": "name", "speakers": "name", "parties": "name", "films": "title",
	"venues": "name", "prompts": "name", "ai_resources": "name", "refresh_log": "category",
}

var searchable = []string{"artists", "speakers", "parties", "films"}

// artistTables are the per-artist outside-source and sound tables (no year column; key
// artist_id), described by schema next to the year tables.
var artistTables = []string{"artist_ids", "artist_stats", "artist_tags", "artist_similar", "artist_top_tracks",
	"artist_videos", "artist_links", "artist_sound", "artist_sound_tracks", "artist_genre", "tag_style_map", "live_channels", "lineup",
	"outlets", "place_regions", "place_aliases", "artist_docs", "artist_research", "artist_summary"}

type Tools struct {
	DB *pgxpool.Pool
	// Read is the query tool's own login, sxsw_read (nil: off).
	Read *pgxpool.Pool
	Log  *slog.Logger
	// Enrich runs MusicBrainz/Deezer enrichment in the background (nil: off), and Ctx
	// is the server's lifetime for those runs.
	Enrich *enrich.Background
	Ctx    context.Context
	// Sound holds the sxsw-sound worker's wake-up flag (nil: off).
	Sound *sound.Service
}

// readTx runs f in a READ ONLY transaction with the statement timeout.
func (t *Tools) readTx(ctx context.Context, f func(pgx.Tx) error) error {
	return readOnly(ctx, t.DB, f)
}

func readOnly(ctx context.Context, db *pgxpool.Pool, f func(pgx.Tx) error) error {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '"+statementTimeout+"'"); err != nil {
		return err
	}
	return f(tx)
}

// jsonRows collects a query whose single column is a json(b) row.
func jsonRows(ctx context.Context, tx pgx.Tx, limit int, sql string, args ...any) ([]json.RawMessage, bool, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		if len(out) == limit {
			return out, true, nil
		}
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, false, err
		}
		out = append(out, json.RawMessage(b))
	}
	return out, false, rows.Err()
}

func result(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
}

func toolError(err error) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil, nil
}

// --- schema

type SchemaArgs struct{}

type column struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Comment string `json:"comment,omitempty"`
}
type table struct {
	Name    string   `json:"name"`
	Comment string   `json:"comment,omitempty"`
	Columns []column `json:"columns"`
}

func (t *Tools) Schema(ctx context.Context, _ *mcp.CallToolRequest, _ SchemaArgs) (*mcp.CallToolResult, any, error) {
	var out []table
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT c.relname, coalesce(obj_description(c.oid, 'pg_class'), ''),
			       a.attname, format_type(a.atttypid, a.atttypmod), coalesce(col_description(c.oid, a.attnum), '')
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public'
			JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
			WHERE c.relkind = 'r' AND c.relname = ANY($1) AND a.attname <> 'search'
			ORDER BY c.relname, a.attnum`, append(keys(tables), artistTables...))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var tn, tc string
			var col column
			if err := rows.Scan(&tn, &tc, &col.Name, &col.Type, &col.Comment); err != nil {
				return err
			}
			if len(out) == 0 || out[len(out)-1].Name != tn {
				out = append(out, table{Name: tn, Comment: tc})
			}
			out[len(out)-1].Columns = append(out[len(out)-1].Columns, col)
		}
		return rows.Err()
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{
		"tables": out,
		"notes": "The festival tables have year (festival year). Unique keys: artists/venues/prompts/ai_resources (year, name), " +
			"speakers (year, name, session_title), parties (year, source_key), films (year, title). " +
			"The artist_* tables hang off artists.id (artist_id); tag_style_map and live_channels are hand-kept lists; lineup has the acts on each party's bill. " +
			"Use the query tool for SQL (PostgreSQL, SELECT only).",
	})
}

// --- search

type SearchArgs struct {
	Text  string   `json:"text" jsonschema:"words to look for: names, genres, venues, hosts, notes"`
	Year  int      `json:"year,omitempty" jsonschema:"festival year, e.g. 2027; all years when omitted"`
	Kinds []string `json:"kinds,omitempty" jsonschema:"tables to search: artists, speakers, parties, films (default all)"`
}

func (t *Tools) Search(ctx context.Context, _ *mcp.CallToolRequest, a SearchArgs) (*mcp.CallToolResult, any, error) {
	text := strings.TrimSpace(a.Text)
	if text == "" {
		return toolError(errors.New("text is required"))
	}
	kinds := a.Kinds
	if len(kinds) == 0 {
		kinds = searchable
	}
	var parts []string
	for _, k := range kinds {
		if !slices.Contains(searchable, k) {
			return toolError(fmt.Errorf("unknown kind %q (one of %s)", k, strings.Join(searchable, ", ")))
		}
		title := tables[k]
		// Full text, or a close name (typos): pg_trgm similarity.
		parts = append(parts, fmt.Sprintf(`
			SELECT %[2]s AS kind, greatest(ts_rank(search, q), similarity(%[3]s, $1)) AS rank,
			       jsonb_build_object('table', %[2]s) || (to_jsonb(t) - 'search') AS row
			FROM %[1]s t, websearch_to_tsquery('english', $1) q
			WHERE (search @@ q OR %[3]s %% $1) AND ($2 = 0 OR year = $2)`,
			pgx.Identifier{k}.Sanitize(), quoteLiteral(k), pgx.Identifier{title}.Sanitize()))
	}
	sql := "SELECT row FROM (" + strings.Join(parts, " UNION ALL ") + ") r ORDER BY rank DESC LIMIT 51"
	var rows []json.RawMessage
	var more bool
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		rows, more, err = jsonRows(ctx, tx, 50, sql, text, a.Year)
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"rows": rows, "truncated": more})
}

// --- list

type ListArgs struct {
	Table   string            `json:"table" jsonschema:"artists, speakers, parties, films, venues, prompts, ai_resources or refresh_log"`
	Year    int               `json:"year,omitempty" jsonschema:"festival year (not for refresh_log)"`
	Filters map[string]string `json:"filters,omitempty" jsonschema:"column = value, exact match (text compare), e.g. {\"genre\": \"Indie Rock\"}"`
	Limit   int               `json:"limit,omitempty" jsonschema:"at most this many rows (default and maximum 200)"`
}

func (t *Tools) List(ctx context.Context, _ *mcp.CallToolRequest, a ListArgs) (*mcp.CallToolResult, any, error) {
	title, ok := tables[a.Table]
	if !ok {
		return toolError(fmt.Errorf("unknown table %q (one of %s)", a.Table, strings.Join(keys(tables), ", ")))
	}
	limit := a.Limit
	if limit <= 0 || limit > listCap {
		limit = listCap
	}
	cols, err := t.columns(ctx, a.Table)
	if err != nil {
		return toolError(err)
	}
	where := []string{"true"}
	args := []any{}
	if a.Year != 0 && a.Table != "refresh_log" {
		args = append(args, a.Year)
		where = append(where, fmt.Sprintf("year = $%d", len(args)))
	}
	for c, v := range a.Filters {
		if !slices.Contains(cols, c) || c == "search" {
			return toolError(fmt.Errorf("unknown column %q in %s", c, a.Table))
		}
		args = append(args, v)
		where = append(where, fmt.Sprintf("%s::text = $%d", pgx.Identifier{c}.Sanitize(), len(args)))
	}
	order := pgx.Identifier{title}.Sanitize()
	if a.Table == "refresh_log" {
		order = "run_at DESC"
	}
	sql := fmt.Sprintf("SELECT to_jsonb(t) - 'search' FROM %s t WHERE %s ORDER BY %s LIMIT %d",
		pgx.Identifier{a.Table}.Sanitize(), strings.Join(where, " AND "), order, limit+1)
	var rows []json.RawMessage
	var more bool
	err = t.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		rows, more, err = jsonRows(ctx, tx, limit, sql, args...)
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"rows": rows, "truncated": more})
}

func (t *Tools) columns(ctx context.Context, table string) ([]string, error) {
	rows, err := t.DB.Query(ctx, `SELECT column_name FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1`, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// --- list_parties

type PartiesArgs struct {
	Year          int    `json:"year" jsonschema:"festival year, e.g. 2027"`
	Date          string `json:"date,omitempty" jsonschema:"one day, YYYY-MM-DD"`
	Free          bool   `json:"free,omitempty" jsonschema:"only parties listed as free"`
	NoBadge       bool   `json:"no_badge,omitempty" jsonschema:"only parties that don't require a badge"`
	IncludeCancel bool   `json:"include_cancelled,omitempty" jsonschema:"also list cancelled ones"`
}

func (t *Tools) ListParties(ctx context.Context, _ *mcp.CallToolRequest, a PartiesArgs) (*mcp.CallToolResult, any, error) {
	if a.Year == 0 {
		return toolError(errors.New("year is required"))
	}
	var date *time.Time
	if a.Date != "" {
		d, err := time.Parse("2006-01-02", a.Date)
		if err != nil {
			return toolError(fmt.Errorf("date: want YYYY-MM-DD"))
		}
		date = &d
	}
	// overlaps: other parties the same day whose times intersect this one's.
	const sql = `
		WITH p AS (
		  SELECT * FROM parties
		  WHERE year = $1 AND ($2::date IS NULL OR event_date = $2)
		    AND (NOT $3 OR lower(free) LIKE 'yes%')
		    AND (NOT $4 OR lower(badge_required) LIKE 'no%')
		    AND ($5 OR status <> 'cancelled'))
		SELECT (to_jsonb(p) - 'search') || jsonb_build_object('overlaps', coalesce((
		  SELECT jsonb_agg(o.name ORDER BY o.start_time) FROM p o
		  WHERE o.id <> p.id AND o.event_date = p.event_date
		    AND o.start_time < coalesce(p.end_time, p.start_time + interval '3 hours')
		    AND p.start_time < coalesce(o.end_time, o.start_time + interval '3 hours')), '[]'))
		FROM p ORDER BY event_date NULLS LAST, start_time NULLS LAST, name
		LIMIT 501`
	var rows []json.RawMessage
	var more bool
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		rows, more, err = jsonRows(ctx, tx, 500, sql, a.Year, date, a.Free, a.NoBadge, a.IncludeCancel)
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"rows": rows, "truncated": more,
		"note": "overlaps: same day, times intersect; a party without an end time counts as 3 hours."})
}

// --- query

type QueryArgs struct {
	SQL string `json:"sql" jsonschema:"one PostgreSQL SELECT (or WITH ... SELECT); see the schema tool"`
}

func (t *Tools) Query(ctx context.Context, _ *mcp.CallToolRequest, a QueryArgs) (*mcp.CallToolResult, any, error) {
	q := strings.TrimSpace(a.SQL)
	q = strings.TrimSpace(strings.TrimSuffix(q, ";"))
	if q == "" {
		return toolError(errors.New("sql is required"))
	}
	if t.Read == nil {
		return toolError(errors.New("query is not configured on this server"))
	}
	// Read only twice over: the transaction, and a login that may only SELECT, and not
	// what is a person's (store.OpenRead). One statement: the extended protocol rejects
	// several, and the wrapper needs a query anyway.
	var rows []json.RawMessage
	var more bool
	err := readOnly(ctx, t.Read, func(tx pgx.Tx) error {
		var err error
		rows, more, err = jsonRows(ctx, tx, queryRowCap,
			fmt.Sprintf("SELECT to_jsonb(q) - 'search' FROM (%s\n) q LIMIT %d", q, queryRowCap+1))
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"rows": rows, "truncated": more})
}

// Register adds the read tools to s.
func (t *Tools) Register(s *mcp.Server) {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(s, &mcp.Tool{Name: "schema", Annotations: ro,
		Description: "Tables and columns of the SXSW tracker, with what each means. Read this before writing SQL for the query tool."}, t.Schema)
	mcp.AddTool(s, &mcp.Tool{Name: "search", Annotations: ro,
		Description: "Full-text and fuzzy name search over artists, speakers, parties and films. Returns rows with their table, best match first."}, t.Search)
	mcp.AddTool(s, &mcp.Tool{Name: "list", Annotations: ro,
		Description: "List rows of one table for a year, with exact-match filters on columns. At most 200 rows."}, t.List)
	mcp.AddTool(s, &mcp.Tool{Name: "list_parties", Annotations: ro,
		Description: "The party plan: parties for a year or one day, in start-time order, each with the parties it overlaps. Cancelled ones are left out unless asked for."}, t.ListParties)
	mcp.AddTool(s, &mcp.Tool{Name: "query", Annotations: ro,
		Description: "Run one read-only SQL SELECT (PostgreSQL) for questions the other tools don't cover. 5 second limit, at most 500 rows."}, t.Query)
	mcp.AddTool(s, &mcp.Tool{Name: "my_lists", Annotations: ro,
		Description: "Your own lists from the SXSW web app, and those your crew shares with you (mine false, by whom): name, mode (music, films, speakers), how many items, how many you rated, and where you were. With list_id, that list's items in order with your ratings, and new matches (items that fit its filter and aren't in it). Lists are changed in the app."}, t.MyLists)
	mcp.AddTool(s, &mcp.Tool{Name: "my_ratings", Annotations: ro,
		Description: "Your own ratings from the SXSW web app: must, maybe or skip per artist, film or speaker, with optional stars (1-5) and note; musts first. Ratings are given in the app, and other people's are never shown."}, t.MyRatings)
}

func keys(m map[string]string) []string {
	k := make([]string, 0, len(m))
	for x := range m {
		k = append(k, x)
	}
	slices.Sort(k)
	return k
}

func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
