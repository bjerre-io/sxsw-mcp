-- +goose Up
-- Where an artist is in outside sources (MusicBrainz, Last.fm, Deezer), dated listening
-- snapshots, tags and similar-artist edges. Design: docver set sxsw-artist-insights.

-- One identity per artist per source, and how sure it is. how = 'person' marks a row a
-- person settled: jobs leave those alone.
CREATE TABLE artist_ids (
  artist_id     bigint NOT NULL REFERENCES artists (id) ON DELETE CASCADE,
  source        text NOT NULL CHECK (source IN ('musicbrainz', 'lastfm', 'deezer', 'discogs')),
  external_id   text,
  external_name text,
  match         text NOT NULL CHECK (match IN ('match', 'shared_name', 'uncertain', 'not_found')),
  how           text,
  note          text,
  checked       date NOT NULL DEFAULT current_date,
  PRIMARY KEY (artist_id, source),
  CHECK (match = 'not_found' OR external_id IS NOT NULL OR external_name IS NOT NULL)
);
COMMENT ON TABLE artist_ids IS 'An artist''s identity in an outside source, and how sure the match is.';
COMMENT ON COLUMN artist_ids.external_id IS 'MBID (musicbrainz), Deezer artist id; for lastfm the page name.';
COMMENT ON COLUMN artist_ids.match IS
  'match, shared_name (the source mixes several acts under this name), uncertain, not_found.';
COMMENT ON COLUMN artist_ids.how IS
  'What settled it: mb-link, country+city, country+tag, tags, name, person. Rows with how = person are not overwritten by jobs.';

-- Dated listening figures. Last.fm fills listeners and plays, Deezer fills fans.
CREATE TABLE artist_stats (
  artist_id bigint NOT NULL REFERENCES artists (id) ON DELETE CASCADE,
  source    text NOT NULL CHECK (source IN ('lastfm', 'deezer')),
  taken     date NOT NULL DEFAULT current_date,
  listeners integer CHECK (listeners >= 0),
  plays     bigint CHECK (plays >= 0),
  fans      integer CHECK (fans >= 0),
  PRIMARY KEY (artist_id, source, taken)
);
COMMENT ON TABLE artist_stats IS
  'Listening snapshots per source and date. Figures from different sources are not comparable with each other.';

CREATE TABLE artist_tags (
  artist_id bigint NOT NULL REFERENCES artists (id) ON DELETE CASCADE,
  source    text NOT NULL CHECK (source IN ('lastfm', 'musicbrainz', 'review')),
  tag       text NOT NULL CHECK (tag <> ''),
  weight    real NOT NULL CHECK (weight BETWEEN 0 AND 1),
  taken     date NOT NULL DEFAULT current_date,
  PRIMARY KEY (artist_id, source, tag)
);
COMMENT ON TABLE artist_tags IS 'Tags per source, weight 0-1 (Last.fm tag counts divided by the top tag''s). The latest set per source.';

CREATE TABLE artist_similar (
  artist_id  bigint NOT NULL REFERENCES artists (id) ON DELETE CASCADE,
  source     text NOT NULL CHECK (source IN ('lastfm', 'deezer', 'review')),
  other_name text NOT NULL CHECK (other_name <> ''),
  other_mbid uuid,
  weight     real NOT NULL CHECK (weight BETWEEN 0 AND 1),
  taken      date NOT NULL DEFAULT current_date,
  PRIMARY KEY (artist_id, source, other_name)
);
COMMENT ON TABLE artist_similar IS
  'Similar-artist edges per source (Last.fm match 0-1). The latest set per source. Listener-based, not sound-based.';
CREATE INDEX artist_similar_other ON artist_similar (lower(other_name));

-- Similar-artist edges between two showcase acts of the same year: the scenes.
CREATE VIEW showcase_links AS
  SELECT a.year, a.name AS artist, b.name AS other, s.source, s.weight
  FROM artist_similar s
  JOIN artists a ON a.id = s.artist_id
  JOIN artists b ON b.year = a.year AND lower(b.name) = lower(s.other_name) AND b.id <> a.id;
COMMENT ON VIEW showcase_links IS 'Similar-artist edges whose other end is a showcase act of the same year.';
