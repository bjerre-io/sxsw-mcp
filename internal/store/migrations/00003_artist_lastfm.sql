-- +goose Up
-- Last.fm presence per artist: which Last.fm page is theirs, how many listen, and how
-- sure the match is. Last.fm pages are keyed by name, so one page can hold several acts.

ALTER TABLE artists
  ADD COLUMN lastfm_name text,
  ADD COLUMN lastfm_listeners integer,
  ADD COLUMN lastfm_plays bigint,
  ADD COLUMN lastfm_match text,
  ADD COLUMN lastfm_checked date,
  ADD CONSTRAINT artists_lastfm_match CHECK
    (lastfm_match IN ('match', 'shared_name', 'uncertain', 'not_found')),
  ADD CONSTRAINT artists_lastfm_counts CHECK (lastfm_listeners >= 0 AND lastfm_plays >= 0);
COMMENT ON COLUMN artists.lastfm_name IS 'The Last.fm artist page checked, as Last.fm spells it.';
COMMENT ON COLUMN artists.lastfm_listeners IS 'Last.fm listeners of that page when checked.';
COMMENT ON COLUMN artists.lastfm_plays IS 'Last.fm plays (scrobbles) of that page when checked.';
COMMENT ON COLUMN artists.lastfm_match IS
  'match: the page is this act. shared_name: the page mixes several acts, counts are not theirs alone. uncertain: tags/bio do not confirm it. not_found: no page, or a near-empty one.';
COMMENT ON COLUMN artists.lastfm_checked IS 'When the Last.fm fields were looked up.';
