package tools

import (
	"context"
	"errors"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/enrich"
	"github.com/bjerre-io/sxsw-mcp/internal/genre"
	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/bjerre-io/sxsw-mcp/internal/research"
	"github.com/bjerre-io/sxsw-mcp/internal/sound"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tools for running the artist-insights work from an MCP client (Claude, Claude Duet):
// what the Last.fm routine should look up next, one artist's sources at a glance, the
// identities a person should settle, and starting the MusicBrainz/Deezer run.

type LastfmTodoArgs struct {
	Year          int  `json:"year"`
	OlderThanDays *int `json:"older_than_days,omitempty" jsonschema:"also artists checked longer ago than this (default 6)"`
	Limit         *int `json:"limit,omitempty" jsonschema:"at most this many (default 25, max 200)"`
}

type ArtistSourcesArgs struct {
	Year int    `json:"year"`
	Name string `json:"name" jsonschema:"the artist's name in the tracker"`
}

type YearArgs struct {
	Year int `json:"year"`
}

// whatSound: start_enrichment's what for a sound run (the worker, not Go enrichment).
const whatSound = sound.Category

// whatGenres: start_enrichment's what for the style vote over a year (synchronous).
const whatGenres = genre.Category

type StartEnrichmentArgs struct {
	Year *int    `json:"year,omitempty" jsonschema:"festival year (default: the latest)"`
	What *string `json:"what,omitempty" jsonschema:"all (default: musicbrainz_deezer then youtube), musicbrainz_deezer, youtube, sound (wakes the sxsw-sound worker; not part of all) or genres (reruns the style vote now)"`
}

func rowsJSON(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]map[string]any, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToMap)
}

func (t *Tools) LastfmTodo(ctx context.Context, req *mcp.CallToolRequest, a LastfmTodoArgs) (*mcp.CallToolResult, any, error) {
	days, limit := 6, 25
	if a.OlderThanDays != nil {
		days = *a.OlderThanDays
	}
	if a.Limit != nil {
		limit = min(max(*a.Limit, 1), 200)
	}
	var out map[string]any
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		// Also a match without figures yet, tried again the next day.
		const due = `
			FROM artists a
			LEFT JOIN artist_ids i ON i.artist_id = a.id AND i.source = 'lastfm'
			LEFT JOIN artist_ids mb ON mb.artist_id = a.id AND mb.source = 'musicbrainz' AND mb.match = 'match'
			WHERE a.year = $1
			  AND (a.lastfm_checked IS NULL OR a.lastfm_checked < current_date - $2::int
			       OR NOT EXISTS (SELECT 1 FROM artist_stats s WHERE s.artist_id = a.id AND s.source = 'lastfm')
			          AND coalesce(i.match, a.lastfm_match) = 'match'
			          AND a.lastfm_checked < current_date)`
		rows, err := rowsJSON(ctx, tx, `
			SELECT a.name, a.country, a.hometown, a.genre,
			       coalesce(i.external_id, a.lastfm_name) AS page, coalesce(i.match, a.lastfm_match) AS match,
			       a.lastfm_checked::text AS checked, coalesce(i.how = 'person', false) AS settled_by_person,
			       mb.external_id AS mbid`+due+`
			ORDER BY a.lastfm_checked NULLS FIRST, a.name
			LIMIT $3`, a.Year, days, limit)
		if err != nil {
			return err
		}
		var left int
		if err := tx.QueryRow(ctx, `SELECT count(*)`+due, a.Year, days).Scan(&left); err != nil {
			return err
		}
		out = map[string]any{
			"artists": rows,
			"due":     left,
			"how": "For each artist: look the page up with the Last.fm connector (get_artist_info by page if given, else by name; " +
				"get_similar_artists, get_artist_top_tracks), check its tags and bio against country, hometown and genre, then call record_lastfm with " +
				"match (match, shared_name, uncertain, not_found), page, listeners, plays, tags in order, similar with match 0-1, top_tracks in order. " +
				"settled_by_person: use that page, the match is already decided. Finish with log_refresh (category lastfm).",
		}
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) ArtistSources(ctx context.Context, req *mcp.CallToolRequest, a ArtistSourcesArgs) (*mcp.CallToolResult, any, error) {
	out := map[string]any{"name": a.Name, "year": a.Year}
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		id, err := artistID(ctx, tx, a.Year, a.Name)
		if err != nil {
			return err
		}
		g, err := artistGenre(ctx, tx, id)
		if err != nil {
			return err
		}
		out["genre"] = g
		if out["research"], err = research.Read(ctx, tx, id, false); err != nil {
			return err
		}
		if f, err := sound.ReadFeatures(ctx, tx, id); err != nil {
			return err
		} else if f != nil {
			out["sound"] = map[string]any{"status": f.Status, "model_set": f.ModelSet, "analysed": f.Analysed, "clips": f.Clips,
				"line": f.Line, "styles": f.Styles, "styles_unsure": f.StylesUnsure}
		} else {
			out["sound"] = nil
		}
		steps := []struct{ key, sql string }{
			{"artist", `SELECT country, hometown, genre, lastfm_name, lastfm_listeners, lastfm_plays,
				round(lastfm_plays::numeric / nullif(lastfm_listeners, 0), 1) AS plays_per_listener, lastfm_match, lastfm_checked::text
				FROM artists WHERE id = $1`},
			{"identities", `SELECT source, match, external_id, external_name, how, note, checked::text FROM artist_ids WHERE artist_id = $1 ORDER BY source`},
			{"snapshots", `SELECT source, taken::text, listeners, plays, fans FROM artist_stats WHERE artist_id = $1 ORDER BY source, taken DESC LIMIT 20`},
			{"tags", `SELECT source, tag, round(weight::numeric, 2) AS weight FROM artist_tags WHERE artist_id = $1 ORDER BY source, weight DESC`},
			{"similar", `SELECT source, other_name, round(weight::numeric, 2) AS weight FROM artist_similar WHERE artist_id = $1 ORDER BY source, weight DESC LIMIT 30`},
			{"videos", `SELECT kind, rank, 'https://www.youtube.com/watch?v=' || video_id AS url, title, channel_title, views, duration_s, track, how, hidden
				FROM artist_videos WHERE artist_id = $1 ORDER BY hidden, ` + items.VideoOrder},
			{"spotify_playlist", `SELECT p.url, p.spotify_artist, p.checked::text, i.external_id IS NOT NULL AS linked FROM artist_playlists p
				LEFT JOIN artist_ids i ON i.artist_id = p.artist_id AND i.source = 'spotify' AND i.match = 'match' AND i.external_id = p.spotify_artist WHERE p.artist_id = $1`},
			{"showcase_links", `SELECT other, source, round(weight::numeric, 2) AS weight FROM showcase_links WHERE year = $1 AND artist = $2
				UNION SELECT artist, source, round(weight::numeric, 2) FROM showcase_links WHERE year = $1 AND other = $2 ORDER BY 3 DESC`},
		}
		for _, s := range steps {
			args := []any{id}
			if s.key == "showcase_links" {
				args = []any{a.Year, a.Name}
			}
			rows, err := rowsJSON(ctx, tx, s.sql, args...)
			if err != nil {
				return err
			}
			if s.key == "artist" && len(rows) == 1 {
				out[s.key] = rows[0]
			} else {
				out[s.key] = rows
			}
		}
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) IdentityReview(ctx context.Context, req *mcp.CallToolRequest, a YearArgs) (*mcp.CallToolResult, any, error) {
	var out map[string]any
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		rows, err := rowsJSON(ctx, tx, `
			SELECT a.name, a.country, a.hometown, a.genre, i.source, i.match, i.external_id, i.external_name, i.note
			FROM artist_ids i JOIN artists a ON a.id = i.artist_id
			WHERE a.year = $1 AND i.match IN ('uncertain', 'shared_name') AND i.how IS DISTINCT FROM 'person'
			ORDER BY a.name, i.source`, a.Year)
		if err != nil {
			return err
		}
		shared, err := rowsJSON(ctx, tx, `SELECT a.name, d.url, d.title FROM artist_docs d JOIN artists a ON a.id = d.artist_id
			WHERE a.year = $1 AND d.several_acts ORDER BY a.name, d.id`, a.Year)
		if err != nil {
			return err
		}
		out = map[string]any{"to_settle": rows, "pages_of_several_acts": shared,
			"how": "Settle one with set_artist_id (source, match, external_id). A person's answer is kept by later runs."}
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) StartEnrichment(ctx context.Context, req *mcp.CallToolRequest, a StartEnrichmentArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	what := enrich.All
	if a.What != nil {
		what = *a.What
	}
	if what != enrich.All && what != enrich.Sources && what != enrich.YouTube && what != whatSound && what != whatGenres {
		return toolError(errors.New("what must be all, musicbrainz_deezer, youtube, sound or genres"))
	}
	if what == whatSound && t.Sound == nil {
		return toolError(errors.New("sound analysis is not configured on this server"))
	}
	if what != whatSound && what != whatGenres && t.Enrich == nil {
		return toolError(errors.New("enrichment is not configured on this server"))
	}
	year := 0
	if a.Year != nil {
		year = *a.Year
	} else if err := t.DB.QueryRow(ctx, `SELECT coalesce(max(year), 0) FROM artists`).Scan(&year); err != nil {
		return toolError(err)
	}
	var n int
	t.DB.QueryRow(ctx, `SELECT count(*) FROM artists WHERE year = $1`, year).Scan(&n)
	if n == 0 {
		return toolError(errors.New("no artists that year"))
	}
	if what == whatGenres {
		return t.startGenres(ctx, year, n)
	}
	if what == whatSound {
		t.Sound.Request(year)
		return result(map[string]any{
			"requested": true, "year": year, "artists": n, "what": what,
			"note": "The sxsw-sound worker picks the request up on its next wait (it long-polls the server), " +
				"analyses the artists due (about 5 s each) and logs the run; enrichment_status shows it under sound.",
			"sound": t.Sound.Wake(),
		})
	}
	started := t.Enrich.Start(t.Ctx, year, what)
	return result(map[string]any{
		"started": started, "year": year, "artists": n, "what": what,
		"note": "Runs in the background, about 3-4 s per artist (MusicBrainz allows one request a second); " +
			"the YouTube step stops when the day's quota is spent and carries on in the next run. " +
			"enrichment_status shows progress and the result; identity_review lists what's left to settle.",
		"status": t.Enrich.Status(),
	})
}

func (t *Tools) EnrichmentStatus(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	if t.Enrich == nil {
		return toolError(errors.New("enrichment is not configured on this server"))
	}
	out := map[string]any{"status": t.Enrich.Status()}
	if t.Sound != nil {
		snd, err := t.Sound.Status(ctx)
		if err != nil {
			return toolError(err)
		}
		out["sound"] = snd
	}
	var at time.Time
	var notes string
	logged := func(to map[string]any, category string) error {
		err := t.DB.QueryRow(ctx, `SELECT run_at, coalesce(notes, '') FROM refresh_log WHERE category = $1 ORDER BY run_at DESC LIMIT 1`, category).Scan(&at, &notes)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		to["last_logged"] = map[string]any{"run_at": at, "notes": notes}
		return err
	}
	yt := map[string]any{"key_set": t.Enrich.Cfg.YouTubeKey != "", "daily_units": t.Enrich.Cfg.YouTubeDailyUnits}
	var used int
	if err := t.DB.QueryRow(ctx, `SELECT coalesce((SELECT units FROM youtube_quota WHERE day = (now() AT TIME ZONE 'America/Los_Angeles')::date), 0)`).Scan(&used); err != nil {
		return toolError(err)
	}
	yt["units_used_today"] = used
	var noChannel, noLive int
	if err := t.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE c.channel_checked IS NULL), count(*) FILTER (WHERE c.live_checked IS NULL)
		FROM artists a LEFT JOIN youtube_checks c ON c.artist_id = a.id WHERE a.year = (SELECT max(year) FROM artists)`).Scan(&noChannel, &noLive); err != nil {
		return toolError(err)
	}
	yt["latest_year_artists_never_checked"] = map[string]int{"channel": noChannel, "live": noLive}
	if err := errors.Join(logged(out, "artist-sources"), logged(yt, "youtube")); err != nil {
		return toolError(err)
	}
	out["youtube"] = yt
	return result(out)
}

func (t *Tools) registerInsights(s *mcp.Server) {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	f := false
	mcp.AddTool(s, &mcp.Tool{Name: "lastfm_todo", Annotations: ro,
		Description: "The Last.fm routine's work list: a year's artists never looked up on Last.fm or looked up longer ago than older_than_days, with what to check the page against, and how to record each one."}, t.LastfmTodo)
	mcp.AddTool(s, &mcp.Tool{Name: "artist_sources", Annotations: ro,
		Description: "One artist's outside sources: identities in MusicBrainz, Last.fm, Deezer, YouTube and Spotify with how sure each is, listening snapshots, tags, similar artists, YouTube links, the \"This Is\" playlist in Spotify (linked: surely theirs, and shown in the app), links to other showcase acts, the chosen Discogs genre and style (genre: genre, style, source vote or person, confidence, disputed, the sources that voted, top candidates), and a sound summary (sound: status, model_set, analysed, clips, the sound line, the styles the audio suggests; artist_sound has the rest), and what the press says (research: the cited summary and the pages; artist_research has the claims)."}, t.ArtistSources)
	mcp.AddTool(s, &mcp.Tool{Name: "identity_review", Annotations: ro,
		Description: "Identities a person should settle: a year's uncertain and shared_name matches per source, with notes, and web pages that mix several acts of the name. Settle identities with set_artist_id."}, t.IdentityReview)
	mcp.AddTool(s, &mcp.Tool{Name: "enrichment_status", Annotations: ro,
		Description: "Whether an enrichment run (MusicBrainz/Deezer, YouTube) is going, the last runs' results, the YouTube quota used today, and sound analysis (last worker run, artists analysed, due and without a source for the latest year, a pending run request, model sets in use)."}, t.EnrichmentStatus)
	mcp.AddTool(s, &mcp.Tool{Name: "start_enrichment",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true, Title: "Start an enrichment run"},
		Description: "Start an enrichment run for a year in the background: musicbrainz_deezer (identities, MusicBrainz tags, Deezer fans and top tracks), youtube (channels, the SXSW playlist pick, popular songs, live performances, within the day's quota) or all (both, not sound). sound wakes the sxsw-sound worker, which analyses preview clips of the artists due and stores pace, styles and sound neighbours. genres reruns the Discogs style vote over the year at once (it also runs after each MusicBrainz/Deezer run and each sound result). One at a time; MusicBrainz/Deezer also runs weekly and YouTube daily by themselves. Needs the sxsw-write group."}, t.StartEnrichment)
}
