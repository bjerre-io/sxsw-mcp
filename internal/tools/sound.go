package tools

import (
	"context"
	"errors"

	"github.com/bjerre-io/sxsw-mcp/internal/genre"
	"github.com/bjerre-io/sxsw-mcp/internal/sound"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Read tools over the sound analysis: one artist's sound (artist_sound), and the
// lineup acts that sound like one artist or a set of them (sounds_like).

type ArtistSoundArgs struct {
	ArtistID *int64  `json:"artist_id,omitempty" jsonschema:"the artist's id; or year and name"`
	Year     *int    `json:"year,omitempty"`
	Name     *string `json:"name,omitempty" jsonschema:"the artist's name in the tracker (with year)"`
}

func (t *Tools) ArtistSound(ctx context.Context, req *mcp.CallToolRequest, a ArtistSoundArgs) (*mcp.CallToolResult, any, error) {
	out := map[string]any{}
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		id, year, err := resolveArtist(ctx, tx, a.ArtistID, a.Year, a.Name)
		if err != nil {
			return err
		}
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM artists WHERE id = $1`, id).Scan(&name); err != nil {
			return err
		}
		out["artist_id"], out["name"], out["year"] = id, name, year
		f, err := sound.ReadFeatures(ctx, tx, id)
		if err != nil {
			return err
		}
		out["sound"] = f
		if f == nil {
			out["note"] = "Not analysed yet; start_enrichment what=sound wakes the worker."
		}
		tr, err := sound.ReadTracks(ctx, tx, id)
		if err != nil {
			return err
		}
		out["tracks"] = tr
		g, err := genre.Artist(ctx, tx, id)
		if err != nil {
			return err
		}
		out["genre"] = g
		nb, err := sound.ReadNeighbours(ctx, tx, id, sound.Neighbours)
		if err != nil {
			return err
		}
		out["neighbours"] = nb
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

type SoundsLikeArgs struct {
	Artist   *string  `json:"artist,omitempty" jsonschema:"one artist's name (with year); or artist_id; or artists"`
	ArtistID *int64   `json:"artist_id,omitempty"`
	Artists  []string `json:"artists,omitempty" jsonschema:"up to 5 artists' names of one year: acts nearest to the mean of their sound"`
	Year     *int     `json:"year,omitempty" jsonschema:"festival year of the names (default: the latest)"`
	Limit    *int     `json:"limit,omitempty" jsonschema:"at most this many (default 10, max 50)"`
}

func (t *Tools) SoundsLike(ctx context.Context, req *mcp.CallToolRequest, a SoundsLikeArgs) (*mcp.CallToolResult, any, error) {
	limit := 10
	if a.Limit != nil {
		limit = min(max(*a.Limit, 1), 50)
	}
	var names []string
	switch {
	case len(a.Artists) > 5:
		return toolError(errors.New("artists: at most 5"))
	case len(a.Artists) > 0 && (a.Artist != nil || a.ArtistID != nil):
		return toolError(errors.New("give artist, artist_id or artists, not more than one"))
	case len(a.Artists) > 0:
		names = a.Artists
	case a.Artist != nil && a.ArtistID != nil:
		return toolError(errors.New("give artist or artist_id, not both"))
	case a.Artist != nil:
		names = []string{*a.Artist}
	case a.ArtistID == nil:
		return toolError(errors.New("give artist, artist_id or artists"))
	}
	out := map[string]any{}
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		var ids []int64
		year := 0
		if a.ArtistID != nil {
			id, y, err := resolveArtist(ctx, tx, a.ArtistID, nil, nil)
			if err != nil {
				return err
			}
			ids, year = []int64{id}, y
		} else {
			if a.Year != nil {
				year = *a.Year
			} else if err := tx.QueryRow(ctx, `SELECT coalesce(max(year), 0) FROM artists`).Scan(&year); err != nil {
				return err
			}
			for _, n := range names {
				nm := n
				id, _, err := resolveArtist(ctx, tx, nil, &year, &nm)
				if err != nil {
					return errors.New(n + ": " + err.Error())
				}
				ids = append(ids, id)
			}
		}
		out["year"] = year
		if len(ids) == 1 {
			id := ids[0]
			var name string
			var status *string
			if err := tx.QueryRow(ctx, `SELECT a.name, s.status FROM artists a LEFT JOIN artist_sound s ON s.artist_id = a.id WHERE a.id = $1`,
				id).Scan(&name, &status); err != nil {
				return err
			}
			out["artist"] = map[string]any{"artist_id": id, "name": name, "status": status}
			nb, err := sound.ReadNeighbours(ctx, tx, id, limit)
			if err != nil {
				return err
			}
			out["how"] = "stored sound neighbours (artist_similar source sound), nearest first"
			out["like"] = nb
			if status == nil || *status != "ok" {
				out["note"] = "No neighbours: only artists with status ok (two or more clips) have them."
			}
			return nil
		}
		inputs, ms, likes, err := sound.LikeSet(ctx, tx, year, ids, limit)
		if err != nil {
			return err
		}
		out["inputs"], out["model_set"], out["like"] = inputs, ms, likes
		out["how"] = "the year's ok artists by cosine to the mean of the inputs' sound embeddings (same model_set only), inputs left out"
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) registerSound(s *mcp.Server) {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(s, &mcp.Tool{Name: "artist_sound", Annotations: ro,
		Description: "What one artist sounds like (artist_id, or year and name), from preview clips: status (ok, too_few_clips, no_identity), model_set, " +
			"analysed, clips; tempo_feel with the BPM range, loudness (lufs, lra), danceability, voice, approachability, engagement, spread; " +
			"top moods, instruments and Discogs styles (styles_unsure: the model is unsure); a short sound line; the tracks analysed " +
			"(title, source, bpm, key, mode, lufs, top_style); the chosen Discogs genre and style; and the sound neighbours (rank, name, cosine, " +
			"listener_similar when the two are also similar by listeners). Neighbours only for status ok. " + sound.LineRules}, t.ArtistSound)
	mcp.AddTool(s, &mcp.Tool{Name: "sounds_like", Annotations: ro,
		Description: "Lineup acts that sound like an artist (artist or artist_id: its stored sound neighbours) or like a set of up to 5 artists " +
			"(artists: the year's analysed acts ranked by cosine to the mean of their sound, the inputs left out; inputs analysed with " +
			"another model_set, or not ok, are listed as not used). year defaults to the latest; limit 10 (max 50). Sound-based, not listener-based."}, t.SoundsLike)
}
