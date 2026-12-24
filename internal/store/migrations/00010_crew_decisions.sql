-- +goose Up
-- What a crew settles on where its members differ. Design: docver set sxsw-web,
-- changes/first-version.md "Together view".

CREATE TABLE crew_decisions (
  crew_id    bigint NOT NULL REFERENCES crews (id) ON DELETE CASCADE,
  kind       text NOT NULL CHECK (kind IN ('artist', 'film', 'speaker')),
  item_id    bigint NOT NULL CHECK (item_id > 0),
  triage     text NOT NULL CHECK (triage IN ('must', 'maybe', 'skip')),
  note       text CHECK (note <> '' AND length(note) <= 4000),
  decided_by text NOT NULL CHECK (decided_by <> ''),
  based_on   jsonb NOT NULL CHECK (jsonb_typeof(based_on) = 'object'),
  updated    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (crew_id, kind, item_id)
);
COMMENT ON TABLE crew_decisions IS 'A crew''s settled triage of an item; nobody''s own rating is changed by it.';
COMMENT ON COLUMN crew_decisions.based_on IS 'Each member''s triage when it was settled, by sub: tells whether a rating changed since.';

ALTER TABLE ratings ADD COLUMN note_shared boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN ratings.note_shared IS 'The person''s crew may read the note; triage and stars are always shared with it.';

REVOKE ALL ON crew_decisions FROM sxsw_read;

-- +goose Down
ALTER TABLE ratings DROP COLUMN note_shared;
DROP TABLE crew_decisions;
