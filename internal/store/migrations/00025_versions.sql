-- +goose Up
-- Lists and crews change without locks: who writes checks the version they read. Design:
-- docver set sxsw-web, changes/portable-queries.md.

ALTER TABLE lists
  ADD COLUMN version integer NOT NULL DEFAULT 1,
  ADD COLUMN made_for text,
  ADD COLUMN ref text UNIQUE;
COMMENT ON COLUMN lists.version IS 'Goes up with every change of the items, name, filter or sharing. A write checks the one it read.';
COMMENT ON COLUMN lists.made_for IS 'What the app made it for, of which a person has one: showcase:<party>:rest or again, waiting:<year>:<mode>. Null for the others.';
COMMENT ON COLUMN lists.ref IS 'Random, from the server: finds the new row in the batch that makes it.';

-- Of two for the same the newest is the one that is brought up to date.
UPDATE lists l SET made_for = m.made_for FROM (
  SELECT id, made_for, row_number() OVER (PARTITION BY sub, made_for ORDER BY id DESC) AS n FROM (
    SELECT id, sub, CASE
      WHEN filter ? 'showcase' THEN 'showcase:' || (filter ->> 'showcase') || ':' || (filter ->> 'what')
      WHEN filter @> '{"fixed": true}' THEN 'waiting:' || year || ':' || mode END AS made_for
    FROM lists) a
  WHERE made_for IS NOT NULL) m
WHERE m.id = l.id AND m.n = 1;
ALTER TABLE lists ADD CONSTRAINT lists_made_for UNIQUE (sub, made_for);

-- SQLite can't check it at the end only; one writer at a time sets the ranks.
ALTER TABLE list_items DROP CONSTRAINT list_items_list_id_rank_key;
CREATE INDEX list_items_rank ON list_items (list_id, rank);

ALTER TABLE crews
  ADD COLUMN version integer NOT NULL DEFAULT 1,
  ADD COLUMN ref text UNIQUE;
COMMENT ON COLUMN crews.version IS 'Goes up when somebody joins, leaves, is invited or settles something. A write checks the one it read.';
COMMENT ON COLUMN crews.ref IS 'As lists.ref.';

ALTER TABLE crew_sessions ADD COLUMN version integer NOT NULL DEFAULT 1;
COMMENT ON COLUMN crew_sessions.version IS 'Goes up with every move.';

-- +goose Down
ALTER TABLE crew_sessions DROP COLUMN version;
ALTER TABLE crews DROP COLUMN version, DROP COLUMN ref;
DROP INDEX list_items_rank;
ALTER TABLE list_items ADD UNIQUE (list_id, rank) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE lists DROP COLUMN version, DROP COLUMN made_for, DROP COLUMN ref;
