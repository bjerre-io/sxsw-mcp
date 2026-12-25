package enrich

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The "This Is" playlist that Spotify makes of an artist (docver sxsw-web,
// changes/spotify.md). A Claude routine finds it with Spotify's connector and reports its
// songs; whether it is the act's is decided here, by who the songs are by: names are shared.

type SpotifyArtist struct{ ID, Name string }

type SpotifySong struct {
	Title   string
	Artists []SpotifyArtist
}

// ThisIs is a playlist as Spotify has it.
type ThisIs struct {
	ID, Name, MadeBy string
	Songs            []SpotifySong
}

func (p ThisIs) url() string { return "https://open.spotify.com/playlist/" + p.ID }

var (
	spotifyArtist   = spotifyForm("artist")
	spotifyPlaylist = spotifyForm("playlist")
)

func spotifyForm(kind string) *regexp.Regexp {
	return regexp.MustCompile(`^(?:https?://open\.spotify\.com/(?:intl-[a-z-]+/)?` + kind + `/|spotify:` + kind + `:)?([A-Za-z0-9]{22})(?:[/?#].*)?$`)
}

// SpotifyArtistForm: a Spotify artist's id, alone or in its address.
func SpotifyArtistForm() *regexp.Regexp { return spotifyArtist }

func spotifyID(form *regexp.Regexp, s string) string {
	if m := form.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		return m[1]
	}
	return ""
}

// SpotifyArtistID and SpotifyPlaylistID read an id, an address or a spotify: URI; "" for
// anything else.
func SpotifyArtistID(s string) string   { return spotifyID(spotifyArtist, s) }
func SpotifyPlaylistID(s string) string { return spotifyID(spotifyPlaylist, s) }

// owner: whose playlist it is: the artist it is named after, who is on more than half of
// its songs. An act that is always a guest there isn't it.
func (p ThisIs) owner() (SpotifyArtist, bool) {
	on, best := map[string]int{}, SpotifyArtist{}
	for _, s := range p.Songs {
		seen := map[string]bool{}
		for _, a := range s.Artists {
			if a.ID == "" || seen[a.ID] || norm(p.Name) != norm("This Is "+a.Name) {
				continue
			}
			seen[a.ID] = true
			if on[a.ID]++; on[a.ID] > on[best.ID] {
				best = a
			}
		}
	}
	return best, on[best.ID]*2 > len(p.Songs)
}

// has: one of the songs (as norm has them) is on it, by its owner.
func (p ThisIs) has(owner SpotifyArtist, songs map[string]bool) bool {
	for _, s := range p.Songs {
		if !songs[norm(trackCore(s.Title))] {
			continue
		}
		for _, a := range s.Artists {
			if a.ID == owner.ID {
				return true
			}
		}
	}
	return false
}

// verdict on the playlists found for an act. match: theirs; uncertain: the only one of an
// artist of the name; shared_name: there are several; "": none.
type verdict struct {
	match    string
	playlist ThisIs
	artist   SpotifyArtist
	note     string
}

// judge: known is the act's Spotify artist ("" if we don't know it), ours the songs we have
// of the act.
func judge(act, known string, ours []string, found []ThisIs) (v verdict) {
	songs := map[string]bool{}
	for _, s := range ours {
		if k := norm(trackCore(s)); k != "" {
			songs[k] = true
		}
	}
	var not []string
	names, sure := map[string]verdict{}, map[string]verdict{}
	for _, p := range found {
		who, ok := p.owner()
		switch {
		case norm(p.MadeBy) != "spotify":
			not = append(not, p.url()+" is not made by Spotify")
		case !ok:
			not = append(not, p.url()+" is not named after the artist of its songs")
		case known != "" && who.ID == known:
			return verdict{match: "match", playlist: p, artist: who}
		case known != "":
			not = append(not, fmt.Sprintf("%s is by another artist (%s), not %s", p.url(), who.ID, known))
		case norm(who.Name) != norm(act):
			not = append(not, fmt.Sprintf("%s is by %s", p.url(), who.Name))
		default:
			names[who.ID] = verdict{playlist: p, artist: who}
			if p.has(who, songs) {
				sure[who.ID] = names[who.ID]
			}
		}
	}
	match := "match"
	if len(sure) != 1 {
		match, sure = "uncertain", names
	}
	switch len(sure) {
	case 0:
		return verdict{note: strings.Join(not, "; ")}
	case 1:
		for _, v = range sure {
			v.match = match
		}
		if match == "uncertain" {
			v.note = v.playlist.url() + ": an artist of this name, but none of the songs is one we have"
		}
		return v
	}
	var urls []string
	for _, p := range found { // in the order found
		if who, ok := p.owner(); ok && sure[who.ID].playlist.ID == p.ID {
			urls = append(urls, p.url()+" (artist "+who.ID+")")
		}
	}
	return verdict{match: "shared_name", note: fmt.Sprintf("%d artists of this name: %s", len(sure), strings.Join(urls, ", "))}
}

var (
	clipSep   = regexp.MustCompile(`\s*[-–—](?:\s+|$)|\s+/\s+|\s*[|｜]\s*|:\s+`)
	quoted    = regexp.MustCompile(`["“”]([^"“”]+)["“”]`)
	notASong  = regexp.MustCompile(`(?i)^\W*(official|oficial|video|audio|lyrics?|visuali[sz]er)\b`)
	hashtags  = regexp.MustCompile(`#\S+`)
	clipExtra = strings.NewReplacer("’", "'")
)

// clipSongs: the songs a clip's title may name: what is in quotes, and its parts but the
// one with the act's name.
func clipSongs(title, act string) (out []string) {
	title = hashtags.ReplaceAllString(clipExtra.Replace(title), "")
	for _, m := range quoted.FindAllStringSubmatch(title, -1) {
		out = append(out, m[1])
	}
	name := words(act)
	for _, p := range clipSep.Split(paren.ReplaceAllString(title, ""), -1) {
		w := words(p)
		if len(w) == 0 || len(w) >= len(name) && hasPhrase(w[:len(name)], name) || notASong.MatchString(p) {
			continue
		}
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

// Songs lists the songs we have of an act: its top tracks, and what its clips are named
// after. Clips found by a search for the name don't count: those are what is in doubt.
func Songs(ctx context.Context, tx pgx.Tx, artistID int64, act string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT title, NULL, 0 FROM artist_top_tracks WHERE artist_id = $1
		UNION ALL SELECT track, title, CASE kind WHEN 'sxsw' THEN 1 ELSE 2 END FROM artist_videos
		WHERE artist_id = $1 AND NOT hidden AND kind <> 'live' AND how <> 'search' ORDER BY 3, 1, 2`, artistID)
	if err != nil {
		return nil, err
	}
	out, seen := []string{}, map[string]bool{norm(act): true, "": true}
	add := func(titles ...string) {
		for _, t := range titles {
			if k := norm(trackCore(t)); !seen[k] {
				seen[k] = true
				out = append(out, strings.TrimSpace(t))
			}
		}
	}
	var song, clip *string
	var from int
	_, err = pgx.ForEachRow(rows, []any{&song, &clip, &from}, func() error {
		if song != nil {
			add(*song)
		} else if clip != nil && (from == 1 || hasPhrase(words(*clip), words(act))) {
			add(clipSongs(*clip, act)...)
		}
		return nil
	})
	return out, err
}

// RecordSpotify stores what was found for an act: the playlist, and who the act is in
// Spotify when its songs tell. It says what it made of it.
func RecordSpotify(ctx context.Context, tx pgx.Tx, artistID int64, act string, found []ThisIs, today string) (map[string]any, error) {
	var how, match string
	err := tx.QueryRow(ctx, `SELECT coalesce(max(how), ''), coalesce(max(match), '') FROM artist_ids WHERE artist_id = $1 AND source = 'spotify'`, artistID).Scan(&how, &match)
	if err != nil {
		return nil, err
	}
	if how == "person" && match != "match" {
		return map[string]any{"playlist": "none", "why": "a person settled that this act has no Spotify artist we are sure of"}, nil
	}
	known, err := Matched(ctx, tx, artistID, "spotify")
	if err != nil {
		return nil, err
	}
	ours, err := Songs(ctx, tx, artistID, act)
	if err != nil {
		return nil, err
	}
	v := judge(act, known, ours, found)
	if known == "" && v.match != "" {
		id := identity{externalID: v.artist.ID, externalName: v.artist.Name, match: v.match, how: "name", note: v.note}
		switch v.match {
		case "match":
			id.how = "tracks"
		case "shared_name":
			id.externalName = act
		}
		if _, err := putID(ctx, tx, artistID, "spotify", id, today); err != nil {
			return nil, err
		}
	}
	var address *string
	if v.artist.ID != "" {
		u := v.playlist.url()
		address = &u
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO artist_playlists (artist_id, url, spotify_artist, checked) VALUES ($1, $2, $3, $4)
		ON CONFLICT (artist_id) DO UPDATE SET url = EXCLUDED.url, spotify_artist = EXCLUDED.spotify_artist, checked = EXCLUDED.checked`,
		artistID, address, nullable(v.artist.ID), today); err != nil {
		return nil, err
	}
	out := map[string]any{"playlist": "none"}
	switch v.match {
	case "match":
		out["playlist"] = "theirs: linked"
	case "uncertain", "shared_name":
		out["playlist"] = v.match + ": not linked, for a person to settle (identity_review)"
	}
	if v.note != "" {
		out["why"] = v.note
	}
	return out, nil
}

// spotifyLink ties an act to the Spotify artist MusicBrainz links to, or, without a link,
// takes back what an earlier one said. A person's answer stands.
func spotifyLink(ctx context.Context, tx pgx.Tx, artistID int64, id, today string) error {
	was, err := Matched(ctx, tx, artistID, "spotify")
	if err != nil {
		return err
	}
	if id != "" {
		_, err = putID(ctx, tx, artistID, "spotify", identity{externalID: id, match: "match", how: "mb-link"}, today)
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM artist_ids WHERE artist_id = $1 AND source = 'spotify' AND how = 'mb-link'`, artistID)
	}
	if err != nil {
		return err
	}
	if now, err := Matched(ctx, tx, artistID, "spotify"); err != nil || now == was {
		return err
	}
	return SpotifyChanged(ctx, tx, artistID)
}

// SpotifyChanged: who the act is in Spotify has changed. A playlist of that artist is the
// act's now; with any other the act is looked up again.
func SpotifyChanged(ctx context.Context, tx pgx.Tx, artistID int64) error {
	_, err := tx.Exec(ctx, `DELETE FROM artist_playlists p WHERE artist_id = $1 AND NOT EXISTS (SELECT 1 FROM artist_ids i
		WHERE i.artist_id = p.artist_id AND i.source = 'spotify' AND i.match = 'match' AND i.external_id = p.spotify_artist)`, artistID)
	return err
}
