-- +goose Up
-- A few people who decide together in the web app. Design: docver set sxsw-web,
-- changes/first-version.md "Crew". sub is always a verified token's subject.

CREATE TABLE crews (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name       text NOT NULL CHECK (btrim(name) <> '' AND length(name) <= 100),
  created_by text NOT NULL CHECK (created_by <> ''),
  created    timestamptz NOT NULL DEFAULT now()
);
COMMENT ON TABLE crews IS 'A few people who share lists and ratings in the web app. Gone when the last one leaves.';

CREATE TABLE crew_members (
  crew_id      bigint NOT NULL REFERENCES crews (id) ON DELETE CASCADE,
  sub          text NOT NULL CHECK (sub <> ''),
  display_name text NOT NULL CHECK (btrim(display_name) <> '' AND length(display_name) <= 60),
  joined       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (crew_id, sub),
  CONSTRAINT one_crew_per_person UNIQUE (sub)
);
COMMENT ON COLUMN crew_members.display_name IS 'What the others see; chosen by the person when joining.';

CREATE TABLE crew_invites (
  token_hash bytea PRIMARY KEY CHECK (length(token_hash) = 32),
  crew_id    bigint NOT NULL REFERENCES crews (id) ON DELETE CASCADE,
  created_by text NOT NULL CHECK (created_by <> ''),
  expires    timestamptz NOT NULL,
  used_at    timestamptz
);
COMMENT ON TABLE crew_invites IS 'Join links: single use. Only the SHA-256 of the token is kept.';
CREATE INDEX crew_invites_crew ON crew_invites (crew_id);

ALTER TABLE lists ADD COLUMN crew_id bigint REFERENCES crews (id) ON DELETE SET NULL;
COMMENT ON COLUMN lists.crew_id IS 'Null: private to sub. Set: that crew can open and edit the list; sub still owns it.';
CREATE INDEX lists_crew ON lists (crew_id) WHERE crew_id IS NOT NULL;

REVOKE ALL ON crews, crew_members, crew_invites FROM sxsw_read;

-- +goose Down
ALTER TABLE lists DROP COLUMN crew_id;
DROP TABLE crew_invites, crew_members, crews;
