-- +goose Up
-- TVs whose YouTube app is paired by its code. Design: docver set sxsw-web,
-- changes/first-version.md "Phase 2 design: playing on the TV".

CREATE TABLE tvs (
  id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  sub       text NOT NULL CHECK (sub <> ''),
  name      text NOT NULL CHECK (btrim(name) <> '' AND length(name) <= 60),
  screen_id text NOT NULL CHECK (screen_id <> ''),
  added     timestamptz NOT NULL DEFAULT now(),
  last_ok   timestamptz,
  UNIQUE (sub, screen_id)
);
COMMENT ON TABLE tvs IS 'Paired TVs. Whoever paired one and their crew can play on it.';
COMMENT ON COLUMN tvs.screen_id IS 'Secret: enough to play on the TV. Never in an answer or a log.';

REVOKE ALL ON tvs FROM sxsw_read;

-- +goose Down
DROP TABLE tvs;
