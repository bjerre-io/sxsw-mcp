-- +goose Up
-- A session on a TV, which the whole crew can move. Design: docver set sxsw-web,
-- changes/shared-remote.md.

ALTER TABLE crew_sessions
  ADD COLUMN tv_id bigint REFERENCES tvs (id) ON DELETE SET NULL,
  ADD COLUMN queue bigint[] NOT NULL DEFAULT '{}';
COMMENT ON COLUMN crew_sessions.tv_id IS 'The TV it plays on; null: the leader''s phone.';
COMMENT ON COLUMN crew_sessions.queue IS 'The ids of what the leader goes through, in order, for the crew''s previous and next. In no answer: the list may be private.';

-- +goose Down
ALTER TABLE crew_sessions DROP COLUMN tv_id, DROP COLUMN queue;
