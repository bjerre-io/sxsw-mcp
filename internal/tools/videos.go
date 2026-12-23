package tools

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// YouTube links per artist (docver set sxsw-artist-insights, changes/youtube-links.md):
// the SXSW playlist's pick, three popular songs, up to two live performances. The run
// finds them; a person can drop a wrong one or add one.

type VideoArgs struct {
	Year    int    `json:"year"`
	Name    string `json:"name" jsonschema:"the artist's name in the tracker"`
	VideoID string `json:"video_id" jsonschema:"the YouTube video id or its watch/youtu.be URL"`
}

type AddVideoArgs struct {
	VideoArgs
	Kind string `json:"kind" jsonschema:"sxsw, popular or live"`
}

var videoID = regexp.MustCompile(`(?:v=|youtu\.be/|/shorts/|/live/|^)([A-Za-z0-9_-]{11})(?:[?&#/]|$)`)

func parseVideoID(s string) (string, error) {
	if m := videoID.FindStringSubmatch(s); m != nil {
		return m[1], nil
	}
	return "", fmt.Errorf("%q is not a YouTube video id or URL", s)
}

func (t *Tools) ArtistVideos(ctx context.Context, req *mcp.CallToolRequest, a ArtistSourcesArgs) (*mcp.CallToolResult, any, error) {
	out := map[string]any{"name": a.Name, "year": a.Year}
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `SELECT id FROM artists WHERE year = $1 AND name = $2`, a.Year, a.Name).Scan(&id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errors.New("no such artist; search finds names")
			}
			return err
		}
		rows, err := rowsJSON(ctx, tx, `
			SELECT kind, rank, 'https://www.youtube.com/watch?v=' || video_id AS url, title, channel_title,
			       views, duration_s, published::date::text AS published, track,
			       CASE how WHEN 'channel' THEN 'from the artist''s channel'
			                WHEN 'search' THEN 'from a YouTube search'
			                WHEN 'sxsw-playlist' THEN 'SXSW''s showcase playlist'
			                ELSE 'added by a person' END AS why,
			       taken::text AS refreshed
			FROM artist_videos WHERE artist_id = $1 AND NOT hidden
			ORDER BY array_position(array['sxsw','popular','live'], kind), rank`, id)
		if err != nil {
			return err
		}
		out["videos"] = rows
		ids, err := rowsJSON(ctx, tx, `SELECT source, match, external_id AS channel_id, external_name AS channel, how, note
			FROM artist_ids WHERE artist_id = $1 AND source IN ('youtube', 'youtube_topic') ORDER BY source`, id)
		if err != nil {
			return err
		}
		out["channels"] = ids
		var hidden int
		tx.QueryRow(ctx, `SELECT count(*) FROM artist_videos WHERE artist_id = $1 AND hidden`, id).Scan(&hidden)
		if hidden > 0 {
			out["hidden"] = hidden
		}
		if len(rows) == 0 {
			out["note"] = "No links yet: the YouTube step hasn't reached this artist, found no channel of theirs, or found nothing it could vouch for. enrichment_status shows the quota and what's left."
		}
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) HideVideo(ctx context.Context, req *mcp.CallToolRequest, a VideoArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	vid, err := parseVideoID(a.VideoID)
	if err != nil {
		return toolError(err)
	}
	err = t.writeTx(ctx, func(tx pgx.Tx) error {
		id, err := artistID(ctx, tx, a.Year, a.Name)
		if err != nil {
			return err
		}
		// A hidden row keeps only the id: it is a "never this one" marker, not YouTube data.
		_, err = tx.Exec(ctx, `
			INSERT INTO artist_videos (artist_id, video_id, kind, how, hidden) VALUES ($1, $2, 'popular', 'person', true)
			ON CONFLICT (artist_id, video_id) DO UPDATE SET hidden = true, title = NULL, channel_id = NULL,
			  channel_title = NULL, published = NULL, duration_s = NULL, views = NULL`, id, vid)
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"name": a.Name, "video_id": vid, "hidden": true,
		"note": "Never picked again for this artist; the next YouTube run fills the gap."})
}

func (t *Tools) AddVideo(ctx context.Context, req *mcp.CallToolRequest, a AddVideoArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	if a.Kind != "sxsw" && a.Kind != "popular" && a.Kind != "live" {
		return toolError(errors.New("kind must be sxsw, popular or live"))
	}
	vid, err := parseVideoID(a.VideoID)
	if err != nil {
		return toolError(err)
	}
	err = t.writeTx(ctx, func(tx pgx.Tx) error {
		id, err := artistID(ctx, tx, a.Year, a.Name)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO artist_videos (artist_id, video_id, kind, rank, how, hidden)
			VALUES ($1, $2, $3, 0, 'person', false)
			ON CONFLICT (artist_id, video_id) DO UPDATE SET kind = EXCLUDED.kind, rank = 0, how = 'person', hidden = false`,
			id, vid, a.Kind)
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"name": a.Name, "video_id": vid, "kind": a.Kind,
		"note": "Kept across refreshes and shown first of its kind; its title and views are filled in by the next YouTube run."})
}

func (t *Tools) registerVideos(s *mcp.Server) {
	f := false
	mcp.AddTool(s, &mcp.Tool{Name: "artist_videos", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Description: "One artist's YouTube links to listen before deciding: SXSW's own showcase-playlist pick, up to three popular songs and up to two live performances, with title, channel, views, length and why each was picked; and which channel is theirs."}, t.ArtistVideos)
	mcp.AddTool(s, &mcp.Tool{Name: "hide_video",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true, Title: "Drop a wrong YouTube link"},
		Description: "Drop a YouTube link that is wrong for an artist (another band, not representative). It is never picked again for them; the next run fills the gap. Needs the sxsw-write group."}, t.HideVideo)
	mcp.AddTool(s, &mcp.Tool{Name: "add_video",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true, Title: "Add a YouTube link"},
		Description: "Add a YouTube link for an artist as sxsw, popular or live. Kept across refreshes and shown first of its kind. Needs the sxsw-write group."}, t.AddVideo)
}
