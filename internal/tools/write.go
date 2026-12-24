package tools

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/bjerre-io/sxsw-mcp/internal/auth"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Write tools: one row by its unique key. Fields left out stay as they are; on insert
// they get the column default. Each returns whether it inserted, changed or left the
// row as it was. No delete: mark rows instead (parties.status = 'cancelled').
//
// Argument structs: `db` names the column, `key` marks the unique key, pointer fields
// are optional. Dates are YYYY-MM-DD, times HH:MM.

type ArtistArgs struct {
	Year                int     `json:"year" db:"year" key:"" jsonschema:"festival year"`
	Name                string  `json:"name" db:"name" key:""`
	Hometown            *string `json:"hometown,omitempty" db:"hometown"`
	Country             *string `json:"country,omitempty" db:"country"`
	Genre               *string `json:"genre,omitempty" db:"genre"`
	GenreSource         *string `json:"genre_source,omitempty" db:"genre_source"`
	AustinLocal         *bool   `json:"austin_local,omitempty" db:"austin_local"`
	Wave                *int    `json:"wave,omitempty" db:"wave" jsonschema:"lineup announcement wave"`
	Announced           *string `json:"announced,omitempty" db:"announced" jsonschema:"YYYY-MM-DD"`
	ClassOfYear         *bool   `json:"class_of_year,omitempty" db:"class_of_year"`
	ShowcaseDate        *string `json:"showcase_date,omitempty" db:"showcase_date" jsonschema:"YYYY-MM-DD"`
	ShowcaseVenue       *string `json:"showcase_venue,omitempty" db:"showcase_venue"`
	LatestRelease       *string `json:"latest_release,omitempty" db:"latest_release"`
	LatestReleaseDate   *string `json:"latest_release_date,omitempty" db:"latest_release_date" jsonschema:"free text, may be vague"`
	UpcomingRelease     *string `json:"upcoming_release,omitempty" db:"upcoming_release"`
	UpcomingReleaseDate *string `json:"upcoming_release_date,omitempty" db:"upcoming_release_date" jsonschema:"free text, may be vague"`
	Source              *string `json:"source,omitempty" db:"source"`
	Source2             *string `json:"source_2,omitempty" db:"source_2"`
	Notes               *string `json:"notes,omitempty" db:"notes"`
	LastfmName          *string `json:"lastfm_name,omitempty" db:"lastfm_name" jsonschema:"the Last.fm artist page checked, as Last.fm spells it"`
	LastfmListeners     *int    `json:"lastfm_listeners,omitempty" db:"lastfm_listeners"`
	LastfmPlays         *int64  `json:"lastfm_plays,omitempty" db:"lastfm_plays"`
	LastfmMatch         *string `json:"lastfm_match,omitempty" db:"lastfm_match" jsonschema:"match, shared_name (page mixes several acts), uncertain or not_found"`
	LastfmChecked       *string `json:"lastfm_checked,omitempty" db:"lastfm_checked" jsonschema:"YYYY-MM-DD"`
}

type SpeakerArgs struct {
	Year             int     `json:"year" db:"year" key:""`
	Name             string  `json:"name" db:"name" key:""`
	SessionTitle     *string `json:"session_title,omitempty" db:"session_title" key:"" jsonschema:"part of the key: one row per speaker per session"`
	Role             *string `json:"role,omitempty" db:"role"`
	SessionType      *string `json:"session_type,omitempty" db:"session_type"`
	Event            *string `json:"event,omitempty" db:"event"`
	SessionDate      *string `json:"session_date,omitempty" db:"session_date" jsonschema:"YYYY-MM-DD"`
	SessionVenue     *string `json:"session_venue,omitempty" db:"session_venue"`
	Announced        *string `json:"announced,omitempty" db:"announced" jsonschema:"YYYY-MM-DD"`
	LatestWork       *string `json:"latest_work,omitempty" db:"latest_work"`
	UpcomingWork     *string `json:"upcoming_work,omitempty" db:"upcoming_work"`
	UpcomingWorkDate *string `json:"upcoming_work_date,omitempty" db:"upcoming_work_date"`
	Source           *string `json:"source,omitempty" db:"source"`
	Notes            *string `json:"notes,omitempty" db:"notes"`
}

type PartyArgs struct {
	Year          int     `json:"year" db:"year" key:""`
	SourceKey     string  `json:"source_key" db:"source_key" key:"" jsonschema:"stable key from the source listing"`
	Name          *string `json:"name,omitempty" db:"name" jsonschema:"required for a new party"`
	Source        *string `json:"source,omitempty" db:"source" jsonschema:"required for a new party"`
	Kind          *string `json:"kind,omitempty" db:"kind"`
	Official      *bool   `json:"official,omitempty" db:"official"`
	EventDate     *string `json:"event_date,omitempty" db:"event_date" jsonschema:"YYYY-MM-DD"`
	StartTime     *string `json:"start_time,omitempty" db:"start_time" jsonschema:"HH:MM"`
	EndTime       *string `json:"end_time,omitempty" db:"end_time" jsonschema:"HH:MM"`
	Venue         *string `json:"venue,omitempty" db:"venue"`
	Address       *string `json:"address,omitempty" db:"address"`
	Host          *string `json:"host,omitempty" db:"host"`
	BadgeRequired *string `json:"badge_required,omitempty" db:"badge_required"`
	Free          *string `json:"free,omitempty" db:"free"`
	RSVPRequired  *string `json:"rsvp_required,omitempty" db:"rsvp_required"`
	RSVPPlatform  *string `json:"rsvp_platform,omitempty" db:"rsvp_platform"`
	URL           *string `json:"url,omitempty" db:"url"`
	Status        *string `json:"status,omitempty" db:"status" jsonschema:"announced, cancelled, ..."`
	Notes         *string `json:"notes,omitempty" db:"notes"`
}

type FilmArgs struct {
	Year               int     `json:"year" db:"year" key:""`
	Title              string  `json:"title" db:"title" key:""`
	Directors          *string `json:"directors,omitempty" db:"directors"`
	FestivalSection    *string `json:"festival_section,omitempty" db:"festival_section"`
	PremiereStatus     *string `json:"premiere_status,omitempty" db:"premiere_status"`
	Announced          *string `json:"announced,omitempty" db:"announced" jsonschema:"YYYY-MM-DD"`
	TheaterReleaseDate *string `json:"theater_release_date,omitempty" db:"theater_release_date"`
	Netflix            *string `json:"netflix,omitempty" db:"netflix"`
	HuluDisneyPlus     *string `json:"hulu_disney_plus,omitempty" db:"hulu_disney_plus"`
	PrimeVideo         *string `json:"prime_video,omitempty" db:"prime_video"`
	Max                *string `json:"max,omitempty" db:"max"`
	Peacock            *string `json:"peacock,omitempty" db:"peacock"`
	AppleTVPlus        *string `json:"apple_tv_plus,omitempty" db:"apple_tv_plus"`
	OtherVOD           *string `json:"other_vod,omitempty" db:"other_vod"`
	Source             *string `json:"source,omitempty" db:"source"`
	Notes              *string `json:"notes,omitempty" db:"notes"`
}

type VenueArgs struct {
	Year    int      `json:"year" db:"year" key:""`
	Name    string   `json:"name" db:"name" key:""`
	Address *string  `json:"address,omitempty" db:"address"`
	Area    *string  `json:"area,omitempty" db:"area"`
	Roles   *string  `json:"roles,omitempty" db:"roles"`
	OnMap   *bool    `json:"on_map,omitempty" db:"on_map"`
	Lat     *float64 `json:"lat,omitempty" db:"lat" jsonschema:"latitude, WGS 84; give lat and lng together"`
	Lng     *float64 `json:"lng,omitempty" db:"lng" jsonschema:"longitude, WGS 84; give lat and lng together"`
	Source  *string  `json:"source,omitempty" db:"source"`
	Notes   *string  `json:"notes,omitempty" db:"notes"`
}

type AIResourceArgs struct {
	Year      int     `json:"year" db:"year" key:""`
	Name      string  `json:"name" db:"name" key:""`
	Kind      *string `json:"kind,omitempty" db:"kind"`
	URL       *string `json:"url,omitempty" db:"url"`
	Endpoint  *string `json:"endpoint,omitempty" db:"endpoint"`
	Auth      *string `json:"auth,omitempty" db:"auth"`
	Official  *bool   `json:"official,omitempty" db:"official"`
	Status    *string `json:"status,omitempty" db:"status"`
	UseFor    *string `json:"use_for,omitempty" db:"use_for"`
	Caveats   *string `json:"caveats,omitempty" db:"caveats"`
	CheckedAt *string `json:"checked_at,omitempty" db:"checked_at" jsonschema:"YYYY-MM-DD"`
}

type LogRefreshArgs struct {
	Category string  `json:"category" jsonschema:"what was refreshed: artists, parties, ..."`
	Added    int     `json:"added"`
	Changed  int     `json:"changed"`
	Notes    *string `json:"notes,omitempty"`
}

var errReadOnly = errors.New("not allowed: writing needs the sxsw-write group")

func canWrite(req *mcp.CallToolRequest) bool {
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil {
		return false
	}
	ok, _ := req.Extra.TokenInfo.Extra[auth.CanWriteKey].(bool)
	return ok
}

// upsert writes one row of table from a tagged struct.
func (t *Tools) upsert(ctx context.Context, req *mcp.CallToolRequest, table string, args any) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	types, err := t.columnTypes(ctx, table)
	if err != nil {
		return toolError(err)
	}
	v := reflect.ValueOf(args)
	var cols, keys, sets, vals []string
	var params []any
	nKeyParams := 0 // key fields come first in every args struct
	for i := 0; i < v.NumField(); i++ {
		f := v.Type().Field(i)
		col := f.Tag.Get("db")
		_, isKey := f.Tag.Lookup("key")
		fv := v.Field(i)
		if fv.Kind() == reflect.Pointer {
			if fv.IsNil() {
				if isKey {
					keys = append(keys, col) // a NULL key part (speakers.session_title)
					cols = append(cols, col)
					vals = append(vals, "NULL")
				}
				continue
			}
			fv = fv.Elem()
		} else if fv.IsZero() {
			return toolError(fmt.Errorf("%s is required", f.Tag.Get("json")))
		}
		params = append(params, fmt.Sprint(fv.Interface()))
		cols = append(cols, col)
		vals = append(vals, fmt.Sprintf("$%d::text::%s", len(params), types[col]))
		if isKey {
			keys = append(keys, col)
			if nKeyParams != len(params)-1 {
				return toolError(fmt.Errorf("internal: key field %s after other fields", col))
			}
			nKeyParams++
		} else {
			sets = append(sets, col)
		}
	}
	id := func(c string) string { return pgx.Identifier{c}.Sanitize() }
	join := func(cs []string, f func(string) string) string {
		out := make([]string, len(cs))
		for i, c := range cs {
			out[i] = f(c)
		}
		return strings.Join(out, ", ")
	}
	valOf := map[string]string{}
	for i, c := range cols {
		valOf[c] = vals[i]
	}
	// The key, NULL-safe (speakers.session_title may be NULL).
	var match []string
	for _, k := range keys {
		match = append(match, fmt.Sprintf("%s IS NOT DISTINCT FROM %s", id(k), valOf[k]))
	}
	where := strings.Join(match, " AND ")

	// Update in place when the row exists (only the fields given, only if they differ);
	// insert otherwise. Not INSERT ... ON CONFLICT: Postgres checks the would-be inserted
	// row's NOT NULL columns first, so a partial update of a party would fail.
	outcome := "unchanged"
	err = t.writeTx(ctx, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM %s WHERE %s FOR UPDATE)", id(table), where), params[:nKeyParams]...).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := tx.Exec(ctx, fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", id(table), join(cols, id), strings.Join(vals, ", ")), params...); err != nil {
				return err
			}
			outcome = "inserted"
			return nil
		}
		if len(sets) == 0 {
			return nil
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf("UPDATE %s SET %s WHERE %s AND (%s) IS DISTINCT FROM (%s)",
			id(table),
			join(sets, func(c string) string { return id(c) + " = " + valOf[c] }),
			where,
			join(sets, id),
			join(sets, func(c string) string { return valOf[c] })), params...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			outcome = "changed"
		}
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"table": table, "result": outcome})
}

func (t *Tools) writeTx(ctx context.Context, f func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, t.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '"+statementTimeout+"'"); err != nil {
			return err
		}
		return f(tx)
	})
}

func (t *Tools) columnTypes(ctx context.Context, table string) (map[string]string, error) {
	rows, err := t.DB.Query(ctx, `
		SELECT a.attname, format_type(a.atttypid, a.atttypmod) FROM pg_attribute a
		WHERE a.attrelid = to_regclass('public.' || quote_ident($1)) AND a.attnum > 0 AND NOT a.attisdropped`, table)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for rows.Next() {
		var n, ty string
		if err := rows.Scan(&n, &ty); err != nil {
			return nil, err
		}
		m[n] = ty
	}
	return m, rows.Err()
}

func (t *Tools) LogRefresh(ctx context.Context, req *mcp.CallToolRequest, a LogRefreshArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	if a.Category == "" {
		return toolError(errors.New("category is required"))
	}
	var id int64
	err := t.writeTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO refresh_log (category, added, changed, notes) VALUES ($1, $2, $3, $4) RETURNING id`,
			a.Category, a.Added, a.Changed, a.Notes).Scan(&id)
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"logged": id})
}

func upsertTool[A any](t *Tools, table string) mcp.ToolHandlerFor[A, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, a A) (*mcp.CallToolResult, any, error) {
		return t.upsert(ctx, req, table, a)
	}
}

// RegisterWrite adds the write tools. They are listed for everyone; calling one
// without the write group is refused.
func (t *Tools) RegisterWrite(s *mcp.Server) {
	w := func(what string) *mcp.ToolAnnotations {
		f := false
		return &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &f, IdempotentHint: true, Title: what}
	}
	desc := " One row by its unique key; fields left out stay as they are. Returns inserted, changed or unchanged. Needs the sxsw-write group."
	mcp.AddTool(s, &mcp.Tool{Name: "upsert_artist", Annotations: w("Add or update an artist"), Description: "Add or update an artist (key: year, name)." + desc}, upsertTool[ArtistArgs](t, "artists"))
	mcp.AddTool(s, &mcp.Tool{Name: "upsert_speaker", Annotations: w("Add or update a speaker"), Description: "Add or update a speaker's session (key: year, name, session_title)." + desc}, upsertTool[SpeakerArgs](t, "speakers"))
	mcp.AddTool(s, &mcp.Tool{Name: "upsert_party", Annotations: w("Add or update a party"), Description: "Add or update a party (key: year, source_key). To cancel one, set status to cancelled; there is no delete. venue links the party to the venue of that name (case and spacing ignored); unmatched names are in the unmatched_party_venues view." + desc}, upsertTool[PartyArgs](t, "parties"))
	mcp.AddTool(s, &mcp.Tool{Name: "upsert_film", Annotations: w("Add or update a film"), Description: "Add or update a film (key: year, title)." + desc}, upsertTool[FilmArgs](t, "films"))
	mcp.AddTool(s, &mcp.Tool{Name: "upsert_venue", Annotations: w("Add or update a venue"), Description: "Add or update a venue (key: year, name). Give lat and lng (WGS 84) together so it shows on the map; parties whose venue text matches the name link to it." + desc}, upsertTool[VenueArgs](t, "venues"))
	mcp.AddTool(s, &mcp.Tool{Name: "upsert_ai_resource", Annotations: w("Add or update an AI resource"), Description: "Add or update an AI resource (key: year, name)." + desc}, upsertTool[AIResourceArgs](t, "ai_resources"))
	f := false
	mcp.AddTool(s, &mcp.Tool{Name: "log_refresh", Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, Title: "Log a refresh run"},
		Description: "Record a refresh routine run: category, rows added and changed, notes. Needs the sxsw-write group."}, t.LogRefresh)
	t.registerSources(s)
	t.registerInsights(s)
	t.registerVideos(s)
	t.registerLineup(s)
	t.registerResearch(s)
	t.registerGenre(s)
	t.registerSound(s)
}
