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
// which some have videos, a Discogs style, figures or nothing at all. 2025 is for acts announced later.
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
 (VALUES ('bandcamp', 'https://kite.example/'), ('spotify', 'https://open.spotify.com/artist/kite'), ('apple', 'https://apple.example/kite'), ('soundcloud', 'https://soundcloud.example/kite'),
 ('tidal', 'https://tidal.example/kite'), ('site', 'https://band.example/kite'), ('instagram', 'https://instagram.example/kite')) v (s, u) WHERE name = 'Kite Republic';
INSERT INTO artist_ids (artist_id, source, external_id, match, how) SELECT id, s, x, 'match', 'mb-link' FROM artists, (VALUES ('youtube', 'UCkite'), ('deezer', '777')) v (s, x) WHERE name = 'Kite Republic';
INSERT INTO artist_ids (artist_id, source, external_id, match, how) SELECT id, 'spotify', repeat('K', 22), CASE name WHEN 'Kite Republic' THEN 'match' ELSE 'uncertain' END, 'name'
 FROM artists WHERE name IN ('Kite Republic', 'Cobalt Choir');
INSERT INTO artist_playlists (artist_id, url, spotify_artist) SELECT artist_id, 'https://open.spotify.com/playlist/' || repeat('T', 22), external_id FROM artist_ids WHERE source = 'spotify';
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
INSERT INTO outlets (domain, name, scope, kind, hometowns) VALUES ('cork.example', 'The Cork Example', 'local', 'paper', '{Cork}');
INSERT INTO artist_docs (artist_id, url, kind, outlet, title, published, rating, match, names_artist, checked, anchors, extract) SELECT id, u, k, o, t, d::date, r, m, true, current_date, an::text[], x::jsonb
 FROM artists JOIN (VALUES
 ('Amber Transit', 'https://amber.example/about', 'bio', NULL, 'About Amber Transit', NULL, NULL, 'confirmed', '{"place:Cork, Ireland","release:Night Buses"}', '{"claims": [{"kind": "members", "text": "a trio from Cork"}]}'),
 ('Amber Transit', 'https://thequietus.com/amber', 'review', 'thequietus.com', 'Amber Transit: Night Buses', '2026-09-04', '8/10', 'confirmed', '{"place:Cork, Ireland","release:Night Buses"}', '{"claims": [{"kind": "sound", "text": "wiry guitars over a drum machine"}]}'),
 ('Amber Transit', 'https://cork.example/amber', 'feature', 'cork.example', 'Three friends and a van', '2025-05-02', NULL, 'probable', '{"place:Cork"}', '{"claims": [{"kind": "milestone", "text": "first played in a bus depot"}]}'),
 ('Broken Lanterns', 'https://nme.com/lanterns', 'news', 'nme.com', 'Broken Lanterns sign off', '2026-02-01', NULL, 'probable', '{"place:Leeds, UK"}', '{"claims": [{"kind": "sound", "text": "loud"}]}')
 ) v (n, u, k, o, t, d, r, m, an, x) ON v.n = name;
INSERT INTO artist_summary (artist_id, summary_md, citations, status, inputs_hash) SELECT a.id,
 CASE a.name WHEN 'Amber Transit' THEN 'Amber Transit are a trio from Cork [1]. The Quietus hears wiry guitars over a drum machine on Night Buses and gives it 8/10 [2]. Per The Cork Example, the three first played in a bus depot [3]. They still call themselves a trio, drum machine or not [1].'
  ELSE 'Not to be shown [1].' END,
 (SELECT jsonb_agg(jsonb_build_object('n', n, 'doc_id', id)) FROM (SELECT id, row_number() OVER (ORDER BY id) n FROM artist_docs WHERE artist_id = a.id) d),
 CASE a.name WHEN 'Amber Transit' THEN 'ok' ELSE 'needs_review' END, 'dev'
 FROM artists a WHERE a.name IN ('Amber Transit', 'Broken Lanterns');
`
