-- +goose Up
-- YouTube links per artist: the SXSW playlist's pick, three popular songs, up to two
-- live performances. Design: docver set sxsw-artist-insights, changes/youtube-links.md.

-- The artist's YouTube channel (youtube) and its auto-generated "- Topic" channel
-- (youtube_topic), next to the other sources.
ALTER TABLE artist_ids DROP CONSTRAINT artist_ids_source_check;
ALTER TABLE artist_ids ADD CONSTRAINT artist_ids_source_check
  CHECK (source IN ('musicbrainz', 'lastfm', 'deezer', 'discogs', 'youtube', 'youtube_topic'));
COMMENT ON COLUMN artist_ids.external_id IS
  'MBID (musicbrainz), Deezer artist id, YouTube channel id (youtube, youtube_topic); for lastfm the page name.';

-- The artist's best-known songs per source, in the source's order. Used to find their
-- videos and to check a YouTube channel is theirs.
CREATE TABLE artist_top_tracks (
  artist_id bigint NOT NULL REFERENCES artists (id) ON DELETE CASCADE,
  source    text NOT NULL CHECK (source IN ('deezer', 'lastfm')),
  rank      integer NOT NULL CHECK (rank >= 1),
  title     text NOT NULL CHECK (title <> ''),
  taken     date NOT NULL DEFAULT current_date,
  PRIMARY KEY (artist_id, source, rank)
);
COMMENT ON TABLE artist_top_tracks IS 'An artist''s top tracks per source, rank 1 first. The latest list per source.';

-- Links only: YouTube's policies allow API data to be kept 30 days unless refreshed, so
-- every YouTube run refreshes these rows and drops those not refreshed for 30 days.
CREATE TABLE artist_videos (
  artist_id     bigint NOT NULL REFERENCES artists (id) ON DELETE CASCADE,
  video_id      text NOT NULL CHECK (video_id ~ '^[A-Za-z0-9_-]{11}$'),
  kind          text NOT NULL CHECK (kind IN ('sxsw', 'popular', 'live')),
  rank          integer NOT NULL DEFAULT 1,
  title         text,
  channel_id    text,
  channel_title text,
  published     timestamptz,
  duration_s    integer,
  views         bigint,
  track         text,
  how           text NOT NULL CHECK (how IN ('channel', 'search', 'sxsw-playlist', 'person')),
  taken         date NOT NULL DEFAULT current_date,
  hidden        boolean NOT NULL DEFAULT false,
  PRIMARY KEY (artist_id, video_id)
);
COMMENT ON TABLE artist_videos IS
  'YouTube links per artist: kind sxsw (the festival playlist''s pick), popular (top songs), live. hidden: a person dropped it; never picked again.';
COMMENT ON COLUMN artist_videos.track IS 'The top track a popular video was matched to.';
COMMENT ON COLUMN artist_videos.how IS 'channel (from the artist''s channel), search, sxsw-playlist, person (added by a person, kept).';
COMMENT ON COLUMN artist_videos.taken IS 'When the YouTube fields were last refreshed.';

-- Channels whose live videos count as performances (sessions, radio, festivals).
-- Matched by channel id when known, else by the channel's title.
CREATE TABLE live_channels (
  name       text PRIMARY KEY,
  channel_id text UNIQUE,
  note       text
);
COMMENT ON TABLE live_channels IS 'Session, radio and festival channels: a live video there is a performance. Hand-kept.';
INSERT INTO live_channels (name) VALUES
  ('KEXP'), ('NPR Music'), ('Audiotree Live'), ('COLORS'), ('Sofar Sounds'),
  ('La Blogothèque'), ('BBC Music'), ('BBC Radio 1'), ('Paste Magazine'),
  ('Mahogany Sessions'), ('Vevo DSCVRY'), ('Jam in the Van'), ('KCRW'), ('WFUV'),
  ('Austin City Limits'), ('Little Elephant'), ('OurVinyl'), ('Radio Heartland'),
  ('SXSW'), ('KUTX'), ('Seattle Sessions'), ('Tiny Desk Concerts'), ('Pitchfork'),
  ('Rough Trade'), ('Glastonbury Festival'), ('Primavera Sound'), ('Coachella'),
  ('Vive Latino'), ('Lollapalooza'), ('Boiler Room');

-- Quota spent per YouTube API day (Pacific time, when Google resets it).
CREATE TABLE youtube_quota (
  day   date PRIMARY KEY,
  units integer NOT NULL DEFAULT 0
);

-- When each YouTube step last ran for an artist, so runs pick up where they stopped.
CREATE TABLE youtube_checks (
  artist_id       bigint PRIMARY KEY REFERENCES artists (id) ON DELETE CASCADE,
  channel_checked date,
  popular_checked date,
  live_checked    date
);
