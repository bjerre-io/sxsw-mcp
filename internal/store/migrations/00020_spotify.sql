-- +goose Up
-- An act's artist in Spotify, and the "This Is" playlist that Spotify makes of it. Links
-- only. Design: docver set sxsw-web, changes/spotify.md.
ALTER TABLE artist_ids DROP CONSTRAINT artist_ids_source_check;
ALTER TABLE artist_ids ADD CONSTRAINT artist_ids_source_check
  CHECK (source IN ('musicbrainz', 'lastfm', 'deezer', 'discogs', 'youtube', 'youtube_topic', 'spotify'));
COMMENT ON COLUMN artist_ids.external_id IS
  'MBID (musicbrainz), Deezer artist id, YouTube channel id (youtube, youtube_topic), Spotify artist id; for lastfm the page name.';

-- MusicBrainz's links say who most of them are.
INSERT INTO artist_ids (artist_id, source, external_id, match, how, checked)
SELECT artist_id, 'spotify', substring(url FROM '/artist/([A-Za-z0-9]{22})'), 'match', 'mb-link', taken
FROM artist_links WHERE site = 'spotify' AND url ~ '^https://open\.spotify\.com/(intl-[a-z-]+/)?artist/[A-Za-z0-9]{22}([/?#]|$)';

-- One row per act looked up, also when it has no playlist.
CREATE TABLE artist_playlists (
  artist_id      bigint PRIMARY KEY REFERENCES artists (id) ON DELETE CASCADE,
  url            text CHECK (url ~ '^https://open\.spotify\.com/playlist/[A-Za-z0-9]{22}$'),
  spotify_artist text,
  checked        date NOT NULL DEFAULT current_date,
  CHECK ((url IS NULL) = (spotify_artist IS NULL))
);
COMMENT ON TABLE artist_playlists IS
  'The "This Is" playlist Spotify makes of an artist; url null: looked up, none. It is the act''s, and shown, only while spotify_artist is its match in artist_ids.';
COMMENT ON COLUMN artist_playlists.spotify_artist IS 'Whose playlist it is: the Spotify artist its songs are by.';

-- +goose Down
DROP TABLE artist_playlists;
DELETE FROM artist_ids WHERE source = 'spotify';
ALTER TABLE artist_ids DROP CONSTRAINT artist_ids_source_check;
ALTER TABLE artist_ids ADD CONSTRAINT artist_ids_source_check
  CHECK (source IN ('musicbrainz', 'lastfm', 'deezer', 'discogs', 'youtube', 'youtube_topic'));
COMMENT ON COLUMN artist_ids.external_id IS
  'MBID (musicbrainz), Deezer artist id, YouTube channel id (youtube, youtube_topic); for lastfm the page name.';
