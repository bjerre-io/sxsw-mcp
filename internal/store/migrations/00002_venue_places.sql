-- +goose Up
-- Venues get coordinates, and parties a link to their venue, for the map in sxsw-web.

ALTER TABLE venues
  ADD COLUMN lat double precision,
  ADD COLUMN lng double precision,
  ADD CONSTRAINT venues_lat_range CHECK (lat BETWEEN -90 AND 90),
  ADD CONSTRAINT venues_lng_range CHECK (lng BETWEEN -180 AND 180),
  ADD CONSTRAINT venues_lat_lng_both CHECK ((lat IS NULL) = (lng IS NULL));
COMMENT ON COLUMN venues.lat IS 'Latitude (WGS 84). Set together with lng, or neither.';
COMMENT ON COLUMN venues.lng IS 'Longitude (WGS 84). Set together with lat, or neither.';

-- How a party's venue text is matched to a venue's name: case, outer spaces and runs
-- of spaces don't matter. Nothing fuzzier: an unmatched name is listed, not guessed.
CREATE FUNCTION venue_key(name text) RETURNS text
  LANGUAGE sql IMMUTABLE PARALLEL SAFE
  RETURN lower(regexp_replace(btrim(name), '\s+', ' ', 'g'));

CREATE INDEX venues_year_key ON venues (year, venue_key(name));

ALTER TABLE parties ADD COLUMN venue_id bigint REFERENCES venues (id) ON DELETE SET NULL;
COMMENT ON COLUMN parties.venue_id IS
  'The venue whose name matches the venue text (same year). Kept up to date by triggers; set venue text, not this.';
CREATE INDEX parties_venue_id ON parties (venue_id);

CREATE FUNCTION venue_for(year integer, venue text) RETURNS bigint
  LANGUAGE sql STABLE PARALLEL SAFE
  RETURN (SELECT v.id FROM venues v
          WHERE v.year = venue_for.year AND venue_key(v.name) = venue_key(venue_for.venue)
          ORDER BY v.id LIMIT 1);

-- +goose StatementBegin
CREATE FUNCTION parties_link_venue() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.venue_id := venue_for(NEW.year, NEW.venue);
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER parties_link_venue BEFORE INSERT OR UPDATE OF year, venue, venue_id ON parties
  FOR EACH ROW EXECUTE FUNCTION parties_link_venue();

-- A new or renamed venue picks up the parties that name it, and lets go of those that
-- no longer do. Only rows whose link changes are touched (and get a new updated_at).
-- +goose StatementBegin
CREATE FUNCTION venues_link_parties() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  UPDATE parties p SET venue_id = venue_for(p.year, p.venue)
  WHERE (p.venue_id = NEW.id OR (p.year = NEW.year AND venue_key(p.venue) = venue_key(NEW.name)))
    AND p.venue_id IS DISTINCT FROM venue_for(p.year, p.venue);
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER venues_link_parties AFTER INSERT OR UPDATE OF year, name ON venues
  FOR EACH ROW EXECUTE FUNCTION venues_link_parties();

-- Link what's there now, without marking every party as updated.
ALTER TABLE parties DISABLE TRIGGER parties_touch;
UPDATE parties SET venue_id = venue_for(year, venue) WHERE venue_for(year, venue) IS NOT NULL;
ALTER TABLE parties ENABLE TRIGGER parties_touch;

CREATE VIEW unmatched_party_venues AS
  SELECT year, venue, count(*) AS parties
  FROM parties
  WHERE venue_id IS NULL AND nullif(btrim(venue), '') IS NOT NULL AND status <> 'cancelled'
  GROUP BY year, venue;
COMMENT ON VIEW unmatched_party_venues IS
  'Party venue names with no venue row of the same year (add the venue with upsert_venue, or fix the party''s venue text).';

-- +goose Down
DROP VIEW unmatched_party_venues;
DROP TRIGGER venues_link_parties ON venues;
DROP FUNCTION venues_link_parties();
DROP TRIGGER parties_link_venue ON parties;
DROP FUNCTION parties_link_venue();
DROP FUNCTION venue_for(integer, text);
ALTER TABLE parties DROP COLUMN venue_id;
DROP INDEX venues_year_key;
DROP FUNCTION venue_key(text);
ALTER TABLE venues DROP COLUMN lat, DROP COLUMN lng;
