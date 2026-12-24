-- +goose Up
-- Where else an act can be heard: its own pages, from MusicBrainz. Links only. Design:
-- docver set sxsw-web, changes/listen-deeper.md.
CREATE TABLE artist_links (
  artist_id bigint NOT NULL REFERENCES artists (id) ON DELETE CASCADE,
  site      text NOT NULL CHECK (site IN ('bandcamp', 'spotify', 'apple', 'soundcloud', 'tidal', 'site', 'instagram')),
  url       text NOT NULL CHECK (url LIKE 'https://%'),
  taken     date NOT NULL DEFAULT current_date,
  PRIMARY KEY (artist_id, site)
);
COMMENT ON TABLE artist_links IS
  'An artist''s own pages elsewhere, one per site, from its MusicBrainz entry; only for a MusicBrainz match. Deezer and YouTube are in artist_ids.';
COMMENT ON COLUMN artist_links.site IS 'bandcamp, spotify, apple, soundcloud, tidal, instagram, or site (the official homepage).';

-- More clips are kept per artist now (eight songs, five live): pick them again. What is
-- stored stays until then; the runs do it as the daily quota allows.
UPDATE youtube_checks SET popular_checked = NULL, live_checked = NULL;

-- +goose Down
DROP TABLE artist_links;
