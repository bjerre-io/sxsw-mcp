-- +goose Up
-- What a crew is listening to together, so that the members' phones can follow. Design:
-- docver set sxsw-web, changes/listen-together.md.

CREATE TABLE crew_sessions (
  crew_id bigint PRIMARY KEY REFERENCES crews (id) ON DELETE CASCADE,
  leader  text NOT NULL,
  year    int NOT NULL,
  mode    text NOT NULL CHECK (mode IN ('music', 'films', 'speakers')),
  item_id bigint NOT NULL CHECK (item_id > 0),
  started timestamptz NOT NULL DEFAULT now(),
  moved   timestamptz NOT NULL DEFAULT now(),
  -- A leader who leaves the crew ends it.
  FOREIGN KEY (crew_id, leader) REFERENCES crew_members (crew_id, sub) ON DELETE CASCADE
);
COMMENT ON TABLE crew_sessions IS 'What a crew listens to together now: at most one per crew, over when it has not moved for two hours. No history.';

REVOKE ALL ON crew_sessions FROM sxsw_read;

-- +goose Down
DROP TABLE crew_sessions;
