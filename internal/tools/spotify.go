package tools

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/enrich"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tools for the Spotify step of the refresh routine (docver sxsw-web, changes/spotify.md):
// which acts to look up, and what was found. The server judges whose playlist it is.

type SpotifyTodoArgs struct {
	Year          int  `json:"year"`
	OlderThanDays *int `json:"older_than_days,omitempty" jsonschema:"also artists looked up longer ago than this (default 30)"`
	Limit         *int `json:"limit,omitempty" jsonschema:"at most this many (default 25, max 200)"`
}

type SpotifyArtistArg struct {
	Name string `json:"name" jsonschema:"as Spotify spells it"`
	ID   string `json:"id" jsonschema:"the artist's id, spotify:artist: URI or address"`
}

type SpotifySongArg struct {
	Title   string             `json:"title"`
	Artists []SpotifyArtistArg `json:"artists" jsonschema:"all artists of the song"`
}

type SpotifyPlaylistArg struct {
	Playlist string           `json:"playlist" jsonschema:"the playlist's spotify:playlist: URI or address"`
	Name     string           `json:"name" jsonschema:"the playlist's name as Spotify has it"`
	MadeBy   string           `json:"made_by" jsonschema:"who made it (its creator's name): Spotify for the ones that count"`
	Songs    []SpotifySongArg `json:"songs" jsonschema:"songs of the playlist with their artists: the first five, and every one that may be among the songs the tracker has"`
}

type RecordSpotifyArgs struct {
	Year      int                  `json:"year" jsonschema:"festival year"`
	Name      string               `json:"name" jsonschema:"the artist's name in the tracker"`
	Playlists []SpotifyPlaylistArg `json:"playlists" jsonschema:"every playlist called This Is and the act's name, made by Spotify; there may be several, of different artists. Empty: looked, and there is none"`
}

func (t *Tools) SpotifyTodo(ctx context.Context, req *mcp.CallToolRequest, a SpotifyTodoArgs) (*mcp.CallToolResult, any, error) {
	days, limit := 30, 25
	if a.OlderThanDays != nil {
		days = *a.OlderThanDays
	}
	if a.Limit != nil {
		limit = min(max(*a.Limit, 1), 200)
	}
	var out map[string]any
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		// Not the acts of which a person said that no artist there is surely theirs.
		const due = `
			FROM artists a
			LEFT JOIN artist_playlists p ON p.artist_id = a.id
			LEFT JOIN artist_ids i ON i.artist_id = a.id AND i.source = 'spotify'
			WHERE a.year = $1 AND (p.checked IS NULL OR p.checked < current_date - $2::int)
			  AND NOT coalesce(i.how = 'person' AND i.match <> 'match', false)`
		rows, err := rowsJSON(ctx, tx, `
			SELECT a.id, a.name, p.checked::text AS checked,
			       CASE WHEN i.match = 'match' THEN 'spotify:artist:' || i.external_id END AS spotify_artist`+due+`
			ORDER BY p.checked NULLS FIRST, a.name
			LIMIT $3`, a.Year, days, limit)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r["songs"], err = enrich.Songs(ctx, tx, r["id"].(int64), r["name"].(string)); err != nil {
				return err
			}
			delete(r, "id")
		}
		var left int
		if err := tx.QueryRow(ctx, `SELECT count(*)`+due, a.Year, days).Scan(&left); err != nil {
			return err
		}
		out = map[string]any{
			"artists": rows,
			"due":     left,
			"how": "For each artist: look for the playlist \"This Is <name>\" with the Spotify connector (query_catalog, creator Spotify, entity_types COLLECTION, limit 5, but 10 for a name of one word, which others often have too; ten queries in one call). " +
				"Where that gives no playlist of exactly that name, or, with spotify_artist here, only another artist's, look once more without the creator: either search alone misses some, above all of short names. " +
				"Take every playlist of exactly that name (case and punctuation aside) made by Spotify: there may be several, of different artists. " +
				"Read its songs (get_collection_items, page_size 50) and call record_spotify with the playlist, its name, made_by, and songs with all their artists: " +
				"the first five, and every one that may be among `songs` here. Report what Spotify says; don't decide whether it is the right act, the tracker does, by who the songs are by. " +
				"No such playlist: record_spotify with playlists empty. Spotify not answering is not an answer: leave the artist for the next run. " +
				"Finish with log_refresh (category spotify).",
		}
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) RecordSpotify(ctx context.Context, req *mcp.CallToolRequest, a RecordSpotifyArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	var found []enrich.ThisIs
	for _, p := range a.Playlists {
		f := enrich.ThisIs{ID: enrich.SpotifyPlaylistID(p.Playlist), Name: p.Name, MadeBy: p.MadeBy}
		if f.ID == "" {
			return toolError(fmt.Errorf("playlist %q is not a Spotify playlist's address or URI", p.Playlist))
		}
		if len(p.Songs) == 0 {
			return toolError(fmt.Errorf("playlist %q has no songs: they tell whose it is", p.Playlist))
		}
		for _, s := range p.Songs {
			song := enrich.SpotifySong{Title: s.Title}
			for _, x := range s.Artists {
				id := enrich.SpotifyArtistID(x.ID)
				if id == "" {
					return toolError(fmt.Errorf("song %q: %q is not a Spotify artist's id, URI or address", s.Title, x.ID))
				}
				song.Artists = append(song.Artists, enrich.SpotifyArtist{ID: id, Name: x.Name})
			}
			if len(song.Artists) == 0 {
				return toolError(errors.New("every song needs its artists: they tell whose the playlist is"))
			}
			f.Songs = append(f.Songs, song)
		}
		found = append(found, f)
	}
	var out map[string]any
	err := t.writeTx(ctx, func(tx pgx.Tx) error {
		id, err := artistID(ctx, tx, a.Year, a.Name)
		if err != nil {
			return err
		}
		out, err = enrich.RecordSpotify(ctx, tx, id, a.Name, found, time.Now().UTC().Format(time.DateOnly))
		return err
	})
	if err != nil {
		return toolError(err)
	}
	out["name"] = a.Name
	return result(out)
}

func (t *Tools) registerSpotify(s *mcp.Server) {
	f := false
	mcp.AddTool(s, &mcp.Tool{Name: "spotify_todo", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Description: "The Spotify step's work list: a year's artists whose \"This Is\" playlist was never looked up or longer ago than older_than_days, with their Spotify artist if known, the songs the tracker has of them, and how to look one up and record it."}, t.SpotifyTodo)
	mcp.AddTool(s, &mcp.Tool{Name: "record_spotify",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true, Title: "Record an artist's Spotify playlist"},
		Description: "Record the \"This Is\" playlists Spotify has under a showcase artist's name (key: year, name), with songs and who they are by; empty when there is none. The tracker decides whose a playlist is: it links one whose songs are by the act's known Spotify artist, or, when that isn't known, by an artist of the act's name with a song the tracker has. Others are not linked; an unsure one is kept for a person (identity_review, set_artist_id). " +
			"Keeps the addresses of the playlist and the artist, not the songs. Needs the sxsw-write group."}, t.RecordSpotify)
}
