package main

import (
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"math/big"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func s256(s string) string { h := sha256.Sum256([]byte(s)); return b64(h[:]) }

func rsaJWK(k *rsa.PublicKey, kid string) map[string]string {
	return map[string]string{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": kid,
		"n": b64(k.N.Bytes()), "e": b64(big.NewInt(int64(k.E)).Bytes())}
}

// devData: made-up acts, films and speakers for the web app: fourteen acts of 2027 of
// which some have videos, a Discogs style, figures or nothing at all. 2025 is for new matches.
const devData = `
INSERT INTO artists (year, name, hometown, country, genre, showcase_date, showcase_venue, latest_release, latest_release_date, upcoming_release, upcoming_release_date) VALUES
 (2027, 'Amber Transit', 'Cork', 'Ireland', 'Punk', '2027-03-13', 'Hall B', 'Night Buses', '2026', 'Day Return', 'spring'),
 (2027, 'Broken Lanterns', 'Leeds', 'UK', 'Post-Punk', '2027-03-14', 'The Example Bar', NULL, NULL, NULL, NULL),
 (2027, 'Cobalt Choir', 'Dublin', 'Ireland', 'Rock', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Dusty Meridian', 'Austin, TX', 'US', 'Country/Americana', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Echo Pharmacy', 'Osaka', 'Japan', 'Electronic', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Feral Postcards', NULL, NULL, 'Post-Punk', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Glass Orchard', 'Oslo', 'Norway', 'Dream Pop', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Hollow Parade', 'Chicago, IL', 'US', 'Hip-Hop', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Iron Marigold', 'Lagos', 'Nigeria', 'Afrobeat', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Juniper Static', 'Bristol', 'UK', 'Dream Pop, Shoegaze', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Kite Republic', 'Seoul', 'South Korea', 'Indie Rock', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Low Tide Union', 'Halifax', 'Canada', 'Folk', NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Moth Assembly', 'Austin, TX', 'US', NULL, NULL, NULL, NULL, NULL, NULL, NULL),
 (2027, 'Nine Quiet Engines and the Extraordinarily Long Band Name Orchestra', 'Reykjavik', 'Iceland', 'Ambient', NULL, NULL, NULL, NULL, NULL, NULL),
 (2025, 'Pale Harbour', NULL, 'UK', 'Dream Pop', NULL, NULL, NULL, NULL, NULL, NULL),
 (2025, 'Quiet Ferry', NULL, 'UK', 'Dream Pop', NULL, NULL, NULL, NULL, NULL, NULL),
 (2026, 'Old Weather', 'Austin, TX', 'US', 'Folk', NULL, NULL, NULL, NULL, NULL, NULL);
INSERT INTO artist_genre (artist_id, genre, style, source, confidence, candidates)
 SELECT id, 'Rock', CASE WHEN name <> 'Cobalt Choir' THEN 'Post-Punk' END, 'vote', 0.8, '[]' FROM artists WHERE name IN ('Amber Transit', 'Broken Lanterns', 'Cobalt Choir');
INSERT INTO artist_genre (artist_id, genre, style, source, confidence, candidates)
 SELECT id, 'Electronic', 'Ambient', 'vote', 0.8, '[]' FROM artists WHERE name = 'Echo Pharmacy';
INSERT INTO artist_stats (artist_id, source, listeners, plays) SELECT id, 'lastfm', 200000 - id * 10000, 3000000 - id * 100000 FROM artists WHERE year = 2027 AND id <= 8;
INSERT INTO artist_stats (artist_id, source, fans) SELECT id, 'deezer', 4321 FROM artists WHERE name = 'Amber Transit';
INSERT INTO artist_tags (artist_id, source, tag, weight) SELECT id, 'lastfm', x, w FROM artists, (VALUES ('post-punk', 1), ('noisy', 0.6), ('irish', 0.4)) v (x, w) WHERE name = 'Amber Transit';
INSERT INTO artist_similar (artist_id, source, other_name, weight) SELECT id, 'lastfm', x, 0.7 FROM artists, (VALUES ('Broken Lanterns'), ('Echo Pharmacy')) v (x) WHERE name = 'Amber Transit';
INSERT INTO artist_videos (artist_id, video_id, kind, rank, title, how) SELECT id, v, k, r, t, 'person' FROM artists,
 (VALUES ('sxswAAAAAAA', 'sxsw', 1, 'Showcase film'), ('popAAAAAAA1', 'popular', 1, 'Night Buses'), ('popAAAAAAA2', 'popular', 2, 'Last Stop'), ('liveAAAAAAA', 'live', 1, 'Live in session')) x (v, k, r, t)
 WHERE name = 'Amber Transit';
INSERT INTO artist_videos (artist_id, video_id, kind, rank, title, how) SELECT id, 'liveBBBBBBB', 'live', 1, 'Radio session', 'person' FROM artists WHERE name = 'Broken Lanterns';
INSERT INTO artist_videos (artist_id, video_id, kind, rank, title, how) SELECT id, rpad(k, 10, 'K') || r, CASE k WHEN 'song' THEN 'popular' ELSE k END, r, initcap(k) || ' number ' || r, 'person'
 FROM artists, (VALUES ('song', 5), ('live', 3)) v (k, n), generate_series(1, n) r WHERE name = 'Kite Republic';
INSERT INTO artist_links (artist_id, site, url) SELECT id, s, u FROM artists,
 (VALUES ('bandcamp', 'https://kite.example/'), ('spotify', 'https://open.spotify.com/artist/kite')) v (s, u) WHERE name = 'Kite Republic';
INSERT INTO artist_similar (artist_id, source, other_name, weight) SELECT id, 'lastfm', x, 0.7 FROM artists, (VALUES ('Cobalt Choir'), ('Glass Orchard')) v (x) WHERE name = 'Kite Republic';
INSERT INTO parties (year, name, source, source_key, kind, official, host, event_date, start_time, venue) VALUES
 (2027, 'Tape Hiss Night', 'dev', 'tape', 'official showcase', true, 'Tape Hiss Records', '2027-03-16', '20:00', 'The Example Bar'),
 (2027, 'Porch Party', 'dev', 'porch', 'day party', false, NULL, '2027-03-16', '13:00', 'Somebody''s Porch'),
 (2027, 'Late Machines', 'dev', 'late', 'official showcase', true, NULL, '2027-03-17', NULL, 'Hall B');
INSERT INTO lineup (party_id, artist_name, set_order, set_time) SELECT p.id, a, o, t::time FROM parties p JOIN (VALUES
 ('tape', 'Hollow Parade', 1, '20:00'), ('tape', 'Iron Marigold', 2, '21:00'), ('tape', 'Low Tide Union', 3, '22:00'), ('tape', 'The Uninvited', 4, '23:00'),
 ('porch', 'Dusty Meridian', 1, NULL), ('porch', 'Low Tide Union', 2, NULL),
 ('late', 'Iron Marigold', 1, NULL), ('late', 'Juniper Static', 2, NULL)) v (k, a, o, t) ON v.k = p.source_key;
INSERT INTO films (year, title, directors, festival_section, premiere_status, theater_release_date) VALUES
 (2027, 'Paper Moons', 'R. Example', 'Narrative Spotlight', 'World Premiere', 'autumn 2027'),
 (2027, 'Tin Rivers', 'S. Example', 'Documentary Feature', NULL, NULL);
INSERT INTO speakers (year, name, role, session_type, event, session_title, session_date, session_venue, latest_work, upcoming_work, upcoming_work_date) VALUES
 (2027, 'Gail Robot', 'Robotics lead', 'Keynote', 'AI', 'Hands that help', '2027-03-13', 'Hall B', 'A book on grippers', 'A second book', '2028'),
 (2027, 'Hugo Panel', 'Host', 'Panel', NULL, 'Talking about talking', NULL, NULL, NULL, NULL, NULL);
`
