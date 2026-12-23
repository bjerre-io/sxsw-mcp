package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/bjerre-io/sxsw-mcp/internal/genre"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// set_artist_genre: a person settles an artist's Discogs genre and style
// (artist_genre.source = person). Vote runs keep it; clear gives the vote back.

type SetArtistGenreArgs struct {
	ArtistID *int64  `json:"artist_id,omitempty" jsonschema:"the artist's id; or year and name"`
	Year     *int    `json:"year,omitempty"`
	Name     *string `json:"name,omitempty" jsonschema:"the artist's name in the tracker (with year)"`
	Genre    *string `json:"genre,omitempty" jsonschema:"Discogs genre, e.g. Rock, Electronic, Funk / Soul; required unless clear"`
	Style    *string `json:"style,omitempty" jsonschema:"Discogs style within that genre, e.g. Post-Punk (one of the sound model's 400 classes); leave out for genre only"`
	Note     *string `json:"note,omitempty" jsonschema:"why"`
	Clear    *bool   `json:"clear,omitempty" jsonschema:"true: remove the person's choice so the vote decides again"`
}

// resolveArtist finds an artist by id, or by year and name; returns id and year.
func resolveArtist(ctx context.Context, tx pgx.Tx, id *int64, year *int, name *string) (int64, int, error) {
	var aid int64
	var y int
	var err error
	switch {
	case id != nil:
		err = tx.QueryRow(ctx, `SELECT id, year FROM artists WHERE id = $1`, *id).Scan(&aid, &y)
	case year != nil && name != nil:
		err = tx.QueryRow(ctx, `SELECT id, year FROM artists WHERE year = $1 AND name = $2`, *year, *name).Scan(&aid, &y)
	default:
		return 0, 0, errors.New("give artist_id, or year and name")
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, errors.New("no such artist; search finds names")
	}
	return aid, y, err
}

func (t *Tools) SetArtistGenre(ctx context.Context, req *mcp.CallToolRequest, a SetArtistGenreArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	clearIt := a.Clear != nil && *a.Clear
	var g, s string
	if !clearIt {
		if a.Genre == nil {
			return toolError(errors.New("genre is required (or clear: true)"))
		}
		style := ""
		if a.Style != nil {
			style = *a.Style
		}
		var err error
		if g, s, err = genre.Canonical(*a.Genre, style); err != nil {
			return toolError(err)
		}
	}
	out := map[string]any{}
	err := t.writeTx(ctx, func(tx pgx.Tx) error {
		id, year, err := resolveArtist(ctx, tx, a.ArtistID, a.Year, a.Name)
		if err != nil {
			return err
		}
		out["artist_id"] = id
		if err := genre.Lock(ctx, tx, year); err != nil {
			return err
		}
		if clearIt {
			tag, err := tx.Exec(ctx, `DELETE FROM artist_genre WHERE artist_id = $1 AND source = 'person'`, id)
			if err != nil {
				return err
			}
			out["cleared"] = tag.RowsAffected() > 0
		} else {
			var style any
			if s != "" {
				style = s
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO artist_genre (artist_id, genre, style, source, confidence, note, taken)
				VALUES ($1, $2, $3, 'person', NULL, $4, current_date)
				ON CONFLICT (artist_id) DO UPDATE SET genre = excluded.genre, style = excluded.style,
				  source = 'person', confidence = NULL, note = excluded.note, taken = excluded.taken`,
				id, g, style, a.Note); err != nil {
				return err
			}
		}
		// fresh candidates for a person's row; the vote's row after a clear
		if _, err := genre.Refresh(ctx, tx, year, id); err != nil {
			return err
		}
		row, err := artistGenre(ctx, tx, id)
		out["genre"] = row
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

// artistGenre: the genre block (genre.Artist), nil when there is no row.
func artistGenre(ctx context.Context, tx pgx.Tx, id int64) (map[string]any, error) {
	return genre.Artist(ctx, tx, id)
}

func (t *Tools) startGenres(ctx context.Context, year, artists int) (*mcp.CallToolResult, any, error) {
	sum, err := genre.RunYear(ctx, t.DB, year)
	if err != nil {
		return toolError(fmt.Errorf("genre vote: %w", err))
	}
	return result(map[string]any{
		"done": true, "year": year, "artists": artists, "what": whatGenres, "genres": sum,
		"note": "The style vote ran over the year (tags 0.4, sound 0.4, SXSW genre text 0.2) and was logged (refresh_log category genres). " +
			"A person's choice (set_artist_genre) is kept; only its candidates and disputed were refreshed.",
	})
}

func (t *Tools) registerGenre(s *mcp.Server) {
	f := false
	mcp.AddTool(s, &mcp.Tool{Name: "set_artist_genre",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true, Title: "Settle an artist's Discogs genre and style"},
		Description: "Settle an artist's Discogs genre and style as a person decided it (artist_id, or year and name; genre; style optional, within that genre, " +
			"one of the sound model's Discogs classes; note). Vote runs never overwrite it; they only refresh its candidates and disputed. " +
			"clear: true removes the person's choice and lets the vote decide again. Needs the sxsw-write group."}, t.SetArtistGenre)
}
