-- +goose Up
-- Design: docver set sxsw-artist-insights, changes/identity-by-video.md.
COMMENT ON COLUMN artist_ids.how IS
  'What settled it: mb-link, country+city, country+tag, tags, tracks, video (it has the song of the act''s video in SXSW''s playlist), name, person. Rows with how = person are not overwritten by jobs.';

-- +goose Down
COMMENT ON COLUMN artist_ids.how IS
  'What settled it: mb-link, country+city, country+tag, tags, name, person. Rows with how = person are not overwritten by jobs.';
