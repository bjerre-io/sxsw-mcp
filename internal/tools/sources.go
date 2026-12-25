package tools

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/enrich"
	"github.com/bjerre-io/sxsw-mcp/internal/genre"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tools for an artist's outside sources (docver set sxsw-artist-insights). record_lastfm
// is what the Last.fm refresh routine calls, once per artist, with what the Last.fm
// connector returned; set_artist_id is for a person settling an identity.

type LastfmTag struct {
	Tag string `json:"tag"`
}

type LastfmSimilar struct {
	Name  string  `json:"name"`
	Match float64 `json:"match" jsonschema:"Last.fm's similarity, 0-1 (100% = 1)"`
}

type RecordLastfmArgs struct {
	Year      int             `json:"year" jsonschema:"festival year"`
	Name      string          `json:"name" jsonschema:"the artist's name in the tracker"`
	Match     string          `json:"match" jsonschema:"match, shared_name (the page mixes several acts), uncertain or not_found"`
	Page      *string         `json:"page,omitempty" jsonschema:"the Last.fm page's name as Last.fm spells it; required unless not_found"`
	Listeners *int            `json:"listeners,omitempty"`
	Plays     *int64          `json:"plays,omitempty"`
	Tags      []LastfmTag     `json:"tags,omitempty" jsonschema:"the page's top tags in Last.fm's order; weighted by rank"`
	Similar   []LastfmSimilar `json:"similar,omitempty" jsonschema:"similar artists with Last.fm's match"`
	TopTracks []string        `json:"top_tracks,omitempty" jsonschema:"the page's top tracks, most played first (get_artist_top_tracks); used to find the artist's YouTube videos"`
	Note      *string         `json:"note,omitempty" jsonschema:"why the match is what it is, for shared_name and uncertain"`
}

type SetArtistIDArgs struct {
	Year         int     `json:"year"`
	Name         string  `json:"name" jsonschema:"the artist's name in the tracker"`
	Source       string  `json:"source" jsonschema:"musicbrainz, lastfm, deezer, discogs, youtube (their channel), youtube_topic (the auto-generated '- Topic' channel) or spotify"`
	Match        string  `json:"match" jsonschema:"match, shared_name, uncertain or not_found"`
	ExternalID   *string `json:"external_id,omitempty" jsonschema:"MBID, Deezer artist id, YouTube channel id (UC…), Spotify artist id, or that page's address; for lastfm the page name"`
	ExternalName *string `json:"external_name,omitempty"`
	Note         *string `json:"note,omitempty"`
}

// idForms: what an id looks like in the sources that are asked by it, alone or at the end of
// its page's address. Anything else there would fail in every run.
var idForms = map[string]*regexp.Regexp{
	"musicbrainz":   regexp.MustCompile(`^(?:https?://(?:\w+\.)?musicbrainz\.org/artist/)?([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})(?:[/?#].*)?$`),
	"deezer":        regexp.MustCompile(`^(?:https?://(?:www\.)?deezer\.com/(?:[a-z]{2}/)?artist/)?(\d+)(?:[/?#].*)?$`),
	"youtube":       regexp.MustCompile(`^(?:https?://(?:\w+\.)?youtube\.com/channel/)?(UC[A-Za-z0-9_-]{22})(?:[/?#].*)?$`),
	"youtube_topic": regexp.MustCompile(`^(?:https?://(?:\w+\.)?youtube\.com/channel/)?(UC[A-Za-z0-9_-]{22})(?:[/?#].*)?$`),
	"spotify":       enrich.SpotifyArtistForm(),
}

var matchValues = map[string]bool{"match": true, "shared_name": true, "uncertain": true, "not_found": true}

func artistID(ctx context.Context, tx pgx.Tx, year int, name string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM artists WHERE year = $1 AND name = $2`, year, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("no artist %q in %d; search finds names", name, year)
	}
	return id, err
}

// tagWeight: Last.fm's top tags come in order of their count; the connector gives no
// counts, so the weight falls with rank, 1 for the first tag down to 0.1.
func tagWeight(rank int) float64 {
	return max(1-0.1*float64(rank), 0.1)
}

// revote runs the style vote again for one artist.
func revote(ctx context.Context, tx pgx.Tx, year int, id int64) error {
	if err := genre.Lock(ctx, tx, year); err != nil {
		return err
	}
	_, err := genre.Refresh(ctx, tx, year, id)
	return err
}

// forget drops what came from an entry that is not the artist's, and its votes.
func forget(ctx context.Context, tx pgx.Tx, year int, id int64, source string) error {
	if err := enrich.Forget(ctx, tx, id, source); err != nil {
		return err
	}
	return revote(ctx, tx, year, id)
}

func (t *Tools) RecordLastfm(ctx context.Context, req *mcp.CallToolRequest, a RecordLastfmArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	if !matchValues[a.Match] {
		return toolError(fmt.Errorf("match must be match, shared_name, uncertain or not_found"))
	}
	if a.Match != "not_found" && (a.Page == nil || *a.Page == "") {
		return toolError(errors.New("page is required unless match is not_found"))
	}
	today := time.Now().UTC().Format(time.DateOnly)
	out := map[string]any{"name": a.Name}
	err := t.writeTx(ctx, func(tx pgx.Tx) error {
		id, err := artistID(ctx, tx, a.Year, a.Name)
		if err != nil {
			return err
		}
		was, err := enrich.Matched(ctx, tx, id, "lastfm")
		if err != nil {
			return err
		}
		var how, personMatch, personPage *string
		tx.QueryRow(ctx, `SELECT how, match, external_id FROM artist_ids WHERE artist_id = $1 AND source = 'lastfm'`, id).Scan(&how, &personMatch, &personPage)
		if how != nil && *how == "person" {
			// A person's identity stands: its match decides what is stored.
			out["identity"] = "kept (settled by a person)"
			if *personMatch == "match" && personPage != nil && a.Page != nil && !strings.EqualFold(*personPage, *a.Page) {
				out["stored"] = fmt.Sprintf("nothing: a person settled the page %q, and this is of %q; look that one up", *personPage, *a.Page)
				return nil
			}
			a.Match = *personMatch
			if personPage != nil {
				a.Page = personPage
			}
		} else {
			if _, err := tx.Exec(ctx, `
				INSERT INTO artist_ids (artist_id, source, external_id, external_name, match, how, note, checked)
				VALUES ($1, 'lastfm', $2, $2, $3, 'tags', $4, $5)
				ON CONFLICT (artist_id, source) DO UPDATE SET external_id = EXCLUDED.external_id,
				  external_name = EXCLUDED.external_name, match = EXCLUDED.match, how = EXCLUDED.how,
				  note = EXCLUDED.note, checked = EXCLUDED.checked`,
				id, a.Page, a.Match, a.Note, today); err != nil {
				return err
			}
			out["identity"] = a.Match
		}
		// The summary on artists, as the tools show it first.
		if _, err := tx.Exec(ctx, `UPDATE artists SET lastfm_name = $2, lastfm_listeners = $3, lastfm_plays = $4,
			lastfm_match = $5, lastfm_checked = $6 WHERE id = $1`, id, a.Page, a.Listeners, a.Plays, a.Match, today); err != nil {
			return err
		}
		// Figures, tags and edges only for a page that is this act's alone.
		if a.Match != "match" || was != "" && a.Page != nil && !strings.EqualFold(was, *a.Page) {
			if err := forget(ctx, tx, a.Year, id, "lastfm"); err != nil {
				return err
			}
		}
		if a.Match != "match" {
			out["stored"] = "identity only (not a match)"
			return nil
		}
		if a.Listeners != nil || a.Plays != nil {
			if _, err := tx.Exec(ctx, `
				INSERT INTO artist_stats (artist_id, source, taken, listeners, plays) VALUES ($1, 'lastfm', $2, $3, $4)
				ON CONFLICT (artist_id, source, taken) DO UPDATE SET listeners = EXCLUDED.listeners, plays = EXCLUDED.plays`,
				id, today, a.Listeners, a.Plays); err != nil {
				return err
			}
		}
		if a.Tags != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM artist_tags WHERE artist_id = $1 AND source = 'lastfm'`, id); err != nil {
				return err
			}
			seen := map[string]bool{}
			for _, tg := range a.Tags {
				tag := strings.ToLower(strings.TrimSpace(tg.Tag))
				if tag == "" || seen[tag] {
					continue
				}
				if _, err := tx.Exec(ctx, `INSERT INTO artist_tags (artist_id, source, tag, weight, taken) VALUES ($1, 'lastfm', $2, $3, $4)`,
					id, tag, tagWeight(len(seen)), today); err != nil {
					return err
				}
				seen[tag] = true
			}
			out["tags"] = len(seen)
			// the tags vote in the style vote: rerun it for this artist
			if err := revote(ctx, tx, a.Year, id); err != nil {
				return err
			}
		}
		if a.Similar != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM artist_similar WHERE artist_id = $1 AND source = 'lastfm'`, id); err != nil {
				return err
			}
			seen := map[string]bool{}
			for _, s := range a.Similar {
				name := strings.TrimSpace(s.Name)
				if name == "" || seen[strings.ToLower(name)] {
					continue
				}
				if s.Match < 0 || s.Match > 1 {
					return fmt.Errorf("similar %q: match %v is not between 0 and 1", name, s.Match)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO artist_similar (artist_id, source, other_name, weight, taken) VALUES ($1, 'lastfm', $2, $3, $4)`,
					id, name, s.Match, today); err != nil {
					return err
				}
				seen[strings.ToLower(name)] = true
			}
			out["similar"] = len(seen)
		}
		if a.TopTracks != nil {
			if err := enrich.WriteTopTracks(ctx, tx, id, "lastfm", a.TopTracks, today); err != nil {
				return err
			}
			out["top_tracks"] = len(a.TopTracks)
		}
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) SetArtistID(ctx context.Context, req *mcp.CallToolRequest, a SetArtistIDArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	if !matchValues[a.Match] {
		return toolError(fmt.Errorf("match must be match, shared_name, uncertain or not_found"))
	}
	if form := idForms[a.Source]; form != nil && a.ExternalID != nil && *a.ExternalID != "" {
		m := form.FindStringSubmatch(strings.TrimSpace(*a.ExternalID))
		if m == nil {
			return toolError(fmt.Errorf("external_id %q is not an id of %s: want an MBID, a Deezer artist number, a YouTube channel id (UC…) or a Spotify artist id, or that page's address", *a.ExternalID, a.Source))
		}
		a.ExternalID = &m[1]
	} else if a.Source == "spotify" && a.Match == "match" {
		return toolError(errors.New("external_id is required: the artist's address in Spotify"))
	}
	err := t.writeTx(ctx, func(tx pgx.Tx) error {
		id, err := artistID(ctx, tx, a.Year, a.Name)
		if err != nil {
			return err
		}
		was, err := enrich.Matched(ctx, tx, id, a.Source)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `
			INSERT INTO artist_ids (artist_id, source, external_id, external_name, match, how, note, checked)
			VALUES ($1, $2, $3, $4, $5, 'person', $6, current_date)
			ON CONFLICT (artist_id, source) DO UPDATE SET external_id = EXCLUDED.external_id,
			  external_name = EXCLUDED.external_name, match = EXCLUDED.match, how = 'person',
			  note = EXCLUDED.note, checked = EXCLUDED.checked`,
			id, a.Source, a.ExternalID, a.ExternalName, a.Match, a.Note); err != nil {
			return err
		}
		if a.Source == "spotify" { // all that is kept from there is the playlist
			return enrich.SpotifyChanged(ctx, tx, id)
		}
		now := ""
		if a.Match == "match" && a.ExternalID != nil {
			now = *a.ExternalID
		}
		if now != "" && (was == "" || strings.EqualFold(was, now)) {
			return nil
		}
		// What is stored is another act's.
		switch a.Source {
		case "lastfm":
			if _, err := tx.Exec(ctx, `UPDATE artists SET lastfm_name = $2, lastfm_match = $3, lastfm_listeners = NULL, lastfm_plays = NULL,
				lastfm_checked = NULL WHERE id = $1`, id, a.ExternalID, a.Match); err != nil {
				return err
			}
		case "youtube":
			if was == "" {
				break
			}
			if _, err := tx.Exec(ctx, `DELETE FROM artist_videos WHERE artist_id = $1 AND channel_id = $2 AND kind <> 'sxsw' AND how <> 'person' AND NOT hidden`, id, was); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE youtube_checks SET popular_checked = NULL, live_checked = NULL WHERE artist_id = $1`, id); err != nil {
				return err
			}
		}
		return forget(ctx, tx, a.Year, id, a.Source)
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"name": a.Name, "source": a.Source, "match": a.Match, "how": "person"})
}

func (t *Tools) registerSources(s *mcp.Server) {
	f := false
	mcp.AddTool(s, &mcp.Tool{Name: "record_lastfm",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true, Title: "Record an artist's Last.fm data"},
		Description: "Record what Last.fm says about one showcase artist (key: year, name): which page is theirs and how sure (match, shared_name, uncertain, not_found), listeners, plays, top tags in order, similar artists with their match 0-1. " +
			"Figures, tags, similar artists and top tracks are stored only for match; those stored before are deleted when the page is no longer theirs, or is another one. Replaces the artist's earlier Last.fm tags and similar artists; adds a dated listening snapshot; updates the lastfm_* columns on artists. " +
			"An identity a person settled (set_artist_id) is kept, and nothing is stored from another page than theirs. Needs the sxsw-write group."}, t.RecordLastfm)
	mcp.AddTool(s, &mcp.Tool{Name: "set_artist_id",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true, Title: "Settle an artist's identity in a source"},
		Description: "Settle which entry in an outside source (musicbrainz, lastfm, deezer, discogs, youtube, youtube_topic, spotify) is a showcase artist, as a person decided it. Jobs and routines don't overwrite it, and go on fetching what it says. What was stored from another entry (figures, tags, similar artists, top tracks, a playlist) is deleted. Needs the sxsw-write group."}, t.SetArtistID)
}
