package enrich

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// mbRel is a link of a MusicBrainz artist to a page elsewhere.
type mbRel struct {
	Type  string `json:"type"`
	Ended bool   `json:"ended"`
	URL   struct {
		Resource string `json:"resource"`
	} `json:"url"`
}

// mbEntry is a MusicBrainz artist looked up by its id, with its links.
type mbEntry struct {
	mbArtist
	Relations []mbRel `json:"relations"`
}

func (r *runner) lookup(ctx context.Context, mbid string) (e mbEntry, err error) {
	err = r.get(ctx, fmt.Sprintf("%s/artist/%s?inc=url-rels+tags&fmt=json", r.cfg.MusicBrainz, url.PathEscape(mbid)), true, &e)
	return e, err
}

// linkSite: which of the sites worth linking to a relation is, and its https address;
// "" for the others (databases, lyrics, shops, pages that are gone). YouTube and Deezer
// are left out: their identities are checked and kept in artist_ids.
func linkSite(x mbRel) (site, address string) {
	u, err := url.Parse(x.URL.Resource)
	if err != nil || x.Ended || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", ""
	}
	u.Scheme = "https"
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	switch {
	case x.Type == "bandcamp" || strings.HasSuffix(host, ".bandcamp.com"):
		site = "bandcamp"
	case host == "open.spotify.com":
		site = "spotify"
	case host == "music.apple.com":
		site = "apple"
	case host == "soundcloud.com":
		site = "soundcloud"
	case host == "tidal.com" || host == "listen.tidal.com":
		site = "tidal"
	case host == "instagram.com":
		site = "instagram"
	case x.Type == "official homepage":
		site = "site"
	default:
		return "", ""
	}
	return site, u.String()
}

// writeLinks replaces an artist's links; the first of a site counts. Spotify's also says
// who the act is there.
func writeLinks(ctx context.Context, pool *pgxpool.Pool, artistID int64, rels []mbRel, today string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM artist_links WHERE artist_id = $1`, artistID); err != nil {
			return err
		}
		spotify := ""
		for _, x := range rels {
			site, address := linkSite(x)
			if site == "" {
				continue
			}
			if site == "spotify" && spotify == "" {
				spotify = SpotifyArtistID(address)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO artist_links (artist_id, site, url, taken) VALUES ($1, $2, $3, $4)
				ON CONFLICT DO NOTHING`, artistID, site, address, today); err != nil {
				return err
			}
		}
		return spotifyLink(ctx, tx, artistID, spotify, today)
	})
}

// pagesToRead: the pages of a MusicBrainz artist that say who it is, with their kind, for
// the research routine.
func pagesToRead(rels []mbRel) map[string]string {
	out := map[string]string{}
	for _, x := range rels {
		if x.Ended {
			continue
		}
		switch x.Type {
		case "official homepage", "bandcamp":
			out[x.URL.Resource] = "bio"
		case "wikidata", "wikipedia", "discogs":
			out[x.URL.Resource] = "reference"
		}
	}
	return out
}
