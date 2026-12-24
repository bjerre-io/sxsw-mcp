-- +goose Up
-- Who plays on a bill (docver sxsw-web, changes/showcases.md; sxsw-artist-insights,
-- spec/showcases.md). A showcase is a party with a lineup.

CREATE TABLE lineup (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  party_id    bigint NOT NULL REFERENCES parties (id) ON DELETE CASCADE,
  artist_id   bigint REFERENCES artists (id) ON DELETE SET NULL,
  artist_name text NOT NULL CHECK (btrim(artist_name) <> ''),
  set_order   integer NOT NULL CHECK (set_order > 0),
  set_time    time,
  source      text
);
COMMENT ON TABLE lineup IS 'The acts on a bill (a party or showcase), one row each. Set a whole bill with set_lineup.';
COMMENT ON COLUMN lineup.artist_id IS
  'The act of the party''s year with this name (case and spacing ignored). Kept up to date by triggers; null: not in SXSW''s lineup, see unmatched_lineup_names.';
COMMENT ON COLUMN lineup.artist_name IS 'As the listing writes it.';
COMMENT ON COLUMN lineup.set_order IS 'Place on the bill, 1 plays first.';
CREATE UNIQUE INDEX lineup_name ON lineup (party_id, venue_key(artist_name));
CREATE INDEX lineup_artist ON lineup (artist_id);
CREATE INDEX artists_year_key ON artists (year, venue_key(name));

-- As venue_for: nothing fuzzier than case and spacing.
CREATE FUNCTION act_for(party bigint, act text) RETURNS bigint
  LANGUAGE sql STABLE PARALLEL SAFE
  RETURN (SELECT a.id FROM artists a JOIN parties p ON p.year = a.year
          WHERE p.id = act_for.party AND venue_key(a.name) = venue_key(act_for.act)
          ORDER BY a.id LIMIT 1);

-- +goose StatementBegin
CREATE FUNCTION lineup_link_act() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.artist_id := act_for(NEW.party_id, NEW.artist_name);
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER lineup_link_act BEFORE INSERT OR UPDATE ON lineup
  FOR EACH ROW EXECUTE FUNCTION lineup_link_act();

-- An act that is announced or renamed later picks up the bills that name it.
-- +goose StatementBegin
CREATE FUNCTION artists_link_lineup() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  UPDATE lineup l SET artist_id = act_for(l.party_id, l.artist_name)
  WHERE (l.artist_id = NEW.id OR venue_key(l.artist_name) = venue_key(NEW.name))
    AND l.artist_id IS DISTINCT FROM act_for(l.party_id, l.artist_name);
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER artists_link_lineup AFTER INSERT OR UPDATE OF year, name ON artists
  FOR EACH ROW EXECUTE FUNCTION artists_link_lineup();

-- +goose StatementBegin
CREATE FUNCTION parties_link_lineup() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  UPDATE lineup SET artist_id = act_for(party_id, artist_name) WHERE party_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER parties_link_lineup AFTER UPDATE OF year ON parties
  FOR EACH ROW WHEN (OLD.year <> NEW.year) EXECUTE FUNCTION parties_link_lineup();

CREATE VIEW unmatched_lineup_names AS
  SELECT p.year, l.artist_name, count(*) AS bills, min(p.name) AS on_bill
  FROM lineup l JOIN parties p ON p.id = l.party_id
  WHERE l.artist_id IS NULL AND p.status <> 'cancelled'
  GROUP BY p.year, l.artist_name;
COMMENT ON VIEW unmatched_lineup_names IS
  'Names on bills with no artists row of the same year: acts that are not in SXSW''s lineup, or a name written differently.';

-- +goose Down
DROP VIEW unmatched_lineup_names;
DROP TRIGGER parties_link_lineup ON parties;
DROP FUNCTION parties_link_lineup();
DROP TRIGGER artists_link_lineup ON artists;
DROP FUNCTION artists_link_lineup();
DROP TABLE lineup;
DROP FUNCTION lineup_link_act();
DROP FUNCTION act_for(bigint, text);
DROP INDEX artists_year_key;
