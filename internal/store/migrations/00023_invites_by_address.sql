-- +goose Up
-- An invite for one address: who signs in with it, checked, is asked. Design: docver set
-- sxsw-web, changes/invite-by-mail.md.
ALTER TABLE crew_invites DROP CONSTRAINT crew_invites_pkey;
ALTER TABLE crew_invites
  ADD COLUMN id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  ADD COLUMN email text CHECK (email = lower(email) AND length(email) BETWEEN 3 AND 254),
  ALTER COLUMN token_hash DROP NOT NULL,
  ADD CONSTRAINT crew_invites_token UNIQUE (token_hash),
  ADD CONSTRAINT crew_invites_address UNIQUE (crew_id, email),
  ADD CONSTRAINT crew_invites_link_or_address CHECK (num_nonnulls(token_hash, email) = 1);
CREATE INDEX crew_invites_email ON crew_invites (email) WHERE email IS NOT NULL;
COMMENT ON TABLE crew_invites IS 'Invites to a crew, single use: a join link, of which only the token''s SHA-256 is kept, or one for an address. The latter is deleted when it is over.';
COMMENT ON COLUMN crew_invites.email IS 'Lower case. Only who signs in with this address, checked by Rauthy, sees the invite and can use it. Never logged.';

-- +goose Down
DELETE FROM crew_invites WHERE email IS NOT NULL;
ALTER TABLE crew_invites DROP CONSTRAINT crew_invites_link_or_address, DROP CONSTRAINT crew_invites_address,
  DROP CONSTRAINT crew_invites_token, DROP CONSTRAINT crew_invites_pkey, DROP COLUMN email, DROP COLUMN id;
ALTER TABLE crew_invites ADD PRIMARY KEY (token_hash);
COMMENT ON TABLE crew_invites IS 'Join links: single use. Only the SHA-256 of the token is kept.';
