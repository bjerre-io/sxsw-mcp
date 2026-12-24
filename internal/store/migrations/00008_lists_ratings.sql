-- +goose Up
-- A person's lists and ratings in the web app. Design: docver set sxsw-web,
-- changes/first-version.md "Ratings and lists, ready for two people". sub is the
-- signed-in person (the verified token's subject), never a request field.

CREATE TABLE lists (
  id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  sub     text NOT NULL CHECK (sub <> ''),
  year    integer NOT NULL,
  mode    text NOT NULL CHECK (mode IN ('music', 'films', 'speakers')),
  name    text NOT NULL CHECK (btrim(name) <> '' AND length(name) <= 200),
  filter  jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(filter) = 'object'),
  created timestamptz NOT NULL DEFAULT now(),
  updated timestamptz NOT NULL DEFAULT now()
);
COMMENT ON TABLE lists IS 'A person''s ordered lists in the web app, each made from a filter and then edited by hand.';
COMMENT ON COLUMN lists.filter IS
  'What the list was made from (genre, style, listed, none, q), for the "new matches" offer; removed: ids the person took out, not offered again.';
CREATE INDEX lists_sub ON lists (sub);

-- item_id is an artists, films or speakers id, as lists.mode says; the tracker marks
-- rows instead of deleting them, so there is no foreign key to three tables.
CREATE TABLE list_items (
  list_id bigint NOT NULL REFERENCES lists (id) ON DELETE CASCADE,
  item_id bigint NOT NULL CHECK (item_id > 0),
  rank    integer NOT NULL CHECK (rank >= 1),
  added   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (list_id, item_id),
  UNIQUE (list_id, rank) DEFERRABLE INITIALLY DEFERRED
);
COMMENT ON TABLE list_items IS 'The items of a list in order: rank 1 first, without gaps, rewritten on a reorder.';

-- Per person, so that a list can be shared later with everyone keeping their place.
CREATE TABLE list_positions (
  list_id bigint NOT NULL REFERENCES lists (id) ON DELETE CASCADE,
  sub     text NOT NULL CHECK (sub <> ''),
  item_id bigint NOT NULL CHECK (item_id > 0),
  updated timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (list_id, sub)
);
COMMENT ON TABLE list_positions IS 'The item each person was last on in a list.';

CREATE TABLE ratings (
  sub     text NOT NULL CHECK (sub <> ''),
  kind    text NOT NULL CHECK (kind IN ('artist', 'film', 'speaker')),
  item_id bigint NOT NULL CHECK (item_id > 0),
  triage  text NOT NULL CHECK (triage IN ('must', 'maybe', 'skip')),
  stars   smallint CHECK (stars BETWEEN 1 AND 5),
  note    text CHECK (note <> '' AND length(note) <= 4000),
  updated timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (sub, kind, item_id)
);
COMMENT ON TABLE ratings IS 'A person''s rating of an artist, film or speaker: a triage, optional stars and a note.';

-- Private to each person: the default privileges of 00001 would let the MCP query tool
-- (role sxsw_read) read everybody's.
REVOKE ALL ON lists, list_items, list_positions, ratings FROM sxsw_read;

-- +goose Down
DROP TABLE ratings, list_positions, list_items, lists;
